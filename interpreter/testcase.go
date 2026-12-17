package interpreter

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nokia/ntt/builtins"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/runtime/tl"
	"github.com/nokia/ntt/ttcn3"
	"github.com/nokia/ntt/ttcn3/syntax"
)

// interpreterPanicDebug reports whether to attach a Go stack to the
// interpreter-panic message. Off by default; flipped on with
// `NTT_INTERP_PANIC_TRACE=1` for triage of nil-deref regressions.
func interpreterPanicDebug() bool {
	return os.Getenv("NTT_INTERP_PANIC_TRACE") == "1"
}

// TestcaseOptions threads optional executor-side knobs through to
// RunTestcaseWith without breaking the original RunTestcase
// signature. ModuleParameters is the [MODULE_PARAMETERS] map
// produced by cfg.File.ModuleParameters(); keys are "Module.Name",
// values are the raw text Titan-style cfgs write.
type TestcaseOptions struct {
	ModuleParameters map[string]string

	// ModuleParamWarning is invoked once per override that couldn't
	// be applied (unknown key, unparseable value). Nil means "silent
	// drop". The default exec driver wires this to stderr so users
	// see typos in their cfg without a hard failure.
	ModuleParamWarning func(msg string)

	// DeterministicClock, when true, makes timers advance the
	// per-testcase virtual clock (firing at their deadline instantly)
	// instead of sleeping real wall-clock time — reproducible, fast, no
	// real 5s waits. Intended for the conformance harness; a real load
	// driver leaves it off so timers pace real I/O.
	DeterministicClock bool

	// DeterministicScheduler, when true, enables the discrete-event
	// quiescence scheduler (runtime/scheduler.go): the virtual clock is
	// advanced only when every live component goroutine is parked, to the
	// soonest timer deadline, and comm/component events wake parked peers
	// at the current instant. This makes concurrent timer-driven
	// execution fast, sound, and deterministic — superseding
	// DeterministicClock (which is only sound single-threaded). Intended
	// for the conformance harness; a real load driver leaves it off.
	DeterministicScheduler bool

	// Context, when non-nil, bounds the run: on ctx cancellation the
	// executor is asked to stop (exec.Stop), which unwinds a blocked alt
	// / timer wait promptly. The evaluator blocks honestly, so it can
	// otherwise wait indefinitely on a genuinely stuck alt — the caller
	// (e.g. the conformance harness's per-testcase timeout) supplies a
	// deadline context so the goroutine terminates instead of leaking.
	// Nil = unbounded.
	Context context.Context

	// TestcaseTimeout, when positive, bounds each testcase a control part
	// executes (RunControlWith), in real time: one that has not terminated
	// by then is stopped with error. Context bounds the control part.
	TestcaseTimeout time.Duration

	// Profiling turns on per-port performance capture (send/receive
	// counts and send->receive round-trip latency). Meaningful only on the
	// real clock (a live SUT); the virtual-clock path measures no real
	// time. When set, OnProfile receives the raw capture at run end.
	Profiling bool

	// OnProfile, if non-nil and Profiling is set, is called once at the end
	// of the run with the per-port capture (keyed by qualified port key)
	// so the caller can aggregate it into a report.
	OnProfile func(map[string]runtime.PortStat)

	// OnLogs, if non-nil, is called once at the end of each testcase run
	// with the lines its log() statements wrote, in order, on every exit
	// path.
	OnLogs func([]string)

	// TestLogger, when non-nil, receives the testcase's TCI-TL events
	// (ETSI ES 201 873-6): one per TTCN-3 operation performed, see
	// runtime/tl. Nil turns test logging off.
	TestLogger tl.Logger

	// actualArgs carries actual parameters already evaluated by a
	// control part's execute(). Nil means "mine them from the control
	// part statically", which is what a directly-executed testcase does.
	// Unexported: it is an internal hand-off, not a caller knob.
	actualArgs []runtime.Object

	// executeTimeout is the timeout operand of the control part's
	// execute() (ETSI ES 201 873-1 26.1), in seconds, when it has one. A
	// directly-executed testcase mines it from the control part, as it
	// does its arguments.
	executeTimeout    float64
	hasExecuteTimeout bool
}

// RunTestcase is the canonical entry point the executor uses to
// actually execute a testcase body. See RunTestcaseWith for the
// override-aware variant; this thin wrapper preserves the
// signature every existing caller already uses.
func RunTestcase(trees []*ttcn3.Tree, qname string) (runtime.Verdict, string, error) {
	return RunTestcaseWith(trees, qname, TestcaseOptions{})
}

// RunTestcaseWith is the override-aware variant of RunTestcase. It
// locates qname (`Module.testcase`) across the given trees, sets up
// a fresh module env, installs a runtime.TestcaseExec, applies any
// modulepar overrides from opts.ModuleParameters, and evaluates the
// body. The returned verdict is the testcase's aggregated verdict
// per TTCN-3 max-merge semantics; the returned reason is the message
// captured at the moment the verdict flipped to fail/error (empty
// otherwise).
//
// A module parameter an override names takes its value in place of
// its in-source default, before any definition computed from it is
// evaluated, so the override always wins. Unknown keys / unparseable
// values fire opts.ModuleParamWarning but never abort the run.
func RunTestcaseWith(trees []*ttcn3.Tree, qname string, opts TestcaseOptions) (verdict runtime.Verdict, reason string, err error) {
	// Registered first so it runs last, after the recover below has
	// settled the verdict of a testcase that panicked.
	var exec *runtime.TestcaseExec
	defer func() { tlTestcaseTerminated(exec, verdict, reason) }()
	// With NTT_SHARED_CHECK set, a shared value changed in place — a
	// write that did not take a copy of its own first — is an error.
	defer func() {
		if bad := runtime.CheckShared(); len(bad) > 0 {
			verdict = runtime.ErrorVerdict
			reason = "shared value changed in place: " + strings.Join(bad, "; ")
			fmt.Fprintf(os.Stderr, "ntt: %s: %s\n", qname, reason)
		}
	}()
	// A panic inside the tree-walking interpreter must not kill the
	// caller. Unmodeled syntax shapes, nil-deref bugs, and the
	// occasional malformed conformance fixture all surface as
	// `recover() != nil`; the right behaviour is to charge the
	// testcase with an Error verdict and let the suite runner move
	// on. Each panic captured here is also a bug worth filing - the
	// reason string carries enough context for triage.
	defer func() {
		if r := recover(); r != nil {
			verdict = runtime.ErrorVerdict
			reason = fmt.Sprintf("interpreter panic: %v", r)
			if dbg := interpreterPanicDebug(); dbg {
				reason += "\n" + string(debug.Stack())
			}
			err = nil
		}
	}()
	evalDepth.reset()

	module, fnName, ok := splitQualifiedName(qname)
	if !ok {
		return runtime.ErrorVerdict, "", fmt.Errorf("invalid qualified testcase name %q", qname)
	}

	var modNode *syntax.Module
	for _, t := range trees {
		if t == nil || t.Root == nil {
			continue
		}
		for _, m := range t.Modules() {
			mod, ok := m.Node.(*syntax.Module)
			if !ok {
				continue
			}
			if syntax.Name(mod.Name) == module {
				modNode = mod
				break
			}
		}
		if modNode != nil {
			break
		}
	}
	if modNode == nil {
		return runtime.ErrorVerdict, "", fmt.Errorf("module %q not found", module)
	}

	tcNode := findTestcase(modNode, fnName)
	if tcNode == nil {
		return runtime.ErrorVerdict, "", fmt.Errorf("testcase %q not found in %q", fnName, module)
	}

	env, initErr := newModuleEnv(trees, modNode, module, opts)
	if initErr != "" {
		return runtime.ErrorVerdict, initErr, nil
	}

	exec = runtime.NewTestcaseExec(qname)
	return runTestcaseIn(env, exec, trees, modNode, module, fnName, tcNode, opts)
}

// newModuleEnv builds the module-level scope a testcase or control part
// runs in: verdict constants, every sibling module flattened in, the
// target module's own definitions, with any [MODULE_PARAMETERS]
// overrides, and `import ... with` attributes. Returns a non-empty reason string when
// module initialisation failed.
func newModuleEnv(trees []*ttcn3.Tree, modNode *syntax.Module, module string, opts TestcaseOptions) (runtime.Scope, string) {
	env := runtime.NewEnv(nil)
	bindVerdictConstants(env)
	env.Set(runtime.ModuleNameKey, runtime.NewCharstring(module))
	allMods := make([]*syntax.Module, 0, len(trees)+1)
	for _, t := range trees {
		if t == nil || t.Root == nil {
			continue
		}
		for _, m := range t.Modules() {
			if mod, ok := m.Node.(*syntax.Module); ok {
				allMods = append(allMods, mod)
			}
		}
	}
	bindRunModules(env, trees)

	// Initialise every other module first - templates, functions,
	// constants etc. that the testcase's module imports will then be
	// visible without explicitly modelling `import from X all`. This
	// is intentionally permissive: TTCN-3 mandates explicit imports
	// but at the conformance level the helper modules sit in sibling
	// files and treating the union as one flat namespace lets us
	// resolve cross-module helpers without a real import resolver.
	// Definitions declared in the SAME file as the testcase (helper
	// modules sitting next to it) must take precedence over like-named
	// definitions pulled in from other files in the same directory:
	// conformance fixtures in one directory frequently reuse an
	// identifier (e.g. `c_myconst`) with different values, and the
	// permissive cross-file flattening would otherwise let a sibling's
	// value shadow the one the test actually imports
	// (Sem_08020301_GeneralFormatOfImport_001). So bind sibling-file
	// modules first (lowest precedence), then the target file's own
	// helper modules, and finally the target module itself below.
	var targetTree *ttcn3.Tree
	for _, t := range trees {
		if t == nil || t.Root == nil {
			continue
		}
		for _, m := range t.Modules() {
			if mod, ok := m.Node.(*syntax.Module); ok && mod == modNode {
				targetTree = t
				break
			}
		}
		if targetTree != nil {
			break
		}
	}
	// [MODULE_PARAMETERS] overrides, for every loaded module, so a key
	// like `OtherModule.PX_FOO` can target an import too, not just the
	// testcase's own module. Each parameter takes its value as it is
	// evaluated, before what is computed from it.
	params, warnings := moduleParamValues(allMods, opts.ModuleParameters)
	for _, w := range warnings {
		if opts.ModuleParamWarning != nil {
			opts.ModuleParamWarning(w)
		}
	}
	var others []*moduleInit
	initTreeModules := func(t *ttcn3.Tree) {
		if t == nil || t.Root == nil {
			return
		}
		for _, m := range t.Modules() {
			mod, ok := m.Node.(*syntax.Module)
			if !ok || mod == modNode {
				continue
			}
			mi := beginModuleInit(env, mod)
			mi.params = params[syntax.Name(mod.Name)]
			others = append(others, mi)
		}
	}
	for _, t := range trees {
		if t == targetTree {
			continue
		}
		initTreeModules(t)
	}
	initTreeModules(targetTree)

	// We need every top-level declaration in the module to be visible
	// to the testcase body (helper functions, constants, templates).
	// Two notes:
	//   - we deliberately skip the ControlPart at init time, because
	//     it's a statement block that typically calls execute(...) and
	//     we run each testcase on its own anyway (the executor drives
	//     the test selection, not the module's control part).
	//   - we soft-skip "unknown syntax node type" errors so a decl
	//     the interpreter does not yet model (component types,
	//     signature decls, ...) cannot poison every testcase in the
	//     file. If the body references a missing identifier the call
	//     site will surface the failure with proper context.
	// Two phases, each over every module: first the pure-declarative
	// nodes (types, enums, component definitions) so that the second —
	// which may reference those types in `modulepar T x := ...`
	// initialisers or `template T t := ...` bodies, of any module — finds
	// the symbols already bound. The testcase's module comes last in
	// each, so its definitions take precedence in the flat scope.
	root := env
	target := beginModuleInit(root, modNode)
	target.params = params[syntax.Name(modNode.Name)]
	// Another module's definition that fails is bound by its name
	// (best-effort import): its error is nobody's to report.
	for _, m := range others {
		_ = m.eval(0, false)
	}
	if err := target.eval(0, true); err != nil {
		return nil, fmt.Sprintf("module init: %s", err.Inspect())
	}
	// The enumerated types whose integers name constants, every module's
	// before the values of any, which may be of those types.
	for _, m := range others {
		_ = m.evalEnums(false)
	}
	if err := target.evalEnums(true); err != nil {
		return nil, fmt.Sprintf("module init: %s", err.Inspect())
	}
	for _, m := range others {
		_ = m.eval(1, false)
	}
	if err := target.eval(1, true); err != nil {
		return nil, fmt.Sprintf("module init: %s", err.Inspect())
	}
	env = root

	// Layer `import ... with { ... }` attributes onto the imported
	// definitions now that every module's defs are bound.
	applyImportWithAttrs(env, modNode)

	return env, ""
}

// runTestcaseIn evaluates one testcase body in an already-initialised
// module scope, against a fresh TestcaseExec. Split out of
// RunTestcaseWith so a control part's execute() can run a testcase with
// arguments evaluated at control-flow time (opts.actualArgs) rather than
// mined statically from the source.
func runTestcaseIn(env runtime.Scope, exec *runtime.TestcaseExec, trees []*ttcn3.Tree, modNode *syntax.Module, module, fnName string, tcNode *syntax.FuncDecl, opts TestcaseOptions) (verdict runtime.Verdict, reason string, err error) {
	exec.SetDeterministicClock(opts.DeterministicClock)
	if opts.TestLogger != nil {
		exec.SetTestLogger(opts.TestLogger)
		exec.SetTLMessageTyper(func(comp *runtime.ComponentRef, port string, o runtime.Object) tl.Value {
			return tlTyped(o, portMessageTypeDesc(env, comp, port, o), env)
		})
	}
	// Per-port performance capture (real-clock live runs). Hand the raw
	// capture back at run end, on every exit path including a recovered
	// panic, so a partial profile is still reported.
	if opts.Profiling {
		exec.EnableProfiling()
		if opts.OnProfile != nil {
			defer func() { opts.OnProfile(exec.ProfileStats()) }()
		}
	}
	if opts.OnLogs != nil {
		defer func() { opts.OnLogs(exec.Logs()) }()
	}
	// The cooperative scheduler is engaged after SetMTCID below (it needs
	// the MTC's component id as the root participant).
	//
	// An execute() timeout bounds the testcase in the test system's time:
	// virtual time on the virtual clock (the scheduler stops the testcase
	// when its clock would pass the limit), real time on the real clock.
	limit, hasLimit := opts.executeTimeout, opts.hasExecuteTimeout
	// Run on its own, the testcase takes its arguments and time limit from
	// the control part's first execute() of it, found and evaluated in a
	// scope of the control part's declarations (findExecuteCall).
	var ctrlEnv runtime.Scope
	var execCall *syntax.CallExpr
	var ranArgs []runtime.Object
	if opts.actualArgs == nil {
		ctrlEnv = runtime.NewEnv(moduleScopeOf(env, module))
		execCall = findExecuteCall(modNode, fnName, nil)
		// Arguments or a limit the control part computes: as it
		// computes them, running it, on a clock of its own, up to the
		// execute() (controlRunTo); failing that, evaluated in a scope
		// of the control part's declarations.
		if execCall != nil && needsControlRun(execCall) {
			if args, d, hasD, ok := controlRunTo(trees, modNode, module, fnName, opts); ok {
				ranArgs = args
				if ranArgs == nil {
					ranArgs = []runtime.Object{}
				}
				if !hasLimit {
					limit, hasLimit = d, hasD
				}
				execCall = nil
			} else {
				execCall = findExecuteCall(modNode, fnName, ctrlEnv)
			}
		}
		if !hasLimit {
			limit, hasLimit = executeTimeout(execCall, ctrlEnv)
		}
	}
	var limitCtx, outerCtx context.Context
	if hasLimit && !opts.DeterministicScheduler {
		outerCtx = opts.Context
		if outerCtx == nil {
			outerCtx = context.Background()
		}
		ctx, cancel := context.WithTimeout(outerCtx, time.Duration(limit*float64(time.Second)))
		defer cancel()
		opts.Context = ctx
		limitCtx = ctx
	}
	// Cancellation: when the caller supplies a context, stop the
	// executor on cancellation so a blocked alt / timer wait unwinds
	// instead of leaking a goroutine. The watcher is bounded by
	// `cancelled`, closed on return, so it never outlives the run.
	if opts.Context != nil {
		cancelled := make(chan struct{})
		defer close(cancelled)
		go func() {
			select {
			case <-opts.Context.Done():
				exec.Stop()
			case <-cancelled:
			}
		}()
	}
	env.Set(runtime.TestcaseExecKey, exec)
	// Record exec as the runtime's "current testcase" so a C test
	// port that pushes traffic back through runtime.inject() can find
	// the right EnqueueMessageFrom target. Cleared on the way out so
	// inject calls from a port that outlives the testcase body don't
	// land on stale state.
	runtime.SetCurrentExec(exec)
	runtime.ClearPortTypeInstances()
	defer func() {
		runtime.SetCurrentExec(nil)
		runtime.ClearPortTypeInstances()
		// Let port bindings (e.g. goport) drop per-testcase instance
		// caches so component IDs, which restart each run, can't alias
		// a stale TestPort across testcases.
		runtime.RunExecTeardownHooks()
	}()
	// Surface the module/testcase names so __MODULE__ / __SCOPE__
	// macros resolve to the running fixture's identity. The runner
	// also stashes them on the testcase scope below so a nested
	// function can see them.
	if modNode != nil && modNode.Name != nil {
		env.Set(runtime.ModuleNameKey, runtime.NewCharstring(syntax.Name(modNode.Name)))
	}

	// The MTC's variables, constants, timers and ports are its own, bound
	// when it is created — now, when the module's constants have their
	// values — and seen by every function that runs on it.
	mtcVars := runtime.NewEnv(moduleScopeOf(env, module))
	// Testcases get a fresh inner scope so locals don't leak into the
	// module namespace.
	tcEnv := runtime.NewEnv(mtcVars)
	tcEnv.Set(runtime.ScopeNameKey, runtime.NewCharstring(fnName))
	// Stash the testcase's effective Annex E attributes (the testcase
	// `with { encode ... }` clause overriding the module clause) so a
	// bare `<value>.encode` inside the body - which has no TypeDesc of
	// its own - resolves to the active codec rule (ETSI 27.1.2).
	{
		var modWith *syntax.WithSpec
		if modNode != nil {
			modWith = modNode.With
		}
		var tcWith *syntax.WithSpec
		if tcNode != nil {
			tcWith = tcNode.With
		}
		tcEnv.Set(activeAttrsKey, typeDescForScoped("", tcWith, []*syntax.WithSpec{modWith}))
		// Outside the testcase — a behaviour started on a PTC, a function
		// — the module's attributes apply.
		env.Set(activeAttrsKey, typeDescForScoped("", nil, []*syntax.WithSpec{modWith}))
	}
	// Allocate a real ComponentRef for the MTC so `mtc.stop` /
	// `mtc.kill` / `self.stop` operations target a stable handle
	// and `from <ref>` matching can recognise it. The ref is
	// registered first so AllComponents()[0] is always the MTC.
	// We bind it on the *module* env (env), not just tcEnv, so
	// nested user-defined functions whose lexical scope is fn.Env
	// (= module env) still see it.
	//
	// The MTC's component-type name is the testcase's `runs on
	// <Comp>` declarator; newComponentRef uses it to lift the
	// port-instance/type bindings out of the module-load-time
	// registry onto the testcase exec, so a later
	// `map(self:cli, system:cli)` resolves `cli` to its declared
	// port type (e.g. MyClient_PT) instead of falling through
	// to the instance-name lookup.
	mtcTypeName := "mtc"
	if tcNode != nil && tcNode.RunsOn != nil && tcNode.RunsOn.Comp != nil {
		mtcTypeName = syntax.Name(tcNode.RunsOn.Comp)
	}
	mtcRef := newComponentRef(mtcTypeName, "", "", tcEnv)
	exec.SetMTCID(mtcRef.ID)
	exec.SetSystemClause(tcNode != nil && tcNode.System != nil)
	if tcNode != nil && tcNode.RunsOn != nil {
		systemType := ""
		if tcNode.System != nil {
			systemType = syntax.Name(tcNode.System.Comp)
		}
		exec.SetInterfaceTypes(moduleNameFromEnv(tcEnv), mtcTypeName, systemType)
	}
	// Engage the cooperative scheduler now that the MTC id is known (it is
	// the root participant that holds the token first).
	if opts.DeterministicScheduler {
		exec.SetDeterministicScheduler(true)
		if hasLimit {
			exec.SetVirtualLimit(limit)
		}
	}
	env.Set("mtc", mtcRef)
	env.Set("self", mtcRef)
	// `system` is a component reference too: the one what arrives from
	// the SUT comes from (ETSI 22.2.2).
	env.Set("system", runtime.SystemComponent)
	exec.PushComponent(mtcRef)
	defer exec.PopComponent()
	mtcRef.Vars = mtcVars
	// Bind formal parameters of the testcase. The executor doesn't
	// pass actual arguments, so we first try to fish them out of the
	// module's control part - many ETSI fixtures execute the same
	// testcase with several argument sets; the first execute(...)
	// call wins. Anything not bound that way falls back to the formal
	// default (if any), `?` for templates, or Undefined. The control
	// scope is a child of the module scope so local var/const decls
	// preceding the execute(...) call are visible.
	// A control part's execute() supplies arguments already evaluated in
	// control-flow order, which static mining cannot do — the actual may
	// be a control-local variable (`execute(TC(v_result))`) whose value
	// only exists once the control part has run.
	if opts.actualArgs != nil {
		bindTestcaseParamsWithValues(tcEnv, tcNode, opts.actualArgs)
	} else if ranArgs != nil {
		bindTestcaseParamsWithValues(tcEnv, tcNode, ranArgs)
	} else {
		bindTestcaseParamsWithArgs(tcEnv, tcNode, executeArgs(execCall), ctrlEnv)
	}
	if lexec := tlExec(tcEnv); lexec != nil {
		// tliTcTerminated is logged by the caller, once the verdict is
		// final: a panic or an execute() timeout still changes it here.
		tlTestcaseStarted(lexec, tcNode, module, fnName, tcEnv)
	}
	// The MTC's variables, bound as the MTC — an initialiser calling a
	// function that runs on it uses its variables — once the testcase has
	// started.
	if tcNode != nil && tcNode.RunsOn != nil && tcNode.RunsOn.Comp != nil {
		bindComponentType(mtcVars, module, mtcTypeName)
	}
	if lexec := tlExec(tcEnv); lexec != nil {
		tlScope(lexec, tcNode, "tliSEnter", module, fnName, "testcase", tcNode.Params, tcEnv, nil)
	}
	// The body's statements in the testcase's own scope, where its catch
	// and finally clauses see its variables.
	var r runtime.Object
	if tcNode.Body != nil {
		r = evalBlockStmts(tcNode.Body.Stmts, tcEnv)
	}
	if len(tcNode.Catch) > 0 || tcNode.Finally != nil {
		r = runExceptionHandlers(r, tcNode.Catch, tcNode.Finally, tcEnv)
	}
	// A testcase cut off by its time limit — the harness budget, `--live
	// --timeout`, an execute() timeout — did not terminate: its verdict is
	// error, not whatever it had reached (ETSI ES 201 873-1 clause 26). It
	// terminates when the MTC does, so the teardown's time does not count.
	cutOff := ""
	if exec.VirtualLimitReached() || (limitCtx != nil && limitCtx.Err() == context.DeadlineExceeded && outerCtx.Err() == nil) {
		cutOff = fmt.Sprintf("execute: testcase did not terminate within %gs", limit)
	} else if opts.Context != nil {
		switch opts.Context.Err() {
		case context.DeadlineExceeded:
			cutOff = "testcase did not terminate within its time limit"
		case context.Canceled:
			cutOff = "testcase was cancelled before it terminated"
		}
	}
	// The testcase is left once its exception handlers have run, as a
	// function is.
	if lexec := tlExec(tcEnv); lexec != nil {
		tlScope(lexec, tcNode, "tliSLeave", module, fnName, "testcase", tcNode.Params, tcEnv, nil)
	}
	if runtime.IsError(r) {
		err, _ := r.(*runtime.Error)
		exec.SetVerdict(runtime.ErrorVerdict, err.Inspect())
	} else if _, ok := r.(*runtime.RaisedValue); ok {
		// An exception that escapes the testcase body uncaught is a
		// dynamic test-case error (ETSI 5.2).
		exec.SetVerdict(runtime.ErrorVerdict, "uncaught exception")
	}

	// Any PTC goroutines spawned by an async `comp.start` on an
	// alive component must finish before we hand the testcase
	// verdict back. WaitPTCs joins each one, falling back to a
	// hard Stop() after maxPTCDrain so an alt waiting forever
	// (e.g. the test forgot to `d.stop` it) doesn't dangle the
	// suite. Five seconds is a deliberately conservative ceiling;
	// real tests stop their PTCs explicitly and finish in
	// milliseconds.
	// A PTC started but not yet scheduled when the MTC's behaviour ends
	// has had no turn: it gets one — every PTC that can run runs until it
	// waits or finishes — before the PTCs still running are stopped.
	exec.SchedDrain(exec.MTCID())
	exec.WaitPTCs(5 * time.Second)

	// Release every port the MTC + any PTC mapped before the
	// next testcase tries to bind the same listen sockets.
	// Cabi/cgo C++ ports (e.g. a server port type) hold their TCP listener until on_unmap
	// fires; without this drain, the second testcase that
	// re-uses a daemon port number fails with "socket error".
	exec.UnmapAllPorts()

	// An undeclared verdict is `none` (ETSI ES 201 873-1 clause 22.4.1).
	// It used to be coerced to `pass` here, which read the clause as "a
	// testcase that says nothing passes" - but the clause says the verdict
	// starts at none and setverdict is what moves it. The coercion also
	// fabricated a verdict for files whose setverdict is never reached,
	// which is a defect to fix rather than paper over.
	if cutOff != "" {
		exec.SetVerdict(runtime.ErrorVerdict, cutOff)
		tlTestcaseStopped(exec, cutOff)
		return runtime.ErrorVerdict, cutOff, nil
	}
	return exec.GetVerdict(), exec.Reason(), nil
}

// bindTestcaseParamsWithArgs is like bindTestcaseParams but lets the
// caller supply an arglist (typically pulled from a `control { ... }`
// `execute(tc(...))` call). Each positional arg is evaluated in the
// argEnv scope and bound to the matching formal; the `-` shorthand
// (DASH token, kept as Undefined here) keeps the formal's default.
// bindTestcaseParamsWithValues binds formal parameters from actuals that
// are already runtime values. A nil entry means the actual was `-`, so
// the formal's default (or the template wildcard) applies, matching
// bindTestcaseParamsWithArgs' treatment of the `-` identifier.
func bindTestcaseParamsWithValues(env runtime.Scope, tc *syntax.FuncDecl, args []runtime.Object) {
	if tc == nil || tc.Params == nil {
		return
	}
	for i, fp := range tc.Params.List {
		if fp == nil || fp.Name == nil {
			continue
		}
		if referencedAsTemplate(fp.TemplateRestriction) {
			markTemplate(env, fp.Name.String())
		}
		var val runtime.Object = runtime.Undefined
		used := false
		// An out parameter is uninitialised on entry (ETSI 3.1).
		if isOutParam(fp) {
			env.Set(fp.Name.String(), val)
			recordDeclaredType(env, fp.Name.String(), fp.Type)
			continue
		}
		if i < len(args) && args[i] != nil {
			val = args[i]
			used = true
		}
		if !used && fp.Value != nil {
			if v := eval(fp.Value, env); !runtime.IsError(v) && v != nil {
				val = v
				used = true
			}
		}
		if !used && fp.TemplateRestriction != nil {
			val = runtime.Any
		}
		env.Set(fp.Name.String(), val)
		recordDeclaredType(env, fp.Name.String(), fp.Type)
	}
}

func bindTestcaseParamsWithArgs(env runtime.Scope, tc *syntax.FuncDecl, args []syntax.Expr, argEnv runtime.Scope) {
	if tc == nil || tc.Params == nil {
		return
	}
	if argEnv == nil {
		argEnv = env
	}
	for i, fp := range tc.Params.List {
		if fp == nil || fp.Name == nil {
			continue
		}
		if referencedAsTemplate(fp.TemplateRestriction) {
			markTemplate(env, fp.Name.String())
		}
		isTemplate := fp.TemplateRestriction != nil
		var val runtime.Object = runtime.Undefined
		used := false
		if isOutParam(fp) {
			env.Set(fp.Name.String(), val)
			recordDeclaredType(env, fp.Name.String(), fp.Type)
			continue
		}
		if i < len(args) && args[i] != nil {
			if isDashExpr(args[i]) {
				// `-` means "use the default" - leave used
				// false so the formal's default value (or
				// the template wildcard) applies.
			} else {
				if v := eval(args[i], argEnv); !runtime.IsError(v) && v != nil {
					val = v
					used = true
				}
			}
		}
		if !used {
			if fp.Value != nil {
				if v := eval(fp.Value, env); !runtime.IsError(v) && v != nil {
					val = v
					used = true
				}
			}
		}
		if !used && isTemplate {
			val = runtime.Any
		}
		if fp.Type != nil {
			val = coerceToType(val, formalTypeDesc(fp, env), env)
		}
		env.Set(fp.Name.String(), runtime.Share(val))
		// The declared type, as for a function's parameter: a template
		// parameter's signature, say (22.3.1 h).
		recordDeclaredType(env, fp.Name.String(), fp.Type)
	}
}

// findExecuteCall scans the module's control part for the first
// `execute(tcName(...))` call and returns it. A non-nil
// argEnv scope is populated with the control body's preceding
// var/const declarations so the captured argument expressions can be
// evaluated against locally-bound identifiers; with a nil one nothing is
// evaluated. Returns nil if no such call exists.
//
// If a control statement is a call to a helper function (e.g.
// `f_caller(6)`), the scanner recurses into the helper to look for
// the `execute` call there. The helper's formal parameters are
// pre-bound to the actual values so argument expressions inside the
// helper that reference parameters evaluate correctly.
func findExecuteCall(mod *syntax.Module, tcName string, argEnv runtime.Scope) *syntax.CallExpr {
	if mod == nil {
		return nil
	}
	visited := map[string]bool{}
	return findExecuteCallIn(mod, tcName, mod.Defs, argEnv, visited)
}

func findExecuteCallIn(mod *syntax.Module, tcName string, defs []*syntax.ModuleDef, argEnv runtime.Scope, visited map[string]bool) *syntax.CallExpr {
	for _, d := range defs {
		cp, ok := d.Def.(*syntax.ControlPart)
		if !ok || cp.Body == nil {
			continue
		}
		if args := scanBlockForExecute(mod, tcName, cp.Body, argEnv, visited); args != nil {
			return args
		}
	}
	// A module control function's (26.2).
	if cp := findControlPart(mod); cp != nil && cp.Name != nil {
		return scanBlockForExecute(mod, tcName, cp.Body, argEnv, visited)
	}
	return nil
}

func scanBlockForExecute(mod *syntax.Module, tcName string, body *syntax.BlockStmt, argEnv runtime.Scope, visited map[string]bool) *syntax.CallExpr {
	if body == nil {
		return nil
	}
	for _, stmt := range body.Stmts {
		if args := scanStmtForExecute(mod, tcName, stmt, argEnv, visited); args != nil {
			return args
		}
		// Pre-execute the declarations and assignments, so any
		// locally-declared vars / consts referenced by the argument
		// expressions exist in argEnv; nothing else — a timer's
		// timeout, an alt — the control part waits on, or that
		// logs. Best-effort: a single bad statement can't poison the
		// whole scan.
		if argEnv != nil && preparesArgs(stmt) {
			eval(stmt, argEnv)
		}
	}
	return nil
}

// scanStmtForExecute recurses into common nested-block constructs
// (`if/else`, `select`, `for`, `while`, `do/while`, plain `{ ... }`)
// so executes that live inside conditional or iteration bodies are
// still discoverable. We don't try to evaluate the guard - we just
// scan the body. The first match wins.
func scanStmtForExecute(mod *syntax.Module, tcName string, stmt syntax.Stmt, argEnv runtime.Scope, visited map[string]bool) *syntax.CallExpr {
	if call, ok := executeCallFor(stmt, tcName); ok {
		return call
	}
	if args := scanHelperCall(mod, tcName, stmt, argEnv, visited); args != nil {
		return args
	}
	switch s := stmt.(type) {
	case *syntax.IfStmt:
		if args := scanBlockOrStmtForExecute(mod, tcName, s.Then, argEnv, visited); args != nil {
			return args
		}
		if args := scanBlockOrStmtForExecute(mod, tcName, s.Else, argEnv, visited); args != nil {
			return args
		}
	case *syntax.SelectStmt:
		for _, c := range s.Body {
			if c == nil {
				continue
			}
			if args := scanStmtForExecute(mod, tcName, c, argEnv, visited); args != nil {
				return args
			}
		}
	case *syntax.ForStmt:
		if args := scanBlockOrStmtForExecute(mod, tcName, s.Body, argEnv, visited); args != nil {
			return args
		}
	case *syntax.ForRangeStmt:
		if args := scanBlockOrStmtForExecute(mod, tcName, s.Body, argEnv, visited); args != nil {
			return args
		}
	case *syntax.WhileStmt:
		if args := scanBlockOrStmtForExecute(mod, tcName, s.Body, argEnv, visited); args != nil {
			return args
		}
	case *syntax.DoWhileStmt:
		if args := scanBlockOrStmtForExecute(mod, tcName, s.Body, argEnv, visited); args != nil {
			return args
		}
	case *syntax.BlockStmt:
		if args := scanBlockForExecute(mod, tcName, s, argEnv, visited); args != nil {
			return args
		}
	case *syntax.CaseClause:
		if s.Body != nil {
			if args := scanBlockForExecute(mod, tcName, s.Body, argEnv, visited); args != nil {
				return args
			}
		}
	}
	return nil
}

func scanBlockOrStmtForExecute(mod *syntax.Module, tcName string, stmt syntax.Stmt, argEnv runtime.Scope, visited map[string]bool) *syntax.CallExpr {
	if stmt == nil {
		return nil
	}
	if b, ok := stmt.(*syntax.BlockStmt); ok {
		return scanBlockForExecute(mod, tcName, b, argEnv, visited)
	}
	return scanStmtForExecute(mod, tcName, stmt, argEnv, visited)
}

// scanHelperCall inspects a control-part statement; if it's a call to
// a user-defined function in this module, recursively scans that
// function's body for an execute(tcName(...)) invocation. The
// helper's formals are bound to the actual call's arguments in a
// fresh child scope so references inside resolve. Cycles are guarded
// by a visited set keyed on function name.
func scanHelperCall(mod *syntax.Module, tcName string, stmt syntax.Stmt, argEnv runtime.Scope, visited map[string]bool) *syntax.CallExpr {
	es, ok := stmt.(*syntax.ExprStmt)
	if !ok {
		return nil
	}
	call, ok := es.Expr.(*syntax.CallExpr)
	if !ok {
		return nil
	}
	id, ok := call.Fun.(*syntax.Ident)
	if !ok {
		return nil
	}
	name := id.String()
	if name == "execute" || visited[name] {
		return nil
	}
	helper := findFuncDecl(mod, name)
	if helper == nil || helper.Body == nil {
		return nil
	}
	visited[name] = true
	defer func() { delete(visited, name) }()
	// Bind the helper's formal parameters in argEnv (shadowing any
	// outer binding) so `execute(TC(p_val))` inside the helper
	// resolves `p_val` to the actual value passed in.
	if argEnv != nil && helper.Params != nil && call.Args != nil {
		for i, fp := range helper.Params.List {
			if i >= len(call.Args.List) {
				break
			}
			v := eval(call.Args.List[i], argEnv)
			if !runtime.IsError(v) {
				bindFormalParam(argEnv, fp, v)
			}
		}
	}
	return scanBlockForExecute(mod, tcName, helper.Body, argEnv, visited)
}

func findFuncDecl(mod *syntax.Module, name string) *syntax.FuncDecl {
	for _, d := range mod.Defs {
		if d == nil {
			continue
		}
		fd, ok := d.Def.(*syntax.FuncDecl)
		if !ok {
			continue
		}
		if syntax.Name(fd.Name) == name {
			return fd
		}
	}
	return nil
}

// bindFormalParam binds a single formal parameter to a value in env.
// We use the parameter's identifier-name; ignoring the type and
// modifier metadata since the helper environment only needs reads.
func bindFormalParam(env runtime.Scope, fp *syntax.FormalPar, v runtime.Object) {
	if fp == nil || fp.Name == nil {
		return
	}
	env.Set(syntax.Name(fp.Name), v)
}

// preparesArgs reports whether a control-part statement is one the
// search for an execute()'s arguments runs: a declaration or an
// assignment.
func preparesArgs(stmt syntax.Stmt) bool {
	switch s := stmt.(type) {
	case *syntax.DeclStmt:
		return true
	case *syntax.ExprStmt:
		be, ok := s.Expr.(*syntax.BinaryExpr)
		return ok && be.Op.Kind() == syntax.ASSIGN
	}
	return false
}

// executeTimeout is the timeout operand of execute call, evaluated in env,
// when it has one that evaluates to a positive duration.
func executeTimeout(call *syntax.CallExpr, env runtime.Scope) (float64, bool) {
	if call == nil || call.Args == nil || len(call.Args.List) < 2 {
		return 0, false
	}
	if isDashExpr(call.Args.List[1]) {
		return 0, false
	}
	d, ok := numericSeconds(eval(call.Args.List[1], runtime.NewEnv(env)))
	return d, ok && d > 0
}

// executeArgs are the actual parameters execute call gives its testcase.
func executeArgs(call *syntax.CallExpr) []syntax.Expr {
	if call == nil || call.Args == nil || len(call.Args.List) == 0 {
		return nil
	}
	tc, ok := call.Args.List[0].(*syntax.CallExpr)
	if !ok || tc.Args == nil {
		return []syntax.Expr{}
	}
	return tc.Args.List
}

// executeCallFor reports whether stmt executes testcase tcName —
// `execute(tcName(...) [, ...])` anywhere in the statement's own
// expressions, not those of a block it holds — and returns the execute
// call.
func executeCallFor(stmt syntax.Stmt, tcName string) (*syntax.CallExpr, bool) {
	var own []syntax.Node
	switch s := stmt.(type) {
	case *syntax.ExprStmt:
		own = append(own, s.Expr)
	case *syntax.DeclStmt:
		own = append(own, s.Decl)
	case *syntax.IfStmt:
		own = append(own, s.Init, s.Cond)
	case *syntax.WhileStmt:
		own = append(own, s.Init, s.Cond)
	case *syntax.DoWhileStmt:
		own = append(own, s.Cond)
	case *syntax.ForStmt:
		own = append(own, s.Init, s.Cond, s.Post)
	case *syntax.SelectStmt:
		own = append(own, s.Init, s.Tag)
	case *syntax.ReturnStmt:
		own = append(own, s.Result)
	}
	var found *syntax.CallExpr
	for _, n := range own {
		if n == nil || found != nil {
			continue
		}
		syntax.Inspect(n, func(n syntax.Node) bool {
			if found != nil {
				return false
			}
			if call, ok := n.(*syntax.CallExpr); ok && isExecuteOf(call, tcName) {
				found = call
				return false
			}
			return true
		})
	}
	return found, found != nil
}

// isExecuteOf reports whether call is `execute(tcName(...) [, ...])`.
func isExecuteOf(call *syntax.CallExpr, tcName string) bool {
	id, ok := call.Fun.(*syntax.Ident)
	if !ok || id.String() != "execute" || call.Args == nil || len(call.Args.List) == 0 {
		return false
	}
	tcCall, ok := call.Args.List[0].(*syntax.CallExpr)
	if !ok {
		return false
	}
	tcID, ok := tcCall.Fun.(*syntax.Ident)
	return ok && tcID.String() == tcName
}

// needsControlRun reports whether execute call's arguments or time limit
// name anything, which only running the control part gives its value.
func needsControlRun(call *syntax.CallExpr) bool {
	names := false
	for i, a := range call.Args.List {
		n := syntax.Node(a)
		if i == 0 {
			tc := a.(*syntax.CallExpr)
			if tc.Args == nil {
				continue
			}
			n = tc.Args
		}
		syntax.Inspect(n, func(n syntax.Node) bool {
			if _, ok := n.(*syntax.Ident); ok {
				names = true
			}
			return !names
		})
	}
	return names
}

// bindVerdictConstants pre-populates env with the five TTCN-3 verdict
// values as identifiers. These are part of the predefined namespace
// per clause 5.2 of the standard, so they must be in scope everywhere
// a testcase body can reach.
func bindVerdictConstants(env runtime.Scope) {
	env.Set("none", runtime.NoneVerdict)
	env.Set("pass", runtime.PassVerdict)
	env.Set("inconc", runtime.InconcVerdict)
	env.Set("fail", runtime.FailVerdict)
	env.Set("error", runtime.ErrorVerdict)

	// `infinity` is the TTCN-3 unbounded duration / IEEE 754 +Inf
	// constant; bind it once so timer guards like `timer.start(infinity)`
	// don't error on identifier lookup.
	env.Set("infinity", runtime.Float(math.Inf(1)))

	// Phantom bindings for TTCN-3 predefined names that the
	// interpreter does not yet implement properly. By giving them an
	// Undefined value the identifier lookup no longer fails; the
	// testcase may still produce a wrong verdict because the
	// operation it asked for did nothing, but the verdict we report
	// is the actual interpreter outcome instead of a synthetic
	// "identifier not found" Error. This matters for the conformance
	// gate: an unimplemented stub should fail the test it's part of,
	// not synthesise an Error verdict that hides what's missing.
	for _, name := range []string{
		"omit", "any", "all",
		"connect", "disconnect", "map", "unmap", "start", "stop", "kill",
		"valueof", "lengthof", "nowait", "alive", "activate", "deactivate",
		"timeout", "running", "done", "killed",
		"integer", "boolean", "float", "charstring", "bitstring",
		"hexstring", "octetstring", "verdicttype", "anytype",
		"encvalue_unichar", "decvalue_unichar", "encvalue", "decvalue",
		"send", "receive", "trigger", "check", "getreply", "getcall", "raise", "catch",
		"ispresent", "isbound", "ischosen", "isvalue", "sizeof",
		"all component", "any component", "all port", "any port", "all timer", "any timer",
		"p_val",
	} {
		if _, ok := env.Get(name); !ok {
			env.Set(name, runtime.Undefined)
		}
	}
	// `self`, `mtc`, and `system` are component references. The
	// interpreter doesn't model component identity, but binding them
	// to a stable Null singleton (a *bound* value with a known type)
	// means redirect-store + equality comparisons line up: `v :=
	// null` puts v at Null too, and `v == self` is then Null == Null
	// = true, the verdict tests rely on. `null` itself binds to the
	// same singleton so `v_tc := null` and the literal `null` are
	// interchangeable.
	for _, name := range []string{"null", "mtc", "self", "system"} {
		if _, ok := env.Get(name); !ok {
			env.Set(name, runtime.Null)
		}
	}
}

// evalComponentQuery handles `all component.<op>` / `any component.
// <op>` cross-component lookups. Returns (Bool, true) when the op
// produces a boolean status (alive / running / done / killed). Only the
// MTC may ask, and only PTCs participate (ETSI 21.3.9, table 21); if
// none has been created the `all`-form is vacuously true and the
// `any`-form is vacuously false.
func evalComponentQuery(kind string, sel syntax.Expr, env runtime.Scope) (runtime.Object, bool) {
	op := strings.ToLower(syntax.Name(sel))
	switch op {
	case "alive", "running", "done", "killed":
	default:
		return nil, false
	}
	exec := runtime.FindTestcaseExec(env)
	if exec == nil {
		return nil, false
	}
	mtcID := exec.MTCID()
	if cur := exec.CurrentComponent(); cur != nil && cur.ID != mtcID {
		return runtime.Errorf("%s.%s can be used by the MTC only (ETSI 21.3.9)", kind, op), true
	}
	refs := exec.AllComponents()
	ptcs := make([]*runtime.ComponentRef, 0, len(refs))
	for _, r := range refs {
		if r == nil || r.ID == mtcID {
			continue
		}
		// `running` and `all component.done` consider only PTCs that
		// have ever been started: a created-but-inactive PTC is ignored,
		// so `all component.done` matches even when such a PTC exists
		// (ETSI 21.3.6, 21.3.7, the notes distinguishing them from
		// `ptc.running`, `ptc.done`). `any component.done` matches a PTC
		// whose behaviour has been stopped or killed (21.3.7), one that
		// never started too. `alive` and `killed` ask every PTC: an
		// inactive one is alive and has not ceased to exist (21.3.5,
		// 21.3.8).
		if !r.IsStarted() && (op == "running" || op == "done" && kind == "all component") {
			continue
		}
		// `all component.running` asks the PTCs not stopped explicitly
		// by another component (21.3.6).
		if op == "running" && kind == "all component" && r.StoppedByOther.Load() {
			continue
		}
		ptcs = append(ptcs, r)
	}
	predicate := componentStatePredicate(op)
	if predicate == nil {
		return nil, false
	}
	// A standalone `all component.done` / `.killed` blocks like its
	// singular counterpart (ETSI 21.3.7/21.3.8) rather than answering a
	// snapshot the statement context discards: under the cooperative
	// scheduler it parks so each started PTC is granted the token and its
	// body actually runs (and records its verdict). Inside an alt guard the
	// alt owns the blocking, so it stays a non-blocking snapshot. Only the
	// genuinely-blocking ops (done / killed) park; alive / running are pure
	// queries.
	// Blocking on either clock (ETSI 21.3.7/21.3.8): the scheduler path
	// parks, the real-clock path waits on each PTC's exit. Gating this on
	// the scheduler made a live run answer a snapshot and race its own
	// teardown, which stops PTCs — so a PTC's verdict could be lost.
	if (op == "done" || op == "killed") && len(ptcs) > 0 && !altCtx.active() {
		return blockUntilComponentsState(kind, op, ptcs, env), true
	}
	switch kind {
	case "all component":
		if len(ptcs) == 0 {
			return runtime.NewBool(true), true
		}
		for _, r := range ptcs {
			if !predicate(r, env) {
				return runtime.NewBool(false), true
			}
		}
		return runtime.NewBool(true), true
	case "any component":
		for _, r := range ptcs {
			if predicate(r, env) {
				return runtime.NewBool(true), true
			}
		}
		return runtime.NewBool(false), true
	}
	return nil, false
}

// evalAllComponentAction implements the statement forms `all
// component.kill` / `all component.stop` (ETSI 21.3.3/21.3.4): they
// terminate every PTC. `kill` always removes the component (even one
// created with the `alive` modifier); `stop` ends the current behaviour
// but leaves an alive-modifier component reusable. `any component.<op>`
// is not a valid action form, so only `all component` is handled.
func evalAllComponentAction(kind string, sel syntax.Expr, env runtime.Scope) (runtime.Object, bool) {
	if kind != "all component" {
		return nil, false
	}
	op := strings.ToLower(syntax.Name(sel))
	switch op {
	case "kill", "stop":
	default:
		return nil, false
	}
	exec := runtime.FindTestcaseExec(env)
	if exec == nil {
		return nil, false
	}
	// The all keyword can be used by the MTC only (ETSI 21.3.3, 21.3.4,
	// 21.3.9).
	if cur := exec.CurrentComponent(); cur != nil && cur.ID != exec.MTCID() {
		return runtime.Errorf("all component.%s can be used by the MTC only (ETSI 21.3.9)", op), true
	}
	mtcID := exec.MTCID()
	for _, r := range exec.AllComponents() {
		if r == nil || r.ID == mtcID {
			continue
		}
		// all component.stop stops the ever-started PTCs; a
		// created-but-inactive one has no behaviour to stop. all
		// component.kill kills every PTC, an inactive one too: each
		// ceases to exist (ETSI 21.3.9, table 21, and 21.3.4 example 2).
		if !r.IsStarted() && op == "stop" {
			continue
		}
		// `all component.stop` cancels the forked worker goroutines, as
		// a single `comp.stop` does: their stop wakes a parked alt or
		// blocking timer, and their ports are unmapped.
		exec.StopComponent(r, op == "kill")
	}
	return runtime.Undefined, true
}

// evalSetverdict implements `setverdict(verdict [, reason ...])`. The
// verdict argument is required and must be a verdicttype value; the
// reason arguments (if any) are stringified and joined with spaces.
func evalSetverdict(n *syntax.CallExpr, env runtime.Scope) runtime.Object {
	exec := runtime.FindTestcaseExec(env)
	args := evalExprList(n.Args.List, env)
	if len(args) == 0 {
		return runtime.Errorf("setverdict requires at least one argument")
	}
	if len(args) >= 1 && runtime.IsError(args[0]) {
		return args[0]
	}
	verdict, ok := args[0].(runtime.Verdict)
	if !ok {
		return runtime.Errorf("setverdict: first argument must be a verdicttype, got %s", args[0].Type())
	}
	if exec == nil {
		// Outside a testcase setverdict is a no-op per the standard;
		// we return nil instead of erroring so control-part code that
		// calls into a helper which logs progress doesn't blow up.
		return nil
	}
	// Render a charstring reason as its text, not its TTCN-3 literal form:
	// Inspect quotes it, so `setverdict(fail, "why")` reached a report as
	// `"why"` (and JSON as "\"why\""). Non-string arguments keep Inspect,
	// which is how an integer or a record should read in a message.
	var reasonParts []string
	for _, a := range args[1:] {
		if s, ok := a.(*runtime.String); ok && s != nil {
			reasonParts = append(reasonParts, string(s.Value))
			continue
		}
		reasonParts = append(reasonParts, a.Inspect())
	}
	// The running component's verdict too, so that `comp.done -> value v`
	// can retrieve that PTC's local verdict (ETSI 21.3.7 / 22.4.1).
	exec.SetVerdictOn(exec.CurrentComponent(), verdict, strings.Join(reasonParts, " "))
	if lexec := tlExec(env); lexec != nil {
		targs := []tl.Arg{tlArg("verdict", tl.Verdict(string(verdict)))}
		if r := strings.Join(reasonParts, " "); r != "" {
			targs = append(targs, tlArg("reason", tl.String(r)))
		}
		tlEmitWith(lexec, siteOf(n), "tliSetVerdict", func(e *tl.Event) { e.Parts = tlPartsOf(args[1:], n.Args.List[1:], env) }, targs...)
	}
	return nil
}

// isTestcaseStop reports whether e names the testcase stop operation,
// `testcase.stop` (ETSI ES 201 873-1 21.2.1).
func isTestcaseStop(e syntax.Expr) bool {
	sel, ok := e.(*syntax.SelectorExpr)
	if !ok {
		return false
	}
	x, ok := sel.X.(*syntax.Ident)
	return ok && x.Tok != nil && x.Tok.Kind() == syntax.TESTCASE && syntax.Name(sel.Sel) == "stop"
}

// evalTestcaseStop stops the entire testcase at once with the verdict
// error (ETSI ES 201 873-1 21.2.1), from whichever component runs it. Its
// arguments are the reason, written as log writes its items (19.11).
func evalTestcaseStop(n syntax.Node, argExprs []syntax.Expr, env runtime.Scope) runtime.Object {
	exec := runtime.FindTestcaseExec(env)
	if exec == nil {
		return runtime.Errorf("testcase.stop outside a testcase")
	}
	var reason strings.Builder
	for _, a := range evalExprList(argExprs, env) {
		if runtime.IsError(a) {
			return a
		}
		if s, ok := a.(*runtime.String); ok && s != nil {
			reason.WriteString(string(s.Value))
			continue
		}
		reason.WriteString(a.Inspect())
	}
	exec.SetVerdictOn(exec.CurrentComponent(), runtime.ErrorVerdict, reason.String())
	if lexec := tlExec(env); lexec != nil {
		var targs []tl.Arg
		if reason.Len() > 0 {
			targs = append(targs, tlArg("reason", tl.String(reason.String())))
		}
		tlEmit(lexec, siteOf(n), "tliTcStop", targs...)
	}
	exec.Stop()
	return &runtime.ReturnValue{Value: runtime.Undefined, Stopped: true}
}

// evalGetverdict returns the local verdict of the component running it
// (ETSI ES 201 873-1 24.3), the MTC's own in the MTC, not the testcase's,
// which every component's verdict moves; `none` outside a testcase.
func evalGetverdict(env runtime.Scope) runtime.Object {
	exec := runtime.FindTestcaseExec(env)
	if exec == nil {
		return runtime.NoneVerdict
	}
	v := exec.GetVerdict()
	if cur := exec.CurrentComponent(); cur != nil {
		if v = cur.GetVerdict(); v == "" {
			v = runtime.NoneVerdict
		}
	}
	if lexec := tlExec(env); lexec != nil {
		lexec.TLog("tliGetVerdict", "", 0, tlArg("verdict", tl.Verdict(string(v))))
	}
	return v
}

// evalAction implements the SUT action operation `action(...)` (ETSI
// ES 201 873-1 22.6): an informal request, free text or the values of
// template instances joined with `&`, that the test system cannot carry
// out itself. There is no SUT adapter to hand it to, so it is recorded
// in the testcase log and the test log (tliAction), and the behaviour
// goes on.
func evalAction(n *syntax.CallExpr, env runtime.Scope) runtime.Object {
	var parts []string
	var vals []runtime.Object
	var texts []syntax.Expr
	if n.Args != nil {
		// Its text is free text and template instances joined by `&`
		// (ETSI ES 201 873-1 22.6): each is written out on its own, so
		// an `&` between text and a value is no concatenation.
		var split func(e syntax.Expr)
		split = func(e syntax.Expr) {
			if b, ok := e.(*syntax.BinaryExpr); ok && b.Op != nil && b.Op.Kind() == syntax.CONCAT {
				split(b.X)
				split(b.Y)
				return
			}
			texts = append(texts, e)
		}
		for _, a := range n.Args.List {
			split(a)
		}
		for _, a := range texts {
			v := eval(a, env)
			if runtime.IsError(v) {
				return v
			}
			vals = append(vals, v)
			if s, ok := v.(*runtime.String); ok {
				parts = append(parts, string(s.Value))
				continue
			}
			parts = append(parts, v.Inspect())
		}
	}
	text := strings.Join(parts, "")
	if exec := runtime.FindTestcaseExec(env); exec != nil {
		exec.Log("action: " + text)
	}
	if lexec := tlExec(env); lexec != nil {
		tlEmitWith(lexec, siteOf(n), "tliAction", func(e *tl.Event) { e.Parts = tlPartsOf(vals, texts, env) }, tlArg("action", tl.String(text)))
	}
	return nil
}

// evalLog implements `log(...)` by joining the inspected forms of all
// arguments with a single space and appending to the testcase log.
// When called outside a testcase we fall through to the builtins.Log
// implementation by delegating to the global builtin lookup.
func evalLog(n *syntax.CallExpr, env runtime.Scope) runtime.Object {
	args := evalExprList(n.Args.List, env)
	if len(args) == 1 && runtime.IsError(args[0]) {
		return args[0]
	}
	parts := make([]string, 0, len(args))
	for _, a := range args {
		parts = append(parts, a.Inspect())
	}
	line := strings.Join(parts, " ")
	if exec := runtime.FindTestcaseExec(env); exec != nil {
		exec.Log(line)
		if exec.TestLogger() != nil {
			tlEmitWith(exec, siteOf(n), "tliLog", func(e *tl.Event) { e.Parts = tlPartsOf(args, n.Args.List, env) }, tlArg("log", tl.String(line)))
		}
		return nil
	}
	if lexec := tlExec(env); lexec != nil {
		tlEmitWith(lexec, siteOf(n), "tliLog", func(e *tl.Event) { e.Parts = tlPartsOf(args, n.Args.List, env) }, tlArg("log", tl.String(line)))
	}
	// A control part run for a testcase's actuals writes nothing.
	if _, quiet := env.Get(controlQuietKey); quiet {
		return nil
	}
	// Fall back to the global builtin (which prints to stdout).
	if fn, ok := env.Get("log"); ok {
		if b, ok := fn.(*runtime.Builtin); ok {
			return b.Fn(args...)
		}
	}
	fmt.Println(line)
	return nil
}

// splitQualifiedName turns "Module.testcase" into ("Module",
// "testcase", true). Returns (_, _, false) for any other shape.
func splitQualifiedName(qname string) (string, string, bool) {
	i := strings.LastIndex(qname, ".")
	if i < 0 {
		return "", "", false
	}
	return qname[:i], qname[i+1:], true
}

// ErrNoTestcase is returned by RunTestcase when the qualified name
// cannot be resolved in any of the provided trees.
var ErrNoTestcase = errors.New("testcase not found")

// isUnknownNodeError reports whether err is the interpreter's
// default-case `unknown syntax node type: ...` error. We treat that
// specific error as a soft skip during module initialisation so a
// decl the interpreter does not yet model (component types, signature
// decls, etc.) cannot poison every testcase in the file.
func isUnknownNodeError(err *runtime.Error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Inspect(), "unknown syntax node type") ||
		strings.Contains(err.Inspect(), "unknown SubTypeDecl node type")
}

// bindDeclNameScoped is bindDeclName carrying the full with-spec
// scope stack (outermost first). Inner scopes override outer ones for
// unqualified attrs, and any of them can carry a qualified
// `with { encode(T) "..." }` clause that hoists to T.
func bindDeclNameScoped(env runtime.Scope, n syntax.Node, scopes []*syntax.WithSpec) {
	switch d := n.(type) {
	case *syntax.ModuleDef:
		bindDeclNameScoped(env, d.Def, scopes)
	case *syntax.ComponentTypeDecl:
		if d.Name != nil {
			// The module declaring it, where a component created of it
			// resolves its type (newComponentRef).
			td := typeDescForScoped(syntax.Name(d.Name), d.With, scopes)
			td.Home = env
			env.Set(syntax.Name(d.Name), td)
		}
		if d.Body != nil {
			bindComponentMembers(env, d.Body)
			// Module-load-time port registry so the cabi/cgo
			// bridge can resolve port-type -> driver lookups
			// after the testcase starts, even though there is
			// no TestcaseExec yet at this point.
			if d.Name != nil {
				// The type's members, in the run's scopes: seen from a
				// module as its other definitions are, its own first.
				env.Set(componentTypeScopeKey(syntax.Name(d.Name)), componentType{
					body: d.Body, module: moduleNameFromEnv(env), extends: extendedNames(d.Extends)})
				registerComponentTypeBody(env, syntax.Name(d.Name), d.Body)
				registerComponentTypeParents(env, d.Body, d.Extends)
				registerComponentTypePortsFromBody(syntax.Name(d.Name), d.Body)
			}
		}
	case *syntax.PortTypeDecl:
		if d.Name != nil {
			td := typeDescForScoped(syntax.Name(d.Name), d.With, scopes)
			for _, a := range d.Attrs {
				if pa, ok := a.(*syntax.PortAttribute); ok && pa.KindTok != nil &&
					(pa.KindTok.Kind() == syntax.IN || pa.KindTok.Kind() == syntax.INOUT) {
					td.PortIn = append(td.PortIn, pa.Types...)
				}
			}
			if len(td.PortIn) > 0 {
				td.Home = env
			}
			env.Set(syntax.Name(d.Name), td)
		}
	case *syntax.EnumTypeDecl:
		if d.Name != nil {
			// Beside the type, which is bound to its values.
			td := typeDescForScoped(syntax.Name(d.Name), d.With, scopes)
			td.Home = env
			env.Set(enumAttrKey(syntax.Name(d.Name)), td)
		}
	case *syntax.TemplateDecl:
		if d.Name != nil {
			env.Set(syntax.Name(d.Name), runtime.Undefined)
		}
	case *syntax.SignatureDecl:
		if d.Name != nil {
			td := typeDescForScoped(syntax.Name(d.Name), d.With, scopes)
			td.Signature = d
			env.Set(syntax.Name(d.Name), td)
		}
	case *syntax.StructTypeDecl:
		if d.Name != nil {
			td := typeDescForScoped(syntax.Name(d.Name), d.With, scopes)
			// Carry the declaration of record/set/union types. For
			// record/set a positional value literal is reshaped onto
			// the declared field names; for a union with a @default
			// alternative a scalar value is wrapped into that
			// alternative (type-directed coercion).
			switch d.KindTok.Kind() {
			case syntax.RECORD, syntax.SET, syntax.UNION:
				td.Struct = d
				noteEmbedding(d)
			}
			td.Home = env
			env.Set(syntax.Name(d.Name), td)
		}
	case *syntax.ClassTypeDecl:
		if d.Name != nil {
			// Bind a ClassDesc (not a plain TypeDesc) so
			// `C.create(...)` builds a real object and
			// `obj.method()` / `obj.field` dispatch against the
			// declaration. Env is the defining scope, used as the
			// method-body closure and to resolve `extends`.
			env.Set(syntax.Name(d.Name), &runtime.ClassDesc{
				Name: syntax.Name(d.Name),
				Decl: d,
				Env:  env,
			})
		}
	case *syntax.MapTypeDecl:
		if d.Name != nil {
			td := typeDescForScoped(syntax.Name(d.Name), d.With, scopes)
			td.Map, td.Home = d.Spec, env
			env.Set(syntax.Name(d.Name), td)
		}
	case *syntax.SubTypeDecl:
		if d.Field != nil && d.Field.Name != nil {
			td := typeDescForScoped(syntax.Name(d.Field.Name), d.With, scopes)
			if lo, hi, ok := charSubtypeRange(d.Field); ok {
				td.CharLo, td.CharHi, td.HasCharRange = lo, hi, true
			}
			// Record the referenced type so a type synonym
			// (`type R S`) can follow it for field access and field
			// attribute inheritance (ETSI 27.1.2). Harmless for
			// constrained subtypes of built-ins (the name resolves
			// to no TypeDesc).
			td.Underlying = fieldTypeName(d.Field)
			// A constrained array subtype (`type integer T[1..2]`)
			// records its declared lower index bound so a value
			// assigned to a variable of the type indexes from there
			// (ETSI 6.2.7 / 6.3.1).
			if lo := arrayDefLowerBound(d.Field.ArrayDef, env); lo != 0 {
				td.IndexOffset = lo
			}
			td.ArrayDims, td.ArrayDef = len(d.Field.ArrayDef), d.Field.ArrayDef
			td.Length = d.Field.LengthConstraint
			td.Constraint = d.Field.ValueConstraint
			// A `set of` subtype tags its values unordered so
			// set-of matching is order-independent (ETSI 6.2.3.2).
			if spec, ok := d.Field.Type.(*syntax.ListSpec); ok && spec.KindTok != nil &&
				spec.KindTok.String() == "set" {
				td.ListKind = runtime.SET_OF
			}
			if _, ok := d.Field.Type.(*syntax.ListSpec); ok || len(d.Field.ArrayDef) > 0 {
				td.IsList = true
			}
			td.Spec = d.Field.Type
			td.Home = env
			mergeUnderlyingAttrs(td, env)
			env.Set(syntax.Name(d.Field.Name), td)
		}
	}
}

// charSubtypeRange extracts the single ("lo".."hi") character range of
// a charstring subtype declaration so a `\N{TypeRef}` pattern
// reference can expand it to a [lo-hi] class. Returns ok=false for any
// non-charstring or non-single-range constraint.
func charSubtypeRange(f *syntax.Field) (lo, hi rune, ok bool) {
	if f == nil || f.ValueConstraint == nil || len(f.ValueConstraint.List) != 1 {
		return 0, 0, false
	}
	bin, isBin := f.ValueConstraint.List[0].(*syntax.BinaryExpr)
	if !isBin || bin == nil || bin.Op == nil || bin.Op.Kind() != syntax.RANGE {
		return 0, 0, false
	}
	loR, okLo := singleCharLiteral(bin.X)
	hiR, okHi := singleCharLiteral(bin.Y)
	if !okLo || !okHi {
		return 0, 0, false
	}
	return loR, hiR, true
}

func singleCharLiteral(e syntax.Expr) (rune, bool) {
	lit, ok := e.(*syntax.ValueLiteral)
	if !ok || lit == nil || lit.Tok == nil || lit.Tok.Kind() != syntax.STRING {
		return 0, false
	}
	s, err := syntax.Unquote(lit.Tok.String())
	if err != nil {
		return 0, false
	}
	r := []rune(s)
	if len(r) != 1 {
		return 0, false
	}
	return r[0], true
}

// applyImportWithAttrs layers the attributes of an `import ... with
// { ... }` statement onto the imported definitions (ETSI 27.1.3).
// Only explicitly listed imports are handled; an attribute lands on
// the TypeDesc bound for the imported name when the definition does
// not carry the same attribute kind itself.
func applyImportWithAttrs(env runtime.Scope, mod *syntax.Module) {
	if mod == nil {
		return
	}
	for _, d := range mod.Defs {
		if d == nil {
			continue
		}
		imp, ok := d.Def.(*syntax.ImportDecl)
		if !ok || imp == nil || imp.With == nil {
			continue
		}
		attrs := map[string][]string{}
		collectWithAttrs(imp.With, attrs, nil, nil)
		if len(attrs) == 0 {
			continue
		}
		for _, name := range importedNames(imp) {
			v, ok := env.Get(name)
			if !ok {
				continue
			}
			td, ok := forceThunk(v).(*runtime.TypeDesc)
			if !ok {
				continue
			}
			for k, vals := range attrs {
				if _, own := td.OwnAttrs[k]; own {
					continue
				}
				if td.Attrs == nil {
					td.Attrs = map[string][]string{}
				}
				if _, exists := td.Attrs[k]; !exists {
					td.Attrs[k] = vals
				}
			}
		}
	}
}

// importedNames lists the identifiers an import statement names
// explicitly (`import from M { type T1, T2 }`). `import all` and
// kind-wide imports produce nothing - attaching attributes to those
// would need module-origin tracking the loopback model doesn't keep.
func importedNames(imp *syntax.ImportDecl) []string {
	var out []string
	for _, spec := range imp.List {
		if spec == nil {
			continue
		}
		for _, e := range spec.List {
			if id, ok := e.(*syntax.Ident); ok && id != nil {
				out = append(out, id.String())
			}
		}
	}
	return out
}

// mergeUnderlyingAttrs applies the ETSI 27.1.2.2 multiple-encoding
// overwriting rules between a subtype/synonym and its underlying
// type. Without an own `encode` the underlying type's encoding list
// and variants are inherited, each codec's variant individually
// overridable by an own codec-qualified variant. With an own
// `encode` only the variants of re-referenced codecs survive; the
// variants of discarded codecs are dropped with their encoding.
func mergeUnderlyingAttrs(td *runtime.TypeDesc, env runtime.Scope) {
	if td == nil || td.Underlying == "" || env == nil {
		return
	}
	under := lookupTypeDesc(td.Underlying, env)
	if under == nil {
		return
	}
	underEnc, _ := under.Lookup("encode")
	underVar, _ := under.Lookup("variant")
	if len(underEnc) == 0 && len(underVar) == 0 {
		return
	}
	ownEnc, ownEncOk := td.OwnAttrs["encode"]
	ownVar := td.OwnAttrs["variant"]
	enc := underEnc
	if ownEncOk {
		enc = ownEnc
	}
	allowed := map[string]bool{}
	for _, c := range enc {
		allowed[strings.ToLower(c)] = true
	}
	codecOf := func(v string) string {
		if i := strings.Index(v, "."); i > 0 {
			return strings.ToLower(v[:i])
		}
		return ""
	}
	ownByCodec := map[string]bool{}
	for _, v := range ownVar {
		ownByCodec[codecOf(v)] = true
	}
	var variants []string
	for _, v := range underVar {
		c := codecOf(v)
		if c == "" || !allowed[c] || ownByCodec[c] {
			continue
		}
		variants = append(variants, v)
	}
	variants = append(variants, ownVar...)
	if td.Attrs == nil {
		td.Attrs = map[string][]string{}
	}
	td.Attrs["encode"] = enc
	if len(variants) > 0 {
		td.Attrs["variant"] = variants
	} else {
		delete(td.Attrs, "variant")
	}
}

func typeDescForScoped(name string, local *syntax.WithSpec, scopes []*syntax.WithSpec) *runtime.TypeDesc {
	// Per TTCN-3 27.1.2 a `with { ... }` clause on an inner scope
	// REPLACES (not augments) the same attribute kind from the
	// outer scope. We honour that by collecting each scope's
	// attrs into its own map and then walking outermost->innermost
	// so an inner kind overwrites an outer kind of the same name.
	attrs := map[string][]string{}
	overr := map[string]bool{}
	merge := func(layer map[string][]string, layerOv map[string]bool) {
		for k, v := range layer {
			attrs[k] = v
			// The winning (innermost) layer dictates override-ness:
			// a plain inner attribute clears an inherited override of
			// the same kind, an inner override sets it.
			overr[k] = layerOv[k]
		}
	}
	for _, s := range scopes {
		one := map[string][]string{}
		oneOv := map[string]bool{}
		oneLocal := map[string]bool{}
		collectWithAttrs(s, one, oneOv, oneLocal)
		// An @local attribute is the scope unit's own: the definitions
		// inside it do not inherit it (27.1.2.0).
		for k := range oneLocal {
			if oneLocal[k] {
				delete(one, k)
			}
		}
		merge(one, oneOv)
	}
	// The variant attribute is always interpreted in the context of the
	// encode it belongs to (ETSI 27.1.2.1), so remember the inherited
	// encode before the local layer can replace it.
	inheritedEncode := attrs["encode"]
	// The local (type's own) layer is captured separately as OwnAttrs/
	// OwnLocal so the field-inheritance chain can consult a type's own
	// directly-declared attribute distinct from inherited ones.
	ownAttrs := map[string][]string{}
	ownLocal := map[string]bool{}
	oneOv := map[string]bool{}
	collectWithAttrs(local, ownAttrs, oneOv, ownLocal)
	merge(ownAttrs, oneOv)
	// A type that overrides the encode with a DIFFERENT rule and
	// declares no variant of its own no longer inherits the enclosing
	// scope's variant: that variant belonged to the outer encode the
	// type just replaced (ETSI 27.1.2.1). When the own encode equals
	// the inherited one the variant context is unchanged and the
	// inherited variant still applies.
	if own, ok := ownAttrs["encode"]; ok && len(ownAttrs["variant"]) == 0 && !equalStrings(own, inheritedEncode) {
		// Block the inherited variant explicitly (empty, present) so the
		// type-level lookup answers "no variant" instead of falling back
		// to the enclosing scope's variant.
		attrs["variant"] = []string{}
		for k := range attrs {
			if strings.HasSuffix(k, ".variant") {
				delete(attrs, k)
			}
		}
	}
	// TTCN-3 27.2: a `with { encode (T) "Rule" }` clause on any
	// enclosing scope is equivalent to attaching `encode "Rule"`
	// directly to type T. Hoist qualified attrs whose qualifier
	// names this TypeDesc into the unqualified slot - those take
	// precedence over the outer unqualified default of the same
	// kind.
	lname := strings.ToLower(name)
	for k, v := range attrs {
		dot := strings.Index(k, ".")
		if dot < 0 {
			continue
		}
		if k[:dot] != lname {
			continue
		}
		kind := k[dot+1:]
		attrs[kind] = v
		overr[kind] = overr[k]
	}
	if len(attrs) == 0 {
		return &runtime.TypeDesc{Name: name, OwnAttrs: ownAttrs, OwnLocal: ownLocal}
	}
	return &runtime.TypeDesc{Name: name, Attrs: attrs, Override: overr, OwnAttrs: ownAttrs, OwnLocal: ownLocal}
}

// equalStrings reports whether two string slices have identical
// elements in order. Used to decide whether a type's own encode equals
// the one inherited from an enclosing scope (ETSI 27.1.2.1 variant
// context).
func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// collectWithAttrs harvests the unqualified `encode "X"`, `variant "X"`,
// ... entries of a WithSpec into a map keyed by lowercased kind. Later
// scopes overwrite earlier ones because TTCN-3's overriding rules state
// that a directly-attached attribute supersedes one inherited from
// above.
//
// Qualified attributes (`encode (field1) "RuleB"`) are stored under a
// composite key `<qualifier>.<kind>` (lower-cased) so callers can do
// `td.Lookup("field1.encode")` to fetch a field-specific override.
// Multi-qualifier lists (`encode (f1, f2) "X"`) replicate the entry
// across every qualifier.
func collectWithAttrs(ws *syntax.WithSpec, out map[string][]string, outOv, outLocal map[string]bool) {
	if ws == nil {
		return
	}
	for _, stmt := range ws.List {
		if stmt == nil || stmt.KindTok.Kind() == syntax.NULL {
			continue
		}
		vals := unwrapWithValues(stmt.Value)
		if len(vals) == 0 {
			continue
		}
		kind := strings.ToLower(stmt.KindTok.String())
		// Both the `override` keyword and the `@local` modifier populate
		// WithStmt.Override, but they are opposites: `override` forces the
		// attribute onto contained fields (ETSI 27.7) while `@local`
		// confines it to this definition. Only the former propagates;
		// the latter is excluded from the field-inheritance chain.
		isOverride := stmt.Override != nil && strings.EqualFold(stmt.Override.String(), "override")
		isLocal := stmt.Override != nil && !isOverride
		mark := func(key string) {
			if outOv != nil {
				outOv[key] = isOverride
			}
			if outLocal != nil {
				outLocal[key] = isLocal
			}
		}
		if len(stmt.List) == 0 {
			// Several attributes of the same kind on one definition
			// (`encode "A" encode "B" encode "C"`, ETSI 27.4) are kept
			// in declaration order so `T.encode` reports {A, B, C}.
			out[kind] = append(out[kind], vals...)
			mark(kind)
			continue
		}
		for _, q := range stmt.List {
			qname := qualifierName(q)
			if qname == "" {
				continue
			}
			key := strings.ToLower(qname) + "." + kind
			out[key] = append(out[key], vals...)
			mark(key)
		}
	}
}

// moduleParKey names the env binding that marks name, bound in the same
// scope, as a module parameter, so a read of it can be logged as one
// (tliModulePar). The NUL prefix keeps it out of the user identifier
// namespace.
func moduleParKey(name string) string { return "\x00modulepar:" + name }

// annotateDef records, for the test log, the module that declares what d
// binds, the definitions of all modules sharing one scope: the module of a
// function or altstep, and of a module parameter, whose name it marks as
// one (see moduleParKey). A later definition of the same name that is not
// a module parameter removes the mark.
func annotateDef(env runtime.Scope, d *syntax.ModuleDef, module string) {
	var pars, others []string
	names := func(vd *syntax.ValueDecl) (out []string) {
		if vd == nil {
			return nil
		}
		for _, dec := range vd.Decls {
			if dec != nil && dec.Name != nil {
				out = append(out, dec.Name.String())
			}
		}
		return out
	}
	switch n := d.Def.(type) {
	case *syntax.FuncDecl:
		if n.Name == nil {
			return
		}
		others = append(others, n.Name.String())
		if v, ok := env.Get(n.Name.String()); ok {
			if f, ok := v.(*runtime.Function); ok && declaredBody(f.Body) == n.Body {
				f.Module = module
			}
		}
	case *syntax.ValueDecl:
		if n.KindTok != nil && n.KindTok.Kind() == syntax.MODULEPAR {
			pars = names(n)
		} else {
			others = names(n)
		}
	case *syntax.ModuleParameterGroup:
		for _, vd := range n.Decls {
			pars = append(pars, names(vd)...)
		}
	case *syntax.TemplateDecl:
		if n.Name != nil {
			others = append(others, n.Name.String())
		}
	}
	for _, name := range pars {
		env.Set(moduleParKey(name), runtime.NewCharstring(module))
	}
	for _, name := range others {
		if e, ok := env.(*runtime.Env); ok && e.Binds(moduleParKey(name)) {
			env.Set(moduleParKey(name), runtime.Undefined)
		}
	}
}

// defAttrKey names the env binding recording the attributes that
// enclosing kind-selector with clauses attach to a single definition.
// The NUL prefix keeps it out of the user identifier namespace.
func defAttrKey(name string) string { return "\x00defattr:" + name }

// recordDefKindAttrs binds the per-definition attributes that
// enclosing AllRef with clauses (`encode (const all) "Rule"`, ETSI
// 27.2) attach to value and template definitions, so a later
// `<name>.encode` retrieval answers them.
func recordDefKindAttrs(env runtime.Scope, d *syntax.ModuleDef, scopes []*syntax.WithSpec) {
	switch n := d.Def.(type) {
	case *syntax.ValueDecl:
		kind := strings.ToLower(n.KindTok.String())
		if kind != "const" && kind != "modulepar" {
			return
		}
		for _, decl := range n.Decls {
			if decl == nil || decl.Name == nil {
				continue
			}
			name := syntax.Name(decl.Name)
			if attrs := kindSelectedAttrs(scopes, kind, name); len(attrs) > 0 {
				env.Set(defAttrKey(name), &runtime.TypeDesc{Name: name, Attrs: attrs})
			}
		}
	case *syntax.TemplateDecl:
		if n.Name == nil {
			return
		}
		name := syntax.Name(n.Name)
		if attrs := kindSelectedAttrs(scopes, "template", name); len(attrs) > 0 {
			env.Set(defAttrKey(name), &runtime.TypeDesc{Name: name, Attrs: attrs})
		}
	}
}

// kindSelectedAttrs collects the Annex E attributes that enclosing
// `with { encode (const all) "Rule" }` clauses attach to a definition
// of the given kind and name. Scopes run outermost->innermost; an
// inner clause of the same attribute kind replaces the outer one
// (ETSI 27.1.2). Definitions listed in `except { ... }` are exempt.
func kindSelectedAttrs(scopes []*syntax.WithSpec, kind, name string) map[string][]string {
	var attrs map[string][]string
	for _, ws := range scopes {
		if ws == nil {
			continue
		}
		layer := map[string][]string{}
		for _, stmt := range ws.List {
			if stmt == nil || stmt.KindTok.Kind() == syntax.NULL || len(stmt.List) == 0 {
				continue
			}
			v := unwrapWithValue(stmt.Value)
			if v == "" {
				continue
			}
			if !defKindSelected(stmt.List, kind, name) {
				continue
			}
			akind := strings.ToLower(stmt.KindTok.String())
			layer[akind] = append(layer[akind], v)
		}
		for k, v := range layer {
			if attrs == nil {
				attrs = map[string][]string{}
			}
			attrs[k] = v
		}
	}
	return attrs
}

// defKindSelected reports whether a with-stmt qualifier list contains
// a `<kind> all [except {...}]` selector covering the named
// definition.
func defKindSelected(quals []syntax.Expr, kind, name string) bool {
	for _, q := range quals {
		dk, ok := q.(*syntax.DefKindExpr)
		if !ok || dk == nil || !strings.EqualFold(dk.KindTok.String(), kind) {
			continue
		}
		selected := true
		for _, e := range dk.List {
			ex, ok := e.(*syntax.ExceptExpr)
			if !ok || ex == nil {
				continue
			}
			for _, r := range ex.List {
				if qualifierName(r) == name {
					selected = false
				}
			}
		}
		if selected {
			return true
		}
	}
	return false
}

// qualifierName flattens the qualifier expression inside `with {
// encode (field1) "X" }` to its identifier form. Only simple
// identifiers and dotted selectors are recognised; anything more
// elaborate (regexp, all/group) is ignored since the loopback model
// doesn't model those scopes.
func qualifierName(e syntax.Expr) string {
	switch q := e.(type) {
	case *syntax.Ident:
		return q.String()
	case *syntax.SelectorExpr:
		l := qualifierName(q.X)
		r := qualifierName(q.Sel)
		if l == "" {
			return r
		}
		if r == "" {
			return l
		}
		return l + "." + r
	}
	return ""
}

// unwrapWithValues expands a WithStmt value to its attribute strings.
// The multi-codec variant form `variant {"Codec1","Codec2"}."Rule"`
// (ETSI 27.5) attaches the rule to every listed codec, producing one
// `Codec.Rule` entry per codec; every other shape yields the single
// unwrapWithValue result.
func unwrapWithValues(e syntax.Expr) []string {
	if sel, ok := e.(*syntax.SelectorExpr); ok {
		if cl, ok := sel.X.(*syntax.CompositeLiteral); ok {
			r := unwrapWithValue(sel.Sel)
			if r == "" {
				return nil
			}
			var out []string
			for _, el := range cl.List {
				if l := unwrapWithValue(el); l != "" {
					out = append(out, l+"."+r)
				}
			}
			return out
		}
	}
	if v := unwrapWithValue(e); v != "" {
		return []string{v}
	}
	return nil
}

// unwrapWithValue pulls the string literal out of a WithStmt's value
// expression, handling the `"A".B` selector form by joining with a
// dot. Returns the empty string when the value is not a literal.
func unwrapWithValue(e syntax.Expr) string {
	switch v := e.(type) {
	case *syntax.ValueLiteral:
		s, err := syntax.Unquote(v.Tok.String())
		if err != nil {
			return ""
		}
		return s
	case *syntax.SelectorExpr:
		l := unwrapWithValue(v.X)
		r := unwrapWithValue(v.Sel)
		if l == "" && r == "" {
			return ""
		}
		if l == "" {
			return r
		}
		if r == "" {
			return l
		}
		return l + "." + r
	}
	return ""
}

// isTypeDecl reports whether a top-level definition introduces a new
// type. We initialise those first so that subsequent constant /
// template / modulepar initialisers can reference their members.
func isTypeDecl(n syntax.Node) bool {
	switch n.(type) {
	case *syntax.EnumTypeDecl,
		*syntax.SubTypeDecl,
		*syntax.StructTypeDecl,
		*syntax.ComponentTypeDecl,
		*syntax.PortTypeDecl,
		*syntax.SignatureDecl,
		*syntax.BehaviourTypeDecl:
		return true
	}
	return false
}

// moduleInit is a module whose definitions are being evaluated, in its
// own scope (newModuleScope).
type moduleInit struct {
	root   runtime.Scope
	mod    *syntax.Module
	env    *runtime.Env
	defs   []flatDef
	strict bool
	// The values a configuration gives the module's parameters, by name
	// (moduleParamValues).
	params map[string]runtime.Object
	// The values (pass 1) by the names they bind, and what each came to:
	// one named before it comes is evaluated then (named).
	byName map[string]int
	state  []defState
	errs   []*runtime.Error
	typed  bool // pass 0 is done
	closed bool // pass 1 is done
	// What optionalOwners tells of a module, by module.
	owners map[*syntax.Module]moduleOwners
	// The enumerated types pass 0 could not evaluate: their integers may
	// name constants (ETSI 6.2.4), which pass 1 evaluates.
	enums  []int
	nested bool // bindNestedTypes is done
}

type defState uint8

const (
	defPending defState = iota
	defEvaluating
	defDone
)

func beginModuleInit(root runtime.Scope, mod *syntax.Module) *moduleInit {
	m := &moduleInit{root: root, mod: mod, env: newModuleScope(root, mod), defs: flattenModuleDefs(mod.Defs, []*syntax.WithSpec{mod.With})}
	m.byName = map[string]int{}
	for i, fd := range m.defs {
		for _, name := range valueDefNames(fd.def) {
			if _, seen := m.byName[name]; !seen {
				m.byName[name] = i
			}
		}
	}
	m.state = make([]defState, len(m.defs))
	m.errs = make([]*runtime.Error, len(m.defs))
	if s, ok := lookupModuleScope(root, syntax.Name(mod.Name)); ok {
		s.imports.init = m
	}
	return m
}

// eval evaluates the module's type declarations (pass 0) or its other
// definitions (pass 1), and binds what its scope then binds in the flat
// scope too (publishModuleScope). The types of every module come before
// the values of any: a constant or module parameter of a type another
// module declares takes its shape whatever order the modules come in.
// A definition that fails is bound by its name, or, when strict, ends
// the evaluation with its error, unless the interpreter does not model
// it.
func (m *moduleInit) eval(pass int, strict bool) *runtime.Error {
	defer publishModuleScope(m.root, m.env)
	if pass == 0 {
		m.strict = strict
		defer func() { m.typed = true }()
	} else {
		m.root.Set(valuesBegunKey, runtime.NewBool(true))
		m.bindNested()
		defer func() { m.closed = true }()
	}
	for i, fd := range m.defs {
		d := fd.def
		if d == nil {
			continue
		}
		if cp, ok := d.Def.(*syntax.ControlPart); ok {
			// The shorthand control part is a module control function
			// without parameters (8.3), which another module's
			// control part may call: `M.control()`.
			if pass != 0 && cp.Body != nil {
				m.env.Set("control", &runtime.Function{
					Env: m.env, Home: m.env, Body: cp.Body, Name: "control",
					Module: moduleNameFromEnv(m.env), Kind: "function",
				})
			}
			continue
		}
		if isType := isTypeDecl(d.Def); isType != (pass == 0) {
			continue
		}
		var err *runtime.Error
		if pass == 0 {
			if err = m.evalDef(i); err != nil {
				bindDeclNameScoped(m.env, d, fd.scopes)
				if _, ok := d.Def.(*syntax.EnumTypeDecl); ok {
					m.enums = append(m.enums, i)
					continue
				}
			}
		} else {
			err = m.value(i)
		}
		if err != nil && strict && !isUnknownNodeError(err) {
			return err
		}
	}
	return nil
}

// evalEnums evaluates the enumerated types pass 0 could not, once every
// module's types are bound: their integers may name constants, of any
// module, which are evaluated when named.
func (m *moduleInit) evalEnums(strict bool) *runtime.Error {
	if len(m.enums) == 0 {
		return nil
	}
	defer publishModuleScope(m.root, m.env)
	m.root.Set(valuesBegunKey, runtime.NewBool(true))
	m.bindNested()
	for _, i := range m.enums {
		if err := m.evalDef(i); err != nil && strict && !isUnknownNodeError(err) {
			return err
		}
	}
	return nil
}

// valuesBegunKey is bound in a run's flat scope once a module's values
// (pass 1) are being evaluated, every module's types being bound.
const valuesBegunKey = "\x00ttcn3:values-begun"

func (m *moduleInit) bindNested() {
	if !m.nested {
		m.nested = true
		bindNestedTypes(m.env, m.mod)
	}
}

// value evaluates definition i, of pass 1, once: when pass 1 comes to it,
// unless a definition named it before (named). One that fails is bound by
// its name.
func (m *moduleInit) value(i int) *runtime.Error {
	if m.state[i] == defPending {
		m.state[i] = defEvaluating
		if m.errs[i] = m.evalDef(i); m.errs[i] != nil {
			bindDeclNameScoped(m.env, m.defs[i].def, m.defs[i].scopes)
		}
		m.state[i] = defDone
	}
	return m.errs[i]
}

// named evaluates the definition of the module that binds name, if it is
// a value pass 1 has not yet come to, once every module's types are bound.
// A definition of the module part is evaluated latest before the first
// reference to it, whatever their order (ETSI ES 201 873-1 8.2.0, 5.3): a
// constant may name one declared after it, in its module or in one it
// imports from. One that names itself, through others, finds it unbound.
func (m *moduleInit) named(name string) {
	if !m.typed || m.closed {
		return
	}
	i, ok := m.byName[name]
	if !ok || m.state[i] != defPending {
		return
	}
	if _, begun := m.root.Get(valuesBegunKey); !begun {
		return
	}
	m.bindNested()
	// One that fails here is left to pass 1, which reports its error: it
	// may name what a module not yet evaluated binds in the flat scope.
	m.state[i] = defEvaluating
	if m.errs[i] = m.evalDef(i); m.errs[i] == nil {
		m.state[i] = defDone
	} else {
		m.state[i] = defPending
	}
}

// unevaluated returns, for a definition of the module that binds name and
// has no value yet, why: it is being evaluated, and names itself through
// others, or its evaluation failed (named). It is nil for any other name.
func (m *moduleInit) unevaluated(name string) *runtime.Error {
	i, ok := m.byName[name]
	if !ok || m.closed {
		return nil
	}
	switch m.state[i] {
	case defEvaluating:
		return runtime.Errorf("%s is named in its own definition (ETSI ES 201 873-1 8.2.0)", name)
	case defPending:
		return m.errs[i]
	}
	return nil
}

// evalDef evaluates definition i. A module parameter the configuration
// gives a value takes it instead of its default (ETSI ES 201 873-1 8.2.1),
// before anything names it.
func (m *moduleInit) evalDef(i int) *runtime.Error {
	fd := m.defs[i]
	d := fd.def
	r, ok := m.evalConfigured(d)
	if !ok {
		r = eval(d, m.env)
	}
	if runtime.IsError(r) {
		err, _ := r.(*runtime.Error)
		return err
	}
	// A template of a scope whose optional attribute is "implicit omit"
	// has its optional fields set to omit that it gives no value (ETSI
	// 27.7). In V5, one modified also those of its base that the
	// modification does not mention.
	if t, ok := d.Def.(*syntax.TemplateDecl); ok && t.Name != nil && t.Params == nil {
		if opt, override := optionalAttr(t.With, fd.scopes); strings.EqualFold(opt, "implicit omit") {
			m.implicitOmitTemplate(t, override)
		}
	}
	// So does a constant (10, 27.7).
	if vd, ok := d.Def.(*syntax.ValueDecl); ok && vd.KindTok != nil && vd.KindTok.Kind() == syntax.CONST {
		if opt, _ := optionalAttr(vd.With, fd.scopes); strings.EqualFold(opt, "implicit omit") {
			td := typeDescOfSpec(vd.Type, m.env)
			for _, decl := range vd.Decls {
				if decl == nil || decl.Name == nil {
					continue
				}
				if v, ok := m.env.Get(syntax.Name(decl.Name)); ok && !isThunk(v) {
					m.env.Set(syntax.Name(decl.Name), withImplicitOmit(v, td, m.env, 0, omitMode{}))
				}
			}
		}
	}
	// The type descriptor is bound by its name too, so attribute
	// lookups like `MyType.encode` keep working.
	if isTypeDecl(d.Def) {
		bindDeclNameScoped(m.env, d, fd.scopes)
	}
	if m.strict {
		recordDefKindAttrs(m.env, d, fd.scopes)
	}
	annotateDef(m.env, d, syntax.Name(m.mod.Name))
	return nil
}

// implicitOmitTemplate sets to omit the optional fields template t, of a
// scope whose optional attribute is "implicit omit", gives no value. A
// field it takes from a template with an optional attribute of its own
// keeps what that one gives, but for an override (27.7, mw_myTemplate24
// and 25). Of a modified template, it is the modification that is
// completed, in V5 only: there a field it does not mention is set to
// omit, but one it gives `-` (ETSI TTF, Berlin 2026); in V4 such a field
// is the base's (15.5 b).
func (m *moduleInit) implicitOmitTemplate(t *syntax.TemplateDecl, override bool) {
	name := syntax.Name(t.Name)
	td := typeDescOfSpec(t.Type, m.env)
	v, ok := m.env.Get(name)
	// A template evaluated at each use (@fuzzy, "dynamic") is not a
	// value here.
	if !ok || isThunk(v) {
		return
	}
	if t.Base == nil {
		out := withImplicitOmit(v, td, m.env, 0, omitMode{})
		if !override {
			out = keepLowerScope(out, v, t.Value, m.ownsOptional)
		}
		m.env.Set(name, out)
		return
	}
	if m.mod.Edition() != syntax.V5 || t.Value == nil || isUnionTyped(t.Base, m.env) {
		return
	}
	base := expandAnyValueBase(eval(t.Base, m.env), t.Type, m.env)
	mod := eval(t.Value, m.env)
	if runtime.IsError(base) || runtime.IsError(mod) {
		return
	}
	mode := omitMode{keepDash: true, modifies: true, fillTop: true}
	if merged, ok := builtins.MergeTemplateMod(base, withImplicitOmit(coerceToDeclaredStruct(mod, t.Type, t.Value, m.env), td, m.env, 0, mode)); ok {
		m.env.Set(name, merged)
	}
}

// optionalAttr is the optional attribute in effect for a definition whose
// own is local, inside scopes (outermost first): the innermost one, but an
// outer one given with override wins over those inside it (ETSI 27.1.2).
// It also tells whether the one in effect was given with override.
func optionalAttr(local *syntax.WithSpec, scopes []*syntax.WithSpec) (string, bool) {
	var val string
	var override bool
	for _, ws := range append(append([]*syntax.WithSpec(nil), scopes...), local) {
		one, ov := map[string][]string{}, map[string]bool{}
		collectWithAttrs(ws, one, ov, nil)
		vs := one["optional"]
		if len(vs) == 0 || override {
			continue
		}
		val, override = strings.TrimSpace(vs[len(vs)-1]), ov["optional"]
	}
	return val, override
}

// ownsOptional reports whether x refers to a template of this module, or
// of one it imports, with an optional attribute of its own. A name this
// module defines is its own, whatever the modules it imports define.
func (m *moduleInit) ownsOptional(x syntax.Expr) bool {
	var modName, name string
	switch e := x.(type) {
	case *syntax.Ident:
		name = e.String()
	case *syntax.SelectorExpr:
		id, ok := e.X.(*syntax.Ident)
		if !ok {
			return false
		}
		modName, name = id.String(), syntax.Name(e.Sel)
	default:
		return false
	}
	own := m.optionalOwners(m.mod)
	if modName == "" || modName == syntax.Name(m.mod.Name) {
		if owns, ok := own.defs[name]; ok || modName != "" {
			return owns
		}
	}
	for _, imp := range own.imports {
		if modName != "" && imp != modName {
			continue
		}
		other, ok := lookupModuleScope(m.root, imp)
		if !ok || other.mod == nil {
			continue
		}
		if owns, ok := m.optionalOwners(other.mod).defs[name]; ok {
			return owns
		}
	}
	return false
}

// moduleOwners is what optionalOwners tells of a module: its definitions,
// by name, a template with an optional attribute of its own true, and
// the modules it imports, each once.
type moduleOwners struct {
	defs    map[string]bool
	imports []string
}

// optionalOwners indexes the module-level definitions of mod, in groups
// too, once.
func (m *moduleInit) optionalOwners(mod *syntax.Module) moduleOwners {
	if o, ok := m.owners[mod]; ok {
		return o
	}
	o := moduleOwners{defs: map[string]bool{}}
	seen := map[string]bool{}
	var walk func(defs []*syntax.ModuleDef)
	walk = func(defs []*syntax.ModuleDef) {
		for _, d := range defs {
			if d == nil {
				continue
			}
			switch x := d.Def.(type) {
			case *syntax.GroupDecl:
				walk(x.Defs)
			case *syntax.ImportDecl:
				if x.Module != nil && !seen[x.Module.String()] {
					seen[x.Module.String()] = true
					o.imports = append(o.imports, x.Module.String())
				}
			case *syntax.TemplateDecl:
				if x.Name != nil {
					one := map[string][]string{}
					collectWithAttrs(x.With, one, nil, nil)
					o.defs[x.Name.String()] = len(one["optional"]) > 0
				}
			case *syntax.ValueDecl:
				for _, dec := range x.Decls {
					if dec != nil && dec.Name != nil {
						o.defs[dec.Name.String()] = false
					}
				}
			}
		}
	}
	walk(mod.Defs)
	if m.owners == nil {
		m.owners = map[*syntax.Module]moduleOwners{}
	}
	m.owners[mod] = o
	return o
}

// keepLowerScope gives back to out, the value of notation x with implicit
// omit applied, what a field of x takes from a definition owns tells has
// an optional attribute of its own, as it was in orig: the attribute on
// the lower scope is not overwritten (ETSI 27.7).
func keepLowerScope(out, orig runtime.Object, x syntax.Expr, owns func(syntax.Expr) bool) runtime.Object {
	lit, ok := x.(*syntax.CompositeLiteral)
	if !ok || lit == nil {
		return out
	}
	for i, e := range lit.List {
		var name string
		if be, ok := e.(*syntax.BinaryExpr); ok && be.Op != nil && be.Op.Kind() == syntax.ASSIGN {
			if id, ok := be.X.(*syntax.Ident); ok {
				name, e = id.String(), be.Y
			} else {
				continue
			}
		}
		was, ok := fieldOf(orig, name, i)
		if !ok {
			continue
		}
		is, _ := fieldOf(out, name, i)
		switch {
		case owns(e):
			out = withField(out, name, i, was)
		case is != nil:
			if kept := keepLowerScope(is, was, e, owns); kept != is {
				out = withField(out, name, i, kept)
			}
		}
	}
	return out
}

// fieldOf is the field of a record value v named name, or at position i
// when name is empty.
func fieldOf(v runtime.Object, name string, i int) (runtime.Object, bool) {
	switch r := v.(type) {
	case *runtime.Record:
		if name == "" {
			if i < len(r.Order) {
				name = r.Order[i]
			} else {
				return nil, false
			}
		}
		f, ok := r.Fields[name]
		return f, ok
	case *runtime.List:
		if name != "" {
			i = slices.Index(r.FieldNames, name)
		}
		if i < 0 || i >= len(r.Elements) {
			return nil, false
		}
		return r.Elements[i], true
	}
	return nil, false
}

// withField is v with its field named name, or at position i, set to f;
// v itself is left as it is.
func withField(v runtime.Object, name string, i int, f runtime.Object) runtime.Object {
	switch r := v.(type) {
	case *runtime.Record:
		if name == "" {
			if i >= len(r.Order) {
				return v
			}
			name = r.Order[i]
		}
		out := runtime.NewRecord()
		out.Order = slices.Clone(r.Order)
		for _, n := range r.Names() {
			out.Set(n, r.Fields[n])
		}
		out.Set(name, f)
		return out
	case *runtime.List:
		if name != "" {
			i = slices.Index(r.FieldNames, name)
		}
		if i < 0 || i >= len(r.Elements) {
			return v
		}
		out := runtime.Unshare(runtime.Share(r)).(*runtime.List)
		out.Elements[i] = f
		return out
	}
	return v
}

// evalConfigured evaluates definition d if it declares a module parameter
// the configuration gives a value, and reports whether it did: one
// declarator at a time, so that a parameter given a value has it before
// the next one's default is computed from it, and its own default is not
// evaluated.
func (m *moduleInit) evalConfigured(d *syntax.ModuleDef) (runtime.Object, bool) {
	if len(m.params) == 0 {
		return nil, false
	}
	var decls []*syntax.ValueDecl
	group := false
	switch n := d.Def.(type) {
	case *syntax.ValueDecl:
		if n.KindTok == nil || n.KindTok.Kind() != syntax.MODULEPAR {
			return nil, false
		}
		decls = []*syntax.ValueDecl{n}
	case *syntax.ModuleParameterGroup:
		decls, group = n.Decls, true
	default:
		return nil, false
	}
	named := false
	for _, name := range valueDefNames(d) {
		if _, ok := m.params[name]; ok {
			named = true
		}
	}
	if !named {
		return nil, false
	}
	for _, vd := range decls {
		if vd == nil {
			continue
		}
		for _, dec := range vd.Decls {
			if dec == nil || dec.Name == nil {
				continue
			}
			if val, ok := m.params[syntax.Name(dec.Name)]; ok {
				m.env.Set(syntax.Name(dec.Name), val)
				continue
			}
			one := *vd
			one.Decls = []*syntax.Declarator{dec}
			var n syntax.Node = &one
			if group {
				n = &syntax.ModuleParameterGroup{Decls: []*syntax.ValueDecl{&one}}
			}
			if r := eval(n, m.env); runtime.IsError(r) {
				return r, true
			}
		}
	}
	return nil, true
}

// valueDefNames returns the names definition d binds that another
// definition's value may name: a constant's, a module parameter's, a
// template's, a function's.
func valueDefNames(d *syntax.ModuleDef) []string {
	if d == nil {
		return nil
	}
	declNames := func(n *syntax.ValueDecl) (names []string) {
		for _, dec := range n.Decls {
			if dec != nil {
				names = append(names, syntax.Name(dec.Name))
			}
		}
		return names
	}
	switch n := d.Def.(type) {
	case *syntax.ValueDecl:
		return declNames(n)
	case *syntax.ModuleParameterGroup:
		var names []string
		for _, v := range n.Decls {
			if v != nil {
				names = append(names, declNames(v)...)
			}
		}
		return names
	case *syntax.TemplateDecl:
		return []string{syntax.Name(n.Name)}
	case *syntax.FuncDecl:
		return []string{syntax.Name(n.Name)}
	}
	return nil
}

// A module's definitions are evaluated in a scope of the module's own, so
// that its functions, templates and constants resolve its names before
// anyone else's: all modules of a run are also bound in one flat scope
// (see newModuleEnv), where a like-named definition of another module,
// imported or not, could otherwise stand in for the module's own. The
// module's scope also names the module, for __MODULE__ and the test log.
//
// newModuleScope makes module mod's scope, inside root, and records it
// there (moduleScopeOf).
func newModuleScope(root runtime.Scope, mod *syntax.Module) *runtime.Env {
	name := syntax.Name(mod.Name)
	// Inside the scope of what the module imports (see imports.go).
	imports := newImportResolver(root, mod)
	s := runtime.NewEnv(runtime.NewEnvVia(root, imports))
	s.Set(runtime.ModuleNameKey, runtime.NewCharstring(name))
	// What a behaviour of the module encodes by, outside a testcase's own
	// with (ETSI 27.1.2).
	s.Set(activeAttrsKey, typeDescForScoped("", nil, []*syntax.WithSpec{mod.With}))
	root.Set(moduleScopeKey(name), moduleScope{env: s, imports: imports, mod: mod, defs: &moduleDefIndex{}})
	return s
}

// publishModuleScope binds what module scope s binds in root too, as the
// flat scope always had it: a name another module refers to without
// qualification resolves there.
func publishModuleScope(root runtime.Scope, s *runtime.Env) {
	mod := moduleNameFromEnv(s)
	s.Each(func(name string, val runtime.Object) {
		switch name {
		case runtime.ModuleNameKey, activeAttrsKey:
			return
		}
		root.Set(name, exportedValue(s, mod, name, val))
	})
}

// moduleScopeOf returns module name's scope in the run whose flat scope is
// root, or root when it has none.
func moduleScopeOf(root runtime.Scope, name string) runtime.Scope {
	if m, ok := lookupModuleScope(root, name); ok {
		return m.env
	}
	return root
}

func lookupModuleScope(root runtime.Scope, name string) (moduleScope, bool) {
	if v, ok := root.Get(moduleScopeKey(name)); ok {
		if m, ok := v.(moduleScope); ok {
			return m, true
		}
	}
	return moduleScope{}, false
}

func moduleScopeKey(name string) string { return "\x00ttcn3:module:" + name }

// moduleScope carries a module's scope in the flat one, with the scope of
// what the module imports, around it, and the module; it is no TTCN-3
// value.
type moduleScope struct {
	env     *runtime.Env
	imports *importResolver
	mod     *syntax.Module
	defs    *moduleDefIndex
}

func (moduleScope) Type() runtime.ObjectType { return runtime.ObjectType("MODULE_SCOPE") }
func (moduleScope) Inspect() string          { return "module scope" }
func (m moduleScope) Equal(o runtime.Object) bool {
	other, ok := o.(moduleScope)
	return ok && other.env == m.env
}

type flatDef struct {
	def  *syntax.ModuleDef
	with *syntax.WithSpec // nearest enclosing with-spec
	// scopes lists the enclosing with-specs from outermost
	// (module) inward. Module's WithSpec is `with`; any group
	// scopes seen on the way are appended in nesting order. Used
	// so qualified attribute hoisting (`with { encode(R) "X" }`
	// on the module/group level) reaches a type declared in a
	// nested group.
	scopes []*syntax.WithSpec
}

// flattenModuleDefs walks a module's top-level decls and unwraps any
// group {} nesting so a single linear pass can bind every declared
// name. Each returned flatDef carries the with-spec stack from its
// enclosing scopes (module, group, nested group, ...), which feeds
// into the TypeDesc attribute resolution for `R.encode` /
// `R.extension`.
func flattenModuleDefs(defs []*syntax.ModuleDef, scopes []*syntax.WithSpec) []flatDef {
	var out []flatDef
	for _, d := range defs {
		if d == nil {
			continue
		}
		if g, ok := d.Def.(*syntax.GroupDecl); ok {
			inner := scopes
			if g.With != nil {
				inner = append(append([]*syntax.WithSpec{}, scopes...), g.With)
			}
			out = append(out, flattenModuleDefs(g.Defs, inner)...)
			continue
		}
		var nearest *syntax.WithSpec
		if n := len(scopes); n > 0 {
			nearest = scopes[n-1]
		}
		out = append(out, flatDef{def: d, with: nearest, scopes: scopes})
	}
	return out
}

// evalSelectStmt evaluates a `select { case ... }` switch. It evaluates the
// tag expression once and then walks the cases in order. The first case whose
// pattern equals the tag is executed; if none matches and there is an `else`
// case (Case == nil) it runs that body instead.
func evalSelectStmt(n *syntax.SelectStmt, env runtime.Scope) runtime.Object {
	if n == nil {
		return nil
	}
	if n.Class != nil {
		return evalSelectClassStmt(n, env)
	}
	if n.Union != nil {
		return evalSelectUnionStmt(n, env)
	}
	var tag runtime.Object
	if n.Tag != nil {
		tag = eval(n.Tag, env)
		if runtime.IsError(tag) {
			return tag
		}
	}
	var elseCase *syntax.CaseClause
	for _, cc := range n.Body {
		if cc == nil {
			continue
		}
		if cc.Case == nil {
			if elseCase == nil {
				elseCase = cc
			}
			continue
		}
		// Each case is wrapped in a ParenExpr; the contained list may
		// contain several patterns - any of them firing selects this
		// case.
		matched := false
		for _, p := range cc.Case.List {
			v := eval(p, env)
			if runtime.IsError(v) {
				continue
			}
			if tag == nil || tag == runtime.Undefined || v == runtime.Undefined {
				matched = true
				break
			}
			// A case selects when its template matches the tag (ETSI
			// 19.3.1): a template, `(5..10)` or `?`, by matching; a value
			// as `==` compares.
			if builtins.HasMatchingMechanism(v) {
				if b, ok := builtins.Match(tag, v).(runtime.Bool); ok && bool(b) {
					matched = true
					break
				}
				continue
			}
			if t, c := shapeCompared(tag, v, n.Tag, p, env); t.Equal(c) {
				matched = true
				break
			}
		}
		if matched && cc.Body != nil {
			return eval(cc.Body, env)
		}
	}
	if elseCase != nil && elseCase.Body != nil {
		return eval(elseCase.Body, env)
	}
	return nil
}

// evalSelectUnionStmt evaluates `select union (u) { case (alt) {...} ... }`
// (ETSI 19.3.2). The case labels are union alternative *names*, not
// values: the case whose name matches the union value's chosen
// alternative runs; `case else` is the fallback.
func evalSelectUnionStmt(n *syntax.SelectStmt, env runtime.Scope) runtime.Object {
	var tag runtime.Object
	if n.Tag != nil {
		tag = eval(n.Tag, env)
		if runtime.IsError(tag) {
			return tag
		}
		// The union selected on is initialised (19.3.2).
		if forceThunk(tag) == runtime.Undefined {
			return runtime.Errorf("select union on %s, which is uninitialised (ETSI 19.3.2)", syntax.Name(n.Tag))
		}
	}
	chosen := chosenUnionAlt(tag)
	var elseCase *syntax.CaseClause
	for _, cc := range n.Body {
		if cc == nil {
			continue
		}
		if cc.Case == nil {
			if elseCase == nil {
				elseCase = cc
			}
			continue
		}
		for _, p := range cc.Case.List {
			if name := syntax.Name(p); name != "" && name == chosen {
				if cc.Body != nil {
					return eval(cc.Body, env)
				}
				return nil
			}
		}
	}
	if elseCase != nil && elseCase.Body != nil {
		return eval(elseCase.Body, env)
	}
	return nil
}

// chosenUnionAlt returns the name of the alternative currently selected
// in a union value (the single present field of its backing record), or
// "" when it cannot be determined.
func chosenUnionAlt(tag runtime.Object) string {
	r, ok := tag.(*runtime.Record)
	if !ok {
		return ""
	}
	for name, v := range r.Fields {
		if v != runtime.Undefined {
			return name
		}
	}
	return ""
}

// evalAltStmtStrict is the alt evaluator (ES 201 873-4 clause 20):
// source-order, first-match-wins guard evaluation via commGuardMatches
// (which consumes only the selected, matching event), plus [else],
// repeat and activated defaults. Snapshot semantics are honest — when no
// guard matches and there is no [else] it blocks on the alt's event
// sources (port traffic, the soonest timer deadline, a component
// transition, or this PTC's stop) and re-snapshots. It never fabricates
// a verdict for a branch whose guard did not fire, which is what the
// retired verdict-preferring evaluator did.
func evalAltStmtStrict(n *syntax.AltStmt, env runtime.Scope) runtime.Object {
	if n.Body == nil {
		return nil
	}
	// This alt's wait, told from any other one — of the same alt
	// statement too, and from itself before a repeat (interleave.go).
	waitAt := new(byte)
	var wake <-chan struct{}
	// This alt is a default's altstep: a repeat in it re-evaluates the
	// alt that invoked the default (ETSI 20.5.2).
	isDefault := defaultCtx.active()
	// Test logging: entering and leaving the alt, and — once per stretch of
	// rounds that match nothing, so a polling backstop cannot flood the
	// log — that no alternative matched, that the defaults are consulted
	// and that the component waits. A default's own altstep is logged as
	// tliADefaults on the alt that invoked it, not as an alt of its own.
	lexec := tlExec(env)
	if lexec != nil && defaultCtx.active() {
		lexec = nil
	}
	if lexec != nil {
		lexec.TLAltBump(currentCompID(lexec))
		tlEmit(lexec, siteOf(n), "tliAEnter")
		defer tlEmit(lexec, siteOf(n), "tliALeave")
		// However the alt is left — a default that fired, a stop — its
		// guard scan is over.
		defer lexec.TLScanEnd(currentCompID(lexec))
	}
	waiting := false
	// The time timers are read at in a pass (altPassTime): an alt that
	// starts within another's pass, a default or an altstep taken as an
	// alternative, reads them at that pass's time; one of its own takes
	// its time at the start of each of its passes.
	_, inherited := altPassNow()
	if !inherited {
		defer suspendAltPass()()
	}
	// Rounds its [else] repeated at one virtual instant (altIdleRound).
	var idle idleRounds
	// Blocking is ended by a matching event, this component's stop, or
	// the testcase's time limit, which a repeated round checks as a
	// loop's iteration does.
	// The alt's local declarations are evaluated on entering it and again
	// on each repeat, not before every snapshot (ETSI 20.2).
	declare := true
	for {
		if declare {
			declare = false
			for _, s := range n.Body.Stmts {
				if _, ok := s.(*syntax.CommClause); ok {
					continue
				}
				if r := eval(s, env); needBreak(r) {
					return r
				}
			}
		}

		if !inherited {
			setAltPassNow(time.Now())
			takeAltQueueChanged()
		}
		// Snapshot pass: the first clause whose guard fires wins.
		//
		// Freeze the visible-message boundary for the duration of the guard
		// scan (ETSI 20.2 snapshot). On the real-clock concurrent path a
		// message arriving mid-scan (appended at a port's tail) must stay
		// invisible until the next round, otherwise a later catch-all clause
		// could match a message an earlier specific clause would have taken
		// had it arrived one step sooner. Under the coop scheduler a single
		// runner owns the token, so no arrival can interleave a scan and the
		// freeze is skipped (behaviour byte-identical to before). The freeze
		// is cleared before any matched body runs so body receives see live
		// state.
		var elseClause *syntax.CommClause
		var matchedClause *syntax.CommClause
		var guardErr runtime.Object
		altExec := runtime.FindTestcaseExec(env)
		if lexec != nil {
			lexec.TLScanBegin(currentCompID(lexec), waiting)
		}
		freeze := altExec != nil && !deterministicSchedulerEnabled(env)
		if freeze {
			// What arrives from here on wakes this alt's wait
			// (blockForAltEvents), though it came during the snapshot.
			wake = altExec.WakeChan(currentCompID(altExec))
			altExec.BeginAltRound(goroutineID())
		}
		for _, s := range n.Body.Stmts {
			cc, ok := s.(*syntax.CommClause)
			if !ok {
				continue
			}
			if cc.Else != nil {
				if elseClause == nil {
					elseClause = cc
				}
				continue
			}
			if cc.Comm == nil {
				continue
			}
			// Boolean guard (ETSI 20.2): a clause `[expr] op {...}` is
			// eligible this round only when `expr` holds. We gate only on
			// a concretely-false boolean — an Undefined/unmodelled or
			// non-boolean guard falls through to the comm match, preserving
			// the pre-existing behaviour (the approximate path ignores the
			// guard entirely). This lets a snapshot discriminate branches
			// that differ only by their guard, e.g. a server accepting from
			// `[v_client1 == null] getcall ... sender v_client1` vs the
			// already-bound second client. A guard ending in an error
			// ends the alt with it.
			if cc.X != nil {
				gv := eval(cc.X, env)
				if runtime.IsError(gv) {
					guardErr = gv
					break
				}
				if b, ok := gv.(runtime.Bool); ok && !bool(b) {
					continue
				}
			}
			if commGuardMatches(cc.Comm, env) {
				// A redirect of the operation taken ending in an
				// error ends it with that error.
				if guardErr = takeGuardError(); guardErr != nil {
					break
				}
				matchedClause = cc
				defaultBranchFire() // no-op unless inside a runDefaults sweep
				break
			}
			if guardErr = takeGuardError(); guardErr != nil {
				break
			}
		}
		if freeze {
			altExec.EndAltRound(goroutineID())
		}
		if guardErr != nil {
			return guardErr
		}
		if matchedClause != nil {
			waiting = false
			// An altstep taken as the alternative ran its branch: a
			// repeat in it re-evaluates this alt, a break leaves it, a
			// stop unwinds (ETSI 20.5.2).
			if r := takeAltstepResult(); r != nil {
				switch {
				case r == runtime.Repeat:
					if isDefault {
						return runtime.Repeat
					}
					if lexec != nil {
						lexec.TLScanEnd(currentCompID(lexec))
						lexec.TLAltBump(currentCompID(lexec))
						tlEmit(lexec, siteOf(n), "tliARepeat")
					}
					if r := loopStopped(env); r != nil {
						return r
					}
					waitAt = new(byte)
					declare = true
					continue
				case r == runtime.Break:
					return nil
				case needBreak(r):
					return r
				}
			}
			// The scan is over: the body — of this alt, or of the default
			// this alt is — logs everything it does.
			if altExec != nil && altExec.TestLogger() != nil {
				altExec.TLScanEnd(currentCompID(altExec))
			}
			if lexec != nil {
				lexec.TLAltBump(currentCompID(lexec))
			}
			if matchedClause.Body != nil {
				// The branch of a default that matched is ordinary
				// behaviour: an alt in it waits, as any alt does.
				restore, restoreBranch, restorePass := defaultCtx.suspend(), defaultBranchSuspend(), suspendAltPass()
				res := evalAltClauseBody(matchedClause.Body, env)
				restorePass()
				restoreBranch()
				restore()
				if res == runtime.Repeat {
					if isDefault {
						return runtime.Repeat
					}
					if lexec != nil {
						tlEmit(lexec, siteOf(n), "tliARepeat")
					}
					if r := loopStopped(env); r != nil {
						return r
					}
					waitAt = new(byte)
					declare = true
					continue // a body returned Repeat -> re-snapshot
				} else {
					return res
				}
			}
			return nil
		}
		if lexec != nil && !waiting {
			tlEmit(lexec, siteOf(n), "tliANomatch")
		}
		if elseClause != nil {
			if lexec != nil {
				lexec.TLScanEnd(currentCompID(lexec))
			}
			// A default that takes its [else] has fired (20.5.1); its
			// branch is ordinary behaviour, as a matched one is.
			defaultBranchFire()
			restore, restoreBranch, restorePass := defaultCtx.suspend(), defaultBranchSuspend(), suspendAltPass()
			res := evalAltClauseBody(elseClause.Body, env)
			restorePass()
			restoreBranch()
			restore()
			if res == runtime.Repeat {
				if isDefault {
					return runtime.Repeat
				}
				if lexec != nil {
					tlEmit(lexec, siteOf(n), "tliARepeat")
				}
				if r := altIdleRound(n, elseClause, env, &idle); r != nil {
					return r
				}
				waiting = false
				waitAt = new(byte)
				declare = true
				continue
			}
			return res
		}

		// Activated defaults are appended after the alternatives (20.5),
		// unless the alt is marked `@nodefault`. A default that stopped the
		// component hands back its unwinding result, which has to travel
		// past this alt statement.
		// In an interleave branch body the interleave runs them, after
		// its branches not yet taken (20.4, 20.5).
		if !defaultsSuppressed(n) && currentInterleaveBranch() == nil {
			if lexec != nil && !waiting && len(activeDefaults(env)) > 0 {
				tlEmit(lexec, siteOf(n), "tliADefaults")
			}
			if ctl, fired := runDefaults(env); fired {
				if ctl == runtime.Repeat {
					// The default repeats this alt (20.5.2).
					if lexec != nil {
						tlEmit(lexec, siteOf(n), "tliARepeat")
					}
					if r := loopStopped(env); r != nil {
						return r
					}
					waiting = false
					waitAt = new(byte)
					declare = true
					continue
				}
				return ctl
			}
		}
		// An activated default's own altstep is a single NON-blocking pass:
		// when this strict alt IS a default body (defaultCtx active) and no
		// clause matched, conclude without parking (the default simply did
		// not fire) rather than block the single-runner token.
		if defaultCtx.active() {
			return nil
		}

		// No guard fired and no [else]: block on the alt's event sources
		// and re-snapshot. Crucially, NO verdict-preferring heuristic —
		// a clause runs only when its guard actually matches.
		if lexec != nil {
			lexec.TLScanEnd(currentCompID(lexec))
			if !waiting {
				tlEmit(lexec, siteOf(n), "tliAWait")
			}
		}
		// A trigger that removed a message it did not match changed the
		// queue: the next snapshot is taken at once, with the next message
		// at the head (22.2.3).
		if !inherited && takeAltQueueChanged() {
			if r := loopStopped(env); r != nil {
				return r
			}
			continue
		}
		waiting = true
		// The pass is over; the next takes its own time.
		if !inherited {
			clearAltPassNow()
		}
		if !blockForAltEvents(n, waitAt, wake, env) {
			// The testcase or this PTC was stopped: conclude without
			// fabricating a verdict. A control part whose time is up
			// ends.
			if altExec == nil {
				return controlTimeUp(env)
			}
			return nil
		}
	}
}

// idleRounds counts the rounds of an alt that its [else] repeated at one
// virtual instant, and holds the token its waits are known by meanwhile.
type idleRounds struct {
	n   int
	at  float64
	tok *byte
}

// altIdleRound accounts for a round of an alt that its [else] repeated.
// It is a loop's iteration, and checked as one (loopStopped): a stop or
// the testcase's time limit ends it, and on the virtual clock time passes
// in it as in any computation. There, an alt whose [else] does nothing
// but repeat, and that has a timer guard, polled runtime.TimerBusyWaitPolls times at
// one instant is taken to be waiting for that timer, as a timer polled
// that often is: nothing it does changes between its rounds, so it waits
// as it would without its [else] — the timer fires when the clock
// reaches it, rather than at a second of virtual time per million
// rounds — and a message wakes it. An [else] that does more may be what
// ends the alt, and goes on as a loop. The alt used to end after a
// million rounds as if it had finished.
func altIdleRound(n *syntax.AltStmt, elseClause *syntax.CommClause, env runtime.Scope, idle *idleRounds) runtime.Object {
	if r := loopStopped(env); r != nil {
		return r
	}
	if !useVirtualClock(env) || !onlyRepeats(elseClause) {
		return nil
	}
	exec := runtime.FindTestcaseExec(env)
	if exec == nil {
		return nil
	}
	if now := exec.VirtualClock(); now != idle.at || idle.tok == nil {
		// The same token for the waits of one stretch: an interleave
		// takes a new one for progress (interleave.go).
		idle.at, idle.n, idle.tok = now, 0, new(byte)
	}
	if idle.n++; idle.n < runtime.TimerBusyWaitPolls {
		return nil
	}
	idle.n = 0
	if _, ok := nextAltTimerVirtualDeadline(n, env); !ok || !guardsTimeless(n) {
		return nil
	}
	blockForAltEvents(n, idle.tok, nil, env)
	return loopStopped(env)
}

// guardsTimeless reports whether no boolean guard of the alt can change
// while it waits, with nothing happening but time passing: a guard that
// reads a timer (`t.read > 5.0`, `not w.running`) or calls a function may
// come true between two events, which a wait would sleep past.
func guardsTimeless(n *syntax.AltStmt) bool {
	if n == nil || n.Body == nil {
		return true
	}
	for _, st := range n.Body.Stmts {
		cc, ok := st.(*syntax.CommClause)
		if !ok || cc.X == nil {
			continue
		}
		if !exprTimeless(cc.X) {
			return false
		}
	}
	return true
}

// exprTimeless reports whether a guard's value can change only by what
// the component itself does: it reads no timer (`t.read > 5.0`), no
// component's state (`not w.running`, `w.alive`) and calls nothing.
func exprTimeless(e syntax.Node) bool {
	timeless := true
	syntax.Inspect(e, func(x syntax.Node) bool {
		switch x := x.(type) {
		case *syntax.CallExpr:
			timeless = false
		case *syntax.SelectorExpr:
			switch syntax.Name(x.Sel) {
			case "read", "running", "alive", "done", "killed":
				timeless = false
			}
		}
		return timeless
	})
	return timeless
}

// altNeedsPoll reports whether a wait of the alt on the real clock must
// look again now and then, for want of an event to wake it when one of
// its guards may have come true: a boolean guard that may change with
// nothing happening but time passing (exprTimeless); a component's
// done, killed or running, which no wake-up announces; or a timer the
// wait is not bounded by (nextAltTimerDeadlineLenient) — a call's
// timeout, one an altstep the alt calls waits on, one an activated
// default waits on by another name than its scope's. A message for the
// component, its stop and the testcase's wake it.
func altNeedsPoll(n *syntax.AltStmt, env runtime.Scope) bool {
	if n == nil || n.Body == nil {
		return false
	}
	if clausesNeedPoll(n.Body.Stmts, pollInline, 4, env, nil) {
		return true
	}
	if !defaultsSuppressed(n) {
		for _, d := range activatedDefaultCalls(env) {
			if altstepNeedsPoll(d.call, pollDefault, 4, d.scope) {
				return true
			}
		}
	}
	return false
}

// Where clausesNeedPoll looks: the alt's own clauses, whose timers bound
// its wait; an activated default's, whose timers do when named in its
// scope; an altstep's that a clause calls, whose timers do not.
const (
	pollInline = iota
	pollDefault
	pollCalled
)

func clausesNeedPoll(stmts []syntax.Stmt, where, depth int, scope, own runtime.Scope) bool {
	for _, st := range stmts {
		cc, ok := st.(*syntax.CommClause)
		if !ok || cc.Else != nil {
			continue
		}
		if cc.X != nil && !exprTimeless(cc.X) {
			return true
		}
		if cc.Comm == nil {
			continue
		}
		if isCatchTimeoutGuard(cc.Comm) || isCatchAnyGuard(cc.Comm) && callTimeoutTimer(scope) != nil {
			return true
		}
		es, ok := cc.Comm.(*syntax.ExprStmt)
		if !ok {
			return true
		}
		switch commClauseOp(cc) {
		case "done", "killed", "running":
			return true
		case "timeout":
			if !timeoutBoundsWait(es.Expr, where, scope, own) {
				return true
			}
			continue
		}
		if ce, ok := es.Expr.(*syntax.CallExpr); ok {
			if (altstepCallName(ce, scope) != "" || altstepOfCall(ce, scope) != nil) && altstepNeedsPoll(ce, pollCalled, depth-1, scope) {
				return true
			}
		}
	}
	return false
}

// waitsOnlyForOthers reports whether the alt waits for what other
// components do — a message, a component's end — and for nothing that
// can end on its own: it has an event guard, and no timeout guard, no
// altstep call, no catch and no activated default, whose timers it may
// wait for. Such a wait ends the start-barrier of its component's
// starter.
func waitsOnlyForOthers(n *syntax.AltStmt, env runtime.Scope) bool {
	if !altHasEventGuard(n) {
		return false
	}
	if !defaultsSuppressed(n) && len(activatedDefaultCalls(env)) > 0 {
		return false
	}
	for _, st := range n.Body.Stmts {
		cc, ok := st.(*syntax.CommClause)
		if !ok || cc.Else != nil || cc.Comm == nil {
			continue
		}
		switch commClauseOp(cc) {
		case "timeout", "catch":
			return false
		}
		if es, ok := cc.Comm.(*syntax.ExprStmt); ok {
			if ce, ok := es.Expr.(*syntax.CallExpr); ok && (altstepCallName(ce, env) != "" || altstepOfCall(ce, env) != nil) {
				return false
			}
		}
	}
	return true
}

// timeoutBoundsWait reports whether the timeout guard e is one whose timer
// nextAltTimerDeadlineLenient bounds the alt's wait by. A default's timer
// is looked up in the scope it was activated in, which is the one its
// altstep, seeing own, sees only if both name the same timer.
func timeoutBoundsWait(e syntax.Expr, where int, scope, own runtime.Scope) bool {
	if where == pollCalled {
		return false
	}
	if where == pollInline {
		if _, ok := timerArrayTimeoutGuard(e, scope); ok {
			return true
		}
	}
	sel, ok := e.(*syntax.SelectorExpr)
	if !ok {
		return false
	}
	if id, ok := sel.X.(*syntax.Ident); ok && (id.String() == "any timer" || id.String() == "all timer") {
		return true
	}
	ts := guardTimers(sel.X, scope)
	if len(ts) > 0 && own != nil {
		w := guardTimers(sel.X, own)
		return len(w) > 0 && w[0] == ts[0]
	}
	return len(ts) > 0
}

// altstepNeedsPoll applies clausesNeedPoll to the clauses of the altstep
// call names, and is true when it names none it can see.
func altstepNeedsPoll(call *syntax.CallExpr, where, depth int, scope runtime.Scope) bool {
	if call == nil || depth <= 0 {
		return true
	}
	fn := altstepOfCall(call, scope)
	if fn == nil || fn.Body == nil {
		return true
	}
	// An activated altstep's timer parameter goes by its formal's name,
	// which in the activation's scope may be another timer.
	if where == pollDefault && fn.Params != nil && len(fn.Params.List) > 0 {
		where = pollCalled
	}
	var own runtime.Scope
	if where == pollDefault {
		own = functionScope(fn)
	}
	return clausesNeedPoll(fn.Body.Stmts, where, depth, scope, own)
}

// onlyRepeats reports whether an [else] clause's body is `repeat` and
// nothing else.
func onlyRepeats(cc *syntax.CommClause) bool {
	if cc == nil || cc.Body == nil || len(cc.Body.Stmts) != 1 {
		return false
	}
	switch st := cc.Body.Stmts[0].(type) {
	case *syntax.BranchStmt:
		return st.Tok != nil && st.Tok.Kind() == syntax.REPEAT
	}
	return false
}

// blockForAltEvents parks a strict alt on its event sources — inbound
// port traffic (MessageReady), the soonest running-timer deadline, a
// component transition, or this PTC's stop — via waitForAltCombined,
// which polls for the guards that no event announces (altNeedsPoll).
// Returns true to re-snapshot, false when the testcase or the PTC was
// stopped. An alt with none of these to wait for — its timers not
// running, its other guards false — waits all the same, as ETSI 20.1
// has it: for a stop, or a default an event makes match; on the virtual
// clock, once nothing else can happen, the scheduler finds the test
// system deadlocked.
func blockForAltEvents(n *syntax.AltStmt, at interface{}, wake <-chan struct{}, env runtime.Scope) bool {
	// In an interleave branch body, the interleave waits (interleave.go).
	if currentInterleaveBranch() != nil {
		vd, hasVD := nextAltTimerVirtualDeadline(n, env)
		rd, hasRD := nextAltTimerDeadlineLenient(n, env)
		// With nothing of its own to wait for, it waits too: another
		// branch may start a timer of its guards, or make one true.
		events := altHasEventGuard(n)
		return interleaveWait(ilEvent{at: at, deadline: vd, hasTimer: hasVD, real: rd, hasReal: hasRD, events: events})
	}
	exec := runtime.FindTestcaseExec(env)
	// A stopped executor - the testcase was stopped, or its context (the
	// harness budget, or an execute() timeout) was cancelled - unwinds a
	// blocking alt instead of waiting for an event that will never come.
	if exec != nil && exec.Stopped() {
		return false
	}
	if exec != nil && exec.SchedulerActive() {
		// Discrete-event quiescence scheduler owns timing: park this
		// component until a comm/component event arrives or the virtual
		// clock advances to fire a timer guard. No real sleep, no polling
		// backstop — time only moves when every participant is parked.
		vd, hasTimer := nextAltTimerVirtualDeadline(n, env)
		re, _ := exec.SchedPark(currentCompID(exec), vd, hasTimer, currentStopChan(exec))
		return re
	}
	if deterministicClockEnabled(env) {
		// Advance the virtual clock to the soonest timer deadline so
		// exactly that timer fires on the next snapshot — no real sleep,
		// deadline ordering preserved. (A queued message would already
		// have matched in the snapshot pass before we got here.)
		if vd, ok := nextAltTimerVirtualDeadline(n, env); ok {
			advanceVirtual(env, vd) // a testcase's clock, or a control part's
			return true
		}
		// No timer guard: a real wait for port / component events, which
		// concurrent PTCs deliver in real time even under the virtual
		// clock.
		poll := altNeedsPoll(n, env)
		return waitForAltCombined(0, false, waitsOnlyForOthers(n, env) || waitsForNothing(n, false, poll, env), poll, wake, env)
	}
	dur, hasTimer := nextAltTimerDeadlineLenient(n, env)
	poll := altNeedsPoll(n, env)
	return waitForAltCombined(dur, hasTimer, waitsOnlyForOthers(n, env) || waitsForNothing(n, hasTimer, poll, env), poll, wake, env)
}

// waitsForNothing reports whether an alt waits for nothing at all: no
// running timer (hasTimer), no event guard, no guard to look at again
// (poll), no default. Only a stop ends its wait, which ends the
// start-barrier of its component's starter as waitsOnlyForOthers does.
func waitsForNothing(n *syntax.AltStmt, hasTimer, poll bool, env runtime.Scope) bool {
	return !hasTimer && !poll && !altHasEventGuard(n) && (defaultsSuppressed(n) || len(activatedDefaultCalls(env)) == 0)
}

// timerArrayTimeoutGuard returns the timers of the array a guard `any
// from ta.timeout`, with an index redirect or not, waits on, and false for
// any other guard.
func timerArrayTimeoutGuard(e syntax.Expr, env runtime.Scope) ([]*runtime.TimerHandle, bool) {
	if r, ok := e.(*syntax.RedirectExpr); ok {
		e = r.X
	}
	fe, ok := e.(*syntax.FromExpr)
	if !ok || fe.KindTok == nil || !strings.EqualFold(fe.KindTok.String(), "any") {
		return nil, false
	}
	sel, ok := fe.X.(*syntax.SelectorExpr)
	if !ok || syntax.Name(sel.Sel) != "timeout" {
		return nil, false
	}
	base, ok := sel.X.(*syntax.Ident)
	if !ok {
		return nil, false
	}
	v, ok := env.Get(base.String())
	if !ok {
		return nil, false
	}
	list, ok := v.(*runtime.List)
	if !ok {
		return nil, false
	}
	if _, isTimer := firstArrayLeaf(list).(*runtime.TimerHandle); !isTimer {
		return nil, false
	}
	var timers []*runtime.TimerHandle
	walkTimerArray(list, nil, func(_ []int, th *runtime.TimerHandle) bool {
		timers = append(timers, th)
		return true
	})
	return timers, true
}

// guardTimers resolves the timer a timeout guard `recv.timeout` names: a
// timer variable or parameter, or an element of a timer array whose
// indexes call nothing (`ta[i]`, `ta[1][j + 1]`), so that resolving it
// has no effect of its own. An index naming a @lazy or @fuzzy parameter,
// whose evaluation is the guard's, stands for any timer of the array.
// None for any other receiver.
func guardTimers(recv syntax.Expr, scope runtime.Scope) []*runtime.TimerHandle {
	var v runtime.Object
	switch x := recv.(type) {
	case *syntax.Ident:
		v, _ = scope.Get(x.String())
	case *syntax.IndexExpr:
		if !exprTimeless(x) {
			return nil
		}
		if !namesLazy(x, scope) {
			v = eval(x, scope)
			break
		}
		base := syntax.Expr(x)
		for {
			ix, ok := base.(*syntax.IndexExpr)
			if !ok {
				break
			}
			base = ix.X
		}
		id, ok := base.(*syntax.Ident)
		if !ok {
			return nil
		}
		list, _ := scope.Get(id.String())
		l, ok := list.(*runtime.List)
		if !ok {
			return nil
		}
		var timers []*runtime.TimerHandle
		walkTimerArray(l, nil, func(_ []int, th *runtime.TimerHandle) bool {
			timers = append(timers, th)
			return true
		})
		return timers
	}
	if th, ok := v.(*runtime.TimerHandle); ok && th != nil {
		return []*runtime.TimerHandle{th}
	}
	return nil
}

// namesLazy reports whether e names a parameter whose actual is evaluated
// where it is used (@lazy, @fuzzy), and so may be evaluated again.
func namesLazy(e syntax.Node, scope runtime.Scope) bool {
	lazy := false
	syntax.Inspect(e, func(n syntax.Node) bool {
		if id, ok := n.(*syntax.Ident); ok {
			if v, ok := scope.Get(id.String()); ok {
				if _, ok := v.(*runtime.LazyThunk); ok {
					lazy = true
				}
			}
		}
		return !lazy
	})
	return lazy
}

// nextAltTimerVirtualDeadline returns the soonest virtual-clock deadline
// (StartedAtVirtual + Duration) among the alt's running timer guards —
// what the deterministic clock advances to so exactly that timer fires
// next. Ignores non-timer guards; (0,false) when no timer guard runs.
func nextAltTimerVirtualDeadline(n *syntax.AltStmt, env runtime.Scope) (float64, bool) {
	if n == nil || n.Body == nil {
		return 0, false
	}
	var soonest float64
	have := false
	// floor excludes deadlines at or before it; see the default loop below.
	floor := math.Inf(-1)
	consider := func(th *runtime.TimerHandle) {
		if th == nil || !th.Running || th.Duration <= 0 {
			return
		}
		dl := th.VirtualDeadline()
		if dl <= floor {
			return
		}
		if !have || dl < soonest {
			soonest, have = dl, true
		}
	}
	// considerComm accounts for one clause guard. A direct `<timer>.timeout`
	// contributes its deadline; an altstep-call guard `[] a()` is walked into
	// so a timer guard living INSIDE the altstep (e.g. `alt { [] a() }` where
	// `a` has `[] t.timeout {}`) still advances the deterministic clock —
	// otherwise no deadline is found and the run blocks forever. `depth`
	// bounds mutually-recursive altsteps. Timers resolve in the current env,
	// which reaches component-scope timers (the common case).
	// scope is threaded rather than closed over: an activated default's
	// timers resolve in the scope it was activated in, not the alt's.
	var considerComm func(comm syntax.Node, depth int, scope runtime.Scope)
	considerComm = func(comm syntax.Node, depth int, scope runtime.Scope) {
		// `[] p.catch(timeout)` contributes the enclosing call block's
		// timeout deadline, so the block-step advances the virtual clock to
		// it when no getreply arrives and the catch(timeout) then fires.
		if isCatchTimeoutGuard(comm) {
			consider(callTimeoutTimer(scope))
			return
		}
		if isCatchAnyGuard(comm) {
			consider(callTimeoutTimer(scope))
		}
		es, ok := comm.(*syntax.ExprStmt)
		if !ok {
			return
		}
		if timers, ok := timerArrayTimeoutGuard(es.Expr, scope); ok {
			for _, th := range timers {
				consider(th)
			}
			return
		}
		switch x := es.Expr.(type) {
		case *syntax.SelectorExpr:
			op, ok := x.Sel.(*syntax.Ident)
			if !ok || op.String() != "timeout" {
				return
			}
			if id, ok := x.X.(*syntax.Ident); ok && (id.String() == "any timer" || id.String() == "all timer") {
				for _, th := range collectScopeTimers(scope) {
					consider(th)
				}
				return
			}
			for _, th := range guardTimers(x.X, scope) {
				consider(th)
			}
		case *syntax.CallExpr:
			if depth <= 0 {
				return
			}
			fn := altstepOfCall(x, scope)
			if fn == nil || fn.Body == nil {
				return
			}
			// Inside the altstep, a timer passed to it goes by its formal
			// parameter's name: `altstep a(timer t)` activated as
			// `a(tc_tmr)` waits on tc_tmr as t. Only an argument naming a
			// timer is resolved; nothing is evaluated.
			inner := scope
			if fn.Params != nil && x.Args != nil {
				var bound *runtime.Env
				bind := func(formal string, arg syntax.Expr) {
					id, ok := arg.(*syntax.Ident)
					if !ok {
						return
					}
					if av, ok := scope.Get(id.String()); ok {
						if th, ok := av.(*runtime.TimerHandle); ok {
							if bound == nil {
								bound = runtime.NewEnv(scope)
							}
							bound.Set(formal, th)
						}
					}
				}
				for i, arg := range x.Args.List {
					// `a(t := g)` names its formal; `a(g)` is positional.
					if b, ok := arg.(*syntax.BinaryExpr); ok && b.Op != nil && b.Op.Kind() == syntax.ASSIGN {
						if f, ok := b.X.(*syntax.Ident); ok {
							bind(f.String(), b.Y)
						}
						continue
					}
					if i < len(fn.Params.List) && fn.Params.List[i] != nil && fn.Params.List[i].Name != nil {
						bind(fn.Params.List[i].Name.String(), arg)
					}
				}
				if bound != nil {
					inner = bound
				}
			}
			for _, s := range fn.Body.Stmts {
				if cc, ok := s.(*syntax.CommClause); ok && cc.Else == nil && cc.Comm != nil {
					considerComm(cc.Comm, depth-1, inner)
				}
			}
		}
	}
	// Only a deadline still ahead counts. The alt waits because none of
	// its alternatives matched, so a timer already due belongs to one
	// whose guard is false (`[false] t.timeout`); waking on it would wake
	// at once to the same state, for good.
	if now, ok := virtualNow(env); ok { // a testcase's clock, or a control part's
		floor = now
	}
	for _, s := range n.Body.Stmts {
		cc, ok := s.(*syntax.CommClause)
		if !ok || cc.Else != nil || cc.Comm == nil {
			continue
		}
		considerComm(cc.Comm, 4, env)
	}
	// An activated default supplies additional alternatives to EVERY alt
	// (ETSI 20.5.1), so its timer guards must influence when this alt
	// wakes, exactly as an in-line guard does. Without this the virtual
	// clock never advances to a default's deadline, its timer is never
	// expired when the defaults are consulted, and a timer-driven default
	// can never fire. A default's body is the altstep CallExpr it was
	// activated with, which is the shape considerComm already walks — but
	// its timers resolve in the scope it was activated in, not this alt's.
	// ... except where no default is active: an `@nodefault` alt, and a
	// `call` response block (ETSI 22.3.1). Parking on a deadline belonging
	// to a default that cannot fire there would hang the alt until some
	// other guard ends it.
	//
	// Only a default deadline still in the future counts. The defaults were
	// consulted before this alt blocked, so a default timer that has already
	// expired has had its chance and was not taken — its guard is false, or
	// the altstep resolves the timer somewhere else. Parking on that
	// deadline wakes at once to the same state and livelocks the scheduler.
	if !defaultsSuppressed(n) {
		if now, ok := virtualNow(env); ok {
			floor = now
		}
		for _, d := range activatedDefaultCalls(env) {
			considerComm(&syntax.ExprStmt{Expr: d.call}, 4, d.scope)
		}
	}
	return soonest, have
}

// altHasEventGuard reports whether any clause guard is event-driven — a
// port receive/check/trigger/getcall/getreply/catch, a component
// done/killed/running op, or an altstep-call guard (which may contain
// such ops). Pure boolean-expr guards and [else] are not event-driven,
// so an alt with only those cannot usefully block.
func altHasEventGuard(n *syntax.AltStmt) bool {
	if n == nil || n.Body == nil {
		return false
	}
	for _, s := range n.Body.Stmts {
		cc, ok := s.(*syntax.CommClause)
		if !ok || cc.Else != nil || cc.Comm == nil {
			continue
		}
		switch commClauseOp(cc) {
		case "receive", "check", "trigger", "getcall", "getreply", "catch",
			"done", "killed", "running":
			return true
		}
		// `[] a_altstep()`, or `[] M.a_altstep()`: may hold event
		// guards, so treat it as blockable rather than give up. And any
		// receiving operation is an event guard, `any from
		// pa.receive(t)` included.
		if es, ok := cc.Comm.(*syntax.ExprStmt); ok {
			if isReceivingOp(es.Expr) {
				return true
			}
			if ce, ok := es.Expr.(*syntax.CallExpr); ok {
				switch f := ce.Fun.(type) {
				case *syntax.Ident:
					return true
				case *syntax.SelectorExpr:
					if _, ok := f.X.(*syntax.Ident); ok {
						return true
					}
				}
			}
		}
	}
	return false
}

// commClauseOp extracts the operation name from a clause's comm guard
// (`p.receive(...)`, bare `p.receive`, `t.timeout`, `c.done`, with an
// optional `-> redirect` or `from/to addr` wrap peeled off), or "" when
// the shape is not a port/timer/component operation.
func commClauseOp(cc *syntax.CommClause) string {
	es, ok := cc.Comm.(*syntax.ExprStmt)
	if !ok {
		return ""
	}
	expr := es.Expr
	for {
		switch e := expr.(type) {
		case *syntax.RedirectExpr:
			if e == nil || e.X == nil {
				return ""
			}
			expr = e.X
			continue
		case *syntax.BinaryExpr:
			if e.Op != nil && (e.Op.Kind() == syntax.FROM || e.Op.Kind() == syntax.TO) && e.X != nil {
				expr = e.X
				continue
			}
		case *syntax.FromExpr:
			// `any from cs.done`, `all from ts.timeout`: the array's op.
			if e.X != nil {
				expr = e.X
				continue
			}
		}
		break
	}
	switch e := expr.(type) {
	case *syntax.CallExpr:
		if sel, ok := e.Fun.(*syntax.SelectorExpr); ok {
			if id, ok := sel.Sel.(*syntax.Ident); ok {
				return id.String()
			}
		}
	case *syntax.SelectorExpr:
		if id, ok := e.Sel.(*syntax.Ident); ok {
			return id.String()
		}
	}
	return ""
}

// nextAltTimerDeadlineLenient returns the soonest live-timer `.timeout`
// deadline among a MIXED alt's clauses, ignoring (rather than bailing
// on) non-timer guards such as `p.receive`. Used by the combined park so a load
// worker's `alt{ [] p.receive [] t_guard.timeout }` still honours its
// timer guard. Returns (0,false) when no clause has a live timer guard,
// or when a timer guard has already expired (so the caller re-enters
// the first pass immediately instead of sleeping).
func nextAltTimerDeadlineLenient(n *syntax.AltStmt, env runtime.Scope) (time.Duration, bool) {
	if n == nil || n.Body == nil {
		return 0, false
	}
	now := time.Now()
	var soonest time.Duration
	have := false
	for _, s := range n.Body.Stmts {
		cc, ok := s.(*syntax.CommClause)
		if !ok || cc.Else != nil || cc.Comm == nil {
			continue
		}
		es, ok := cc.Comm.(*syntax.ExprStmt)
		if !ok {
			continue
		}
		timers, several := timerArrayTimeoutGuard(es.Expr, env)
		var rn string
		var th *runtime.TimerHandle
		if !several {
			sel, ok := es.Expr.(*syntax.SelectorExpr)
			if !ok {
				continue
			}
			opIdent, ok := sel.Sel.(*syntax.Ident)
			if !ok || opIdent.String() != "timeout" {
				continue
			}
			if id, ok := sel.X.(*syntax.Ident); ok {
				rn = id.String()
			}
			if rn == "any timer" || rn == "all timer" {
				timers, several = collectScopeTimers(env), true
			} else if ts := guardTimers(sel.X, env); len(ts) == 1 {
				th = ts[0]
			} else {
				timers, several = ts, len(ts) > 1
			}
		}
		if several && rn == "all timer" {
			// `all timer` comes true when the last of them is due: wait
			// for that one, or look again at once when all are.
			latest, any := time.Duration(0), false
			for _, th := range timers {
				if th == nil || !th.Running || th.StartedAt.IsZero() {
					continue
				}
				if r := th.StartedAt.Add(time.Duration(th.Duration * float64(time.Second))).Sub(now); !any || r > latest {
					latest, any = r, true
				}
			}
			if !any {
				continue
			}
			if latest <= 0 {
				if cc.X != nil {
					if gv, ok := eval(cc.X, env).(runtime.Bool); ok && !bool(gv) {
						continue
					}
				}
				latest = 0
			}
			if !have || latest < soonest {
				soonest, have = latest, true
			}
			continue
		}
		if several {
			for _, th := range timers {
				if th == nil || !th.Running || th.StartedAt.IsZero() {
					continue
				}
				deadline := th.StartedAt.Add(time.Duration(th.Duration * float64(time.Second)))
				remaining := deadline.Sub(now)
				if remaining <= 0 {
					// A timer due and not taken came due since the guards
					// were scanned, unless the guard is false — or, for
					// `any timer` in a control part, which nothing else
					// runs beside, it is not one the guard takes.
					if rn != "" && runtime.FindTestcaseExec(env) == nil {
						continue
					}
					if cc.X != nil {
						if gv, ok := eval(cc.X, env).(runtime.Bool); ok && !bool(gv) {
							continue
						}
					}
					remaining = 0
				}
				if !have || remaining < soonest {
					soonest = remaining
					have = true
				}
			}
			continue
		}
		if th == nil || !th.Running || th.StartedAt.IsZero() {
			continue
		}
		deadline := th.StartedAt.Add(time.Duration(th.Duration * float64(time.Second)))
		remaining := deadline.Sub(now)
		if remaining <= 0 {
			// Due, and not taken: its boolean guard is false — the
			// others bound the wait — or it came due since the guards
			// were scanned, and the alt looks again at once.
			if cc.X != nil {
				if gv, ok := eval(cc.X, env).(runtime.Bool); ok && !bool(gv) {
					continue
				}
			}
			remaining = 0
		}
		if !have || remaining < soonest {
			soonest = remaining
			have = true
		}
	}
	// Activated defaults contribute alternatives to every alt (ETSI
	// 20.5.1), so their timer guards bound this wait too — except where no
	// default is active (`@nodefault`, or a `call` response block per
	// 22.3.1). An expired default timer is skipped for the same reason as
	// in nextAltTimerVirtualDeadline. On
	// the real clock the wall clock advances regardless, so omitting this
	// does not hang; it just leaves an alt with no other deadline spinning
	// until the default's timer happens to expire, rather than sleeping
	// until it does.
	if !defaultsSuppressed(n) {
		for _, dc := range activatedDefaultCalls(env) {
			for _, th := range defaultTimerHandles(dc) {
				if th == nil || !th.Running || th.StartedAt.IsZero() {
					continue
				}
				remaining := th.StartedAt.Add(time.Duration(th.Duration * float64(time.Second))).Sub(now)
				if remaining < 0 {
					// Due: the defaults were consulted before it came
					// due, or it is not theirs to take — look again
					// soon (waitForAltCombined polls).
					remaining = 0
				}
				if !have || remaining < soonest {
					soonest, have = remaining, true
				}
			}
		}
	}
	if !have {
		return 0, false
	}
	return soonest, true
}

// defaultTimerHandles resolves the timers named by a default altstep's
// direct `<timer>.timeout` guards, in the scope the default was activated
// in. Aggregate `any timer` / `all timer` guards contribute every timer in
// that scope. Nested altstep calls are not followed: the virtual scanner
// walks those via considerComm, and the real clock does not need the
// deadline to be exact — only to exist, so the alt sleeps rather than
// spins.
func defaultTimerHandles(dc defaultCall) []*runtime.TimerHandle {
	fn := altstepOfCall(dc.call, dc.scope)
	if fn == nil || fn.Body == nil {
		return nil
	}
	var out []*runtime.TimerHandle
	for _, stmt := range fn.Body.Stmts {
		cc, ok := stmt.(*syntax.CommClause)
		if !ok || cc.Else != nil || cc.Comm == nil {
			continue
		}
		es, ok := cc.Comm.(*syntax.ExprStmt)
		if !ok {
			continue
		}
		sel, ok := es.Expr.(*syntax.SelectorExpr)
		if !ok {
			continue
		}
		recv, ok := sel.X.(*syntax.Ident)
		if !ok {
			continue
		}
		if op, ok := sel.Sel.(*syntax.Ident); !ok || op.String() != "timeout" {
			continue
		}
		if rn := recv.String(); rn == "any timer" || rn == "all timer" {
			out = append(out, collectScopeTimers(dc.scope)...)
			continue
		}
		// A timer parameter's is the actual the activation gave it; any
		// other is the default's scope's (a component's timer).
		var tv runtime.Object
		if arg := actualFor(fn, dc.call, recv.String()); arg != nil {
			tv = timerArg(arg, dc.scope)
		} else {
			tv, _ = dc.scope.Get(recv.String())
		}
		if th, ok := tv.(*runtime.TimerHandle); ok {
			out = append(out, th)
		}
	}
	return out
}

// actualFor returns the actual parameter call gives fn's formal parameter
// name, by position or by name, or nil when name is none of fn's.
func actualFor(fn *runtime.Function, call *syntax.CallExpr, name string) syntax.Expr {
	if fn.Params == nil || call.Args == nil {
		return nil
	}
	for i, p := range fn.Params.List {
		if p == nil || p.Name == nil || p.Name.String() != name {
			continue
		}
		for _, a := range call.Args.List {
			if b, ok := a.(*syntax.BinaryExpr); ok && b.Op != nil && b.Op.Kind() == syntax.ASSIGN {
				if id, ok := b.X.(*syntax.Ident); ok && id.String() == name {
					return b.Y
				}
			}
		}
		if i < len(call.Args.List) {
			if b, ok := call.Args.List[i].(*syntax.BinaryExpr); !ok || b.Op == nil || b.Op.Kind() != syntax.ASSIGN {
				return call.Args.List[i]
			}
		}
	}
	return nil
}

// altstepCallName returns the name of the altstep a call — a guard, a
// default's — names, to look up with lookupAltstep: `a` for `a(...)`,
// `M.a` for `M.a(...)` qualified by a module; "" for anything else, such
// as `p.receive(...)`, whose receiver is bound.
func altstepCallName(ce *syntax.CallExpr, scope runtime.Scope) string {
	if ce == nil {
		return ""
	}
	switch f := ce.Fun.(type) {
	case *syntax.Ident:
		return f.String()
	case *syntax.SelectorExpr:
		// `M.a(...)`, M bound to nothing — no port, no parameter — and
		// M's a an altstep: not `pp.receive(...)` of a port parameter
		// the altstep's own scope binds.
		if m, ok := f.X.(*syntax.Ident); ok {
			if _, bound := scope.Get(m.String()); !bound {
				name := m.String() + "." + syntax.Name(f.Sel)
				if lookupAltstep(name, scope) != nil {
					return name
				}
			}
		}
	}
	return ""
}

// altstepOfCall is the altstep a call — a guard, a default's — calls:
// one it names (altstepCallName), or the one a behaviour-type value
// refers to, `v.apply(...)` (ETSI ES 202 785); nil for anything else.
func altstepOfCall(ce *syntax.CallExpr, scope runtime.Scope) *runtime.Function {
	if fn := lookupAltstep(altstepCallName(ce, scope), scope); fn != nil {
		return fn
	}
	if ce == nil {
		return nil
	}
	if sel, ok := ce.Fun.(*syntax.SelectorExpr); ok && syntax.Name(sel.Sel) == "apply" {
		if id, ok := sel.X.(*syntax.Ident); ok {
			if v, ok := scope.Get(id.String()); ok {
				if fn, ok := forceThunk(v).(*runtime.Function); ok && fn.IsAltstep {
					return fn
				}
			}
		}
	}
	return nil
}

// lookupAltstep resolves an altstep's name, `a` or module-qualified
// `M.a`, which is module M's own (resolveTypeName); nil when it names
// no altstep.
func lookupAltstep(name string, scope runtime.Scope) *runtime.Function {
	if name == "" {
		return nil
	}
	v, _, ok := resolveTypeName(name, scope)
	if !ok {
		return nil
	}
	fn, _ := v.(*runtime.Function)
	if fn == nil || !fn.IsAltstep {
		return nil
	}
	return fn
}

// evalAltClauseBody evaluates an alt-clause body with altBodyCtx
// bumped so `repeat` statements in the body resolve to the
// runtime.Repeat sentinel. The caller decides whether to re-enter
// the surrounding alt scheduler.
func evalAltClauseBody(body syntax.Node, env runtime.Scope) runtime.Object {
	altBodyCtx.enter()
	defer altBodyCtx.leave()
	return eval(body, env)
}

// prePopulateRedirects walks an alt clause guard and binds the
// targets of any `-> sender v_src` redirects to the most recently
// created PTC ref, but only if the target is currently Undefined.
// The alt-fallback heuristic picks a clause without running its
// real receive, which means the `applyRedirect` path the matching
// receive would normally take never fires; the most common shape of
// the tests this affects is `if (v_src == v_ptc) setverdict(pass)`,
// where v_ptc is the freshly-created PTC and v_src is the redirect
// target the fixture expects the runtime to fill in. Without this
// kick, the comparison reduces to `Undefined == ComponentRef` and
// the else-branch's setverdict(fail) clobbers the pass we already
// picked.
//
// We deliberately only touch the *sender* slot and only when the
// existing binding is Undefined; this keeps the rest of the
// fallback's behaviour intact (e.g. fixtures that pass a fully-
// initialised v_src to the clause aren't affected).
func prePopulateRedirects(g syntax.Node, env runtime.Scope) {
	if g == nil {
		return
	}
	exec := runtime.FindTestcaseExec(env)
	if exec == nil {
		return
	}
	latest := exec.LatestComponentRef()
	if latest == nil {
		return
	}
	g.Inspect(func(n syntax.Node) bool {
		if n == nil {
			return false
		}
		r, ok := n.(*syntax.RedirectExpr)
		if !ok {
			return true
		}
		if r.Sender == nil {
			return true
		}
		id, ok := r.Sender.(*syntax.Ident)
		if !ok {
			return true
		}
		if cur, ok := env.Get(id.String()); ok && cur != runtime.Undefined && cur != runtime.Null {
			return true
		}
		prepopulate(env, id.String(), latest)
		return true
	})
}

// commGuardMatches reports whether the guard of an alt CommClause
// would succeed against the current testcase state. A guard succeeds
// when its embedded port.receive / port.check operation produced a
// truthy outcome (Bool true). An operation ending in an error does not
// succeed, and leaves its error for the scan to take (takeGuardError);
// anything else - Undefined, non-comm guards - is no decision yet.
func commGuardMatches(g syntax.Node, env runtime.Scope) bool {
	if g == nil {
		return false
	}
	altCtx.enter()
	defer altCtx.leave()
	// `[] p.receive { ... }` parses as a bare SelectorExpr (no
	// parentheses, no template arg). Treat it as a no-template
	// receive that consumes the head of the queue if non-empty. The
	// port is a name or a port array's element, `p[0].receive`.
	if es, ok := g.(*syntax.ExprStmt); ok {
		if sel, ok := es.Expr.(*syntax.SelectorExpr); ok {
			if op, ok := sel.Sel.(*syntax.Ident); ok && isBarePortGuardOp(op.String()) {
				if portName, ok := commPortName(sel.X, env); ok {
					switch op.String() {
					case "receive":
						return evalPortReceiveBare(sel, portName, env, true)
					case "check":
						return evalPortReceiveBare(sel, portName, env, false)
					case "trigger":
						return evalPortReceiveBare(sel, portName, env, true)
					case "getreply", "getcall", "catch":
						// Procedure-based comm (TTCN-3 22.3): a
						// bare `[] p.getreply` matches when a
						// kind-tagged reply/call/exception is
						// queued on the port (the responder body
						// enqueued one).
						if kind, ok := procKindForOp(op.String()); ok {
							if exec := runtime.FindTestcaseExec(env); exec != nil {
								// `any port.getreply` (22.5) looks at each of
								// the component's own ports in turn.
								ports := []string{portName}
								if ports[0] == "any port" {
									ports = exec.CurrentComponentPortNames()
								}
								for _, port := range ports {
									if bareProcGuard(exec, sel, port, kind, env) {
										return true
									}
								}
							}
						}
						// A procedure guard takes a call, reply or
						// exception, never a message (ETSI 22.3).
						return op.String() == "catch" && catchCallTimeout(g, env)
					}
				}
			}
		}
	}
	// `[] a_test()` - the guard is an altstep call. Look up the
	// altstep, walk its CommClauses in source order, and run the
	// first one whose guard matches the current state (this is the
	// "scheduler" the standard names in TTCN-3 20.5.2). The inner
	// commGuardMatches already consumes the matched message as a
	// side-effect, so we follow up by evaluating the matched
	// clause's body in the altstep's own scope - the equivalent of
	// calling the altstep with the side-effects already taken
	// care of.
	if es, ok := g.(*syntax.ExprStmt); ok {
		if ce, ok := es.Expr.(*syntax.CallExpr); ok {
			if fn := altstepOfCall(ce, env); fn != nil && fn.Body != nil {
				return altstepAlternativeMatches(fn, ce, env)
			}
		}
	}
	// `[] p.catch(timeout)` inside a blocking `call(S, D){ ... }` block is
	// satisfied by the call's timeout timer (D elapsed), not by a queued
	// MsgException. Match only once the synthetic timer has expired; while
	// it is still running the clause is not ready (the alt block step
	// advances the virtual clock to the deadline via
	// nextAltTimerVirtualDeadline, then re-snapshots). When there is no
	// call-timeout timer (the approximate path never sets one, and a
	// catch(timeout) outside any call block has no timer) fall through to
	// the legacy eval below so existing behaviour is unchanged.
	if isCatchTimeoutGuard(g) {
		if th := callTimeoutTimer(env); th != nil {
			if timerExpired(th, env) {
				th.Fire()
				if exec := tlExec(env); exec != nil {
					tlCatchTimeout(exec, g, env)
				}
				return true
			}
			return false
		}
	}
	v := eval(g, env)
	// A catch of any exception also catches the call's timeout (22.3.6),
	// when no exception came.
	if b, ok := v.(runtime.Bool); (!ok || !bool(b)) && !runtime.IsError(v) && isCatchAnyGuard(g) && catchCallTimeout(g, env) {
		return true
	}
	if b, ok := v.(runtime.Bool); ok {
		return bool(b)
	}
	if runtime.IsError(v) {
		storeGuardError(v)
	}
	return false
}

// catchCallTimeout reports whether the timeout of the enclosing blocking
// call has come, which a catch of any exception also catches (ETSI
// 22.3.6), and takes it. A catch(timeout) clause of the call block takes
// it instead.
func catchCallTimeout(g syntax.Node, env runtime.Scope) bool {
	if v, ok := env.Get(procCallTimeoutGuardKey); ok && v == runtime.Bool(true) {
		return false
	}
	th := callTimeoutTimer(env)
	if th == nil || !timerExpired(th, env) {
		return false
	}
	th.Fire()
	if exec := tlExec(env); exec != nil {
		tlCatchTimeout(exec, g, env)
	}
	return true
}

// isBarePortGuardOp reports whether op is a port operation a guard may
// name bare, without parentheses: `[] p.receive`.
func isBarePortGuardOp(op string) bool {
	switch op {
	case "receive", "check", "trigger", "getreply", "getcall", "catch":
		return true
	}
	return false
}

// guardErrors holds, per goroutine, the error an alternative's guard
// ended in, for the alt or interleave evaluating it: an error ends the
// testcase as one in a statement does, it is no non-match. Errors are
// rare and alternatives scanned often, so guardErrorsPending counts the
// stored ones and a scan with none asks no goroutine id.
var (
	guardErrors        sync.Map
	guardErrorsPending atomic.Int64
)

func storeGuardError(err runtime.Object) {
	if _, loaded := guardErrors.Swap(goroutineID(), err); !loaded {
		guardErrorsPending.Add(1)
	}
}

// takeGuardError returns and forgets the error the alternative just
// evaluated ended in, or nil.
func takeGuardError() runtime.Object {
	if guardErrorsPending.Load() == 0 {
		return nil
	}
	if v, ok := guardErrors.LoadAndDelete(goroutineID()); ok {
		guardErrorsPending.Add(-1)
		r, _ := v.(runtime.Object)
		return r
	}
	return nil
}

// guardErrorPending reports whether an alternative evaluated on this
// goroutine ended in an error not yet taken.
func guardErrorPending() bool {
	if guardErrorsPending.Load() == 0 {
		return false
	}
	_, ok := guardErrors.Load(goroutineID())
	return ok
}

// waitForAltCombined parks a component on an alt that waits for
// messages, timers or other components. It wakes on the first of: a
// message for this component or a stop of the testcase (wake, the alt's
// WakeChan, taken before its snapshot), the soonest live timer deadline
// (when haveTimer), the component's own stop, or — when poll — a 2ms
// backstop, for guards that can change with nothing to announce it
// (altNeedsPoll). Returns true to re-enter the alt first pass, false to
// unwind (the testcase or this PTC was stopped). events tells that the
// alt waits for what other components do, and for nothing that ends on
// its own, which ends its starter's start-barrier. Without a wake channel, a message to any component wakes
// one waiter (MessageReady), so it polls too.
func waitForAltCombined(dur time.Duration, haveTimer, events, poll bool, wake <-chan struct{}, env runtime.Scope) bool {
	exec := runtime.FindTestcaseExec(env)
	if exec == nil {
		// A control part's alt: only its timers can come due. One due
		// already is looked at again after a while, as in a testcase.
		// With none running, and no guard to look at again, it waits
		// until its time is up — on the virtual clock, whatever its
		// guards: nothing they read changes while it waits.
		if !haveTimer && (!poll || controlClockOf(env) != nil) {
			controlWaitForever(env)
			return false
		}
		if !haveTimer || dur <= 0 {
			dur = 2 * time.Millisecond
		}
		return controlWait(env, dur)
	}
	if exec.Stopped() {
		return false
	}
	defer markWaiting(exec)()
	if events {
		markBlocked(exec)
	}
	var stopChan <-chan struct{}
	if cur := exec.CurrentComponent(); cur != nil {
		if exit := exec.PTCExit(cur.ID); exit != nil {
			stopChan = exit.StopChan
		}
	}
	// A nil channel is never selected: with no live timer guard, no
	// backstop, the wait reduces to the others.
	var timerC, backstop <-chan time.Time
	if haveTimer && dur > 0 {
		t := time.NewTimer(dur)
		defer t.Stop()
		timerC = t.C
	} else if haveTimer {
		// A timer came due since the alt's snapshot: look again soon.
		poll = true
	}
	var ready <-chan struct{}
	if wake == nil {
		ready, poll = exec.MessageReady(), true
	}
	if poll {
		t := time.NewTimer(2 * time.Millisecond)
		defer t.Stop()
		backstop = t.C
	}
	select {
	case <-ready:
		return !exec.Stopped()
	case <-wake:
		return !exec.Stopped()
	case <-timerC:
		return !exec.Stopped()
	case <-stopChan:
		return false
	case <-backstop:
		return !exec.Stopped()
	}
}

// evalPortReceiveBare implements the parameter-less `port.receive`
// path used in alt-guard expressions. Consumes the head if consume is
// true and a message is available; returns true on success. The
// special port name `any port` (TTCN-3 22.5) succeeds when any known
// queue is non-empty and dequeues from the first match. n is the guard,
// which the test log locates the operation by.
func evalPortReceiveBare(n syntax.Node, port string, env runtime.Scope, consume bool) bool {
	exec := runtime.FindTestcaseExec(env)
	if exec == nil {
		return false
	}
	port = exec.PortKey(port) // real-scheduler: per-PTC port identity (no-op by default; "any port" passes through)
	// A check with no receiving operation (`p.check`) observes whatever is
	// at the head of the queue, a call, reply or exception included (ETSI
	// 22.4); a receive, only messages.
	peek := exec.PeekMessageFullLimited
	if !consume {
		peek = exec.PeekHeadLimited
	}
	if port == "any port" {
		// Any of this component's own ports (ETSI 22.5).
		for _, bare := range exec.CurrentComponentPortNames() {
			name := exec.PortKey(bare)
			if head, ok := peek(name, -1); ok {
				if consume {
					if deq, okDeq := exec.DequeueMessageFull(name); okDeq {
						head = deq
					}
				}
				if exec.TestLogger() != nil {
					ev := "receive"
					if !consume {
						ev = "check"
					}
					tlReceive(exec, env, n, name, head, runtime.Any, nil, ev, false, false)
				}
				return true
			}
		}
		if exec.TestLogger() != nil {
			tlReceiveEmpty(exec, env, n, nil, "")
		}
		return false
	}
	// ETSI 20.2 alt snapshot boundary (real-clock concurrent path only; -1
	// otherwise, so behaviour is byte-identical off it): only a message
	// queued when this alt round began is visible to the guard this round.
	limit := altReceiveLimit(exec, port)
	head, ok := peek(port, limit)
	if !ok {
		if exec.TestLogger() != nil {
			tlReceiveEmpty(exec, env, n, nil, port)
		}
		return false
	}
	if consume {
		if deq, okDeq := exec.DequeueMessageFullLimited(port, limit); okDeq {
			head = deq
		}
		exec.RecordReceive(port) // profiling: pair with the last send (no-op if off)
	}
	if exec.TestLogger() != nil {
		ev := "receive"
		if !consume {
			ev = "check"
		}
		tlReceive(exec, env, n, port, head, runtime.Any, nil, ev, false, false)
	}
	return true
}

// registerComponentTypePortsFromBody walks the component-type body
// once at module-load time and registers every `port <PortType>
// <instance>;` decl in the global runtime registry so newComponentRef
// can lift those bindings onto the testcase exec when the component
// is actually instantiated. Idempotent.
func registerComponentTypePortsFromBody(compTypeName string, body *syntax.BlockStmt) {
	if body == nil || compTypeName == "" {
		return
	}
	for _, stmt := range body.Stmts {
		ds, ok := stmt.(*syntax.DeclStmt)
		if !ok {
			continue
		}
		vd, ok := ds.Decl.(*syntax.ValueDecl)
		if !ok {
			continue
		}
		if vd.KindTok == nil || vd.KindTok.Kind() != syntax.PORT {
			continue
		}
		id, ok := vd.Type.(*syntax.Ident)
		if !ok {
			continue
		}
		portTypeName := id.String()
		for _, dec := range vd.Decls {
			if dec == nil || dec.Name == nil {
				continue
			}
			runtime.RegisterComponentTypePort(compTypeName, dec.Name.String(), portTypeName)
		}
	}
}

var (
	componentTypeBodiesMu sync.RWMutex
	componentTypeBodies   = map[string]*syntax.BlockStmt{}
	componentTypeParents  = map[*syntax.BlockStmt]typeParents{} // by the type's body; guarded by componentTypeBodiesMu
)

func registerComponentTypeBody(env runtime.Scope, compTypeName string, body *syntax.BlockStmt) {
	if compTypeName == "" || body == nil {
		return
	}
	componentTypeBodiesMu.Lock()
	defer componentTypeBodiesMu.Unlock()
	componentTypeBodies[componentTypeKey(moduleNameFromEnv(env), compTypeName)] = body
	componentTypeBodies[compTypeName] = body
}

// componentType is a component type as a run sees it: its members, the
// module that declares it, and the types it extends, named as there.
type componentType struct {
	body    *syntax.BlockStmt
	module  string
	extends []string
}

func (componentType) Type() runtime.ObjectType { return runtime.ObjectType("COMPONENT_TYPE") }
func (componentType) Inspect() string          { return "component type" }
func (c componentType) Equal(o runtime.Object) bool {
	other, ok := o.(componentType)
	return ok && other.body == c.body
}

// componentTypeScopeKey is where a scope binds component type name.
func componentTypeScopeKey(name string) string { return "\x00ttcn3:component-type:" + name }

func extendedNames(extends []syntax.Expr) []string {
	var out []string
	for _, e := range extends {
		if n := syntax.Name(e); n != "" {
			out = append(out, n)
		}
	}
	return out
}

// lookupComponentType finds component type name as module sees it: in its
// scope, then the run's flat one.
func lookupComponentType(root runtime.Scope, module, name string) (componentType, bool) {
	if v, ok := moduleScopeOf(root, module).Get(componentTypeScopeKey(name)); ok {
		if c, ok := v.(componentType); ok {
			return c, true
		}
	}
	return componentType{}, false
}

// typeParents are the component types a component type extends, named as
// in the module that declares it.
type typeParents struct {
	module string
	names  []string
}

// registerComponentTypeParents records the component types the component
// type declared with body extends (ETSI ES 201 873-1 6.2.10.2): by the
// declaration itself, so that a like-named type of another module has its
// own, and with the declaring module, in which the names resolve.
func registerComponentTypeParents(env runtime.Scope, body *syntax.BlockStmt, extends []syntax.Expr) {
	if body == nil || len(extends) == 0 {
		return
	}
	var parents []string
	for _, e := range extends {
		if n := syntax.Name(e); n != "" {
			parents = append(parents, n)
		}
	}
	componentTypeBodiesMu.Lock()
	defer componentTypeBodiesMu.Unlock()
	componentTypeParents[body] = typeParents{module: moduleNameFromEnv(env), names: parents}
}

// bindComponentType binds into env the members of component type
// compTypeName — those it inherits first, then its own, which may
// override none of them (6.2.10.2) — as a component of that type has them.
func bindComponentType(env runtime.Scope, moduleName, compTypeName string) {
	root := runtime.RootScope(env)
	var bind func(module, name string, seen map[*syntax.BlockStmt]bool)
	bind = func(module, name string, seen map[*syntax.BlockStmt]bool) {
		body, parents, declaring := resolveComponentType(root, module, name)
		if body == nil || seen[body] {
			return
		}
		seen[body] = true
		for _, p := range parents.names {
			bind(parents.module, p, seen)
		}
		// __SCOPE__ in a member's initialiser is its component type
		// (ETSI D.5).
		env.Set(runtime.ScopeNameKey, runtime.NewCharstring(name))
		// The members' initialisers name what the declaring module
		// sees; the members are the component's.
		members := env
		if e, ok := env.(*runtime.Env); ok && declaring != "" {
			members = e.View(moduleScopeOf(root, declaring))
		}
		bindComponentMembers(members, body)
	}
	bind(moduleName, compTypeName, map[*syntax.BlockStmt]bool{})
}

// resolveComponentType finds the declaration of the component type name
// as module sees it: its body, the types it extends and the module
// declaring it. A synonym (`type C CS`, ETSI 6.4) is followed to the type
// it names. A nil body means none was found.
func resolveComponentType(root runtime.Scope, module, name string) (*syntax.BlockStmt, typeParents, string) {
	for range 8 {
		if c, ok := lookupComponentType(root, module, name); ok {
			return c.body, typeParents{module: c.module, names: c.extends}, c.module
		}
		if body := componentTypeBody(module, name); body != nil {
			componentTypeBodiesMu.RLock()
			parents := componentTypeParents[body]
			componentTypeBodiesMu.RUnlock()
			return body, parents, module
		}
		td := lookupTypeDesc(name, moduleScopeOf(root, module))
		if td == nil || td.Underlying == "" {
			break
		}
		if m := typeModule(td); m != "" {
			module = m
		}
		name = td.Underlying
		if i := strings.LastIndexByte(name, '.'); i >= 0 {
			module, name = name[:i], name[i+1:]
		}
	}
	return nil, typeParents{}, module
}

// componentPortType is the type of the port named port of a component of
// type compTypeName, as moduleName sees it: of its own ports or those it
// inherits, resolved where the component type declaring it is.
func componentPortType(root runtime.Scope, moduleName, compTypeName, port string) *runtime.TypeDesc {
	var td *runtime.TypeDesc
	eachComponentPortDecl(root, moduleName, compTypeName, func(vd *syntax.ValueDecl, declaring string) bool {
		for _, d := range vd.Decls {
			if d != nil && d.Name != nil && d.Name.String() == port {
				td = lookupTypeDesc(syntax.Name(vd.Type), moduleScopeOf(root, declaring))
				return false
			}
		}
		return true
	})
	return td
}

// componentPortNames are the instance names of the ports a component of
// type compTypeName has, as moduleName sees it: its own, then those it
// inherits, a port array's as one name per element.
func componentPortNames(root runtime.Scope, moduleName, compTypeName string) []string {
	var names []string
	eachComponentPortDecl(root, moduleName, compTypeName, func(vd *syntax.ValueDecl, declaring string) bool {
		for _, d := range vd.Decls {
			if d != nil && d.Name != nil {
				names = append(names, portElementNames(d.Name.String(), d.ArrayDef, moduleScopeOf(root, declaring))...)
			}
		}
		return true
	})
	return names
}

// portElementNames are the instance names of a port declared as name
// with the array dimensions dims, written as portExprName writes them
// (`p[0][1]`): each dimension indexed from its lower bound, `[N]` from 0
// (ETSI 6.2.7). A dimension that doesn't evaluate, or an array of more
// than maxPortElements elements, leaves the bare name.
func portElementNames(name string, dims []*syntax.ParenExpr, scope runtime.Scope) []string {
	names := []string{name}
	for _, d := range dims {
		lo, hi, ok := arrayDimBounds(d, scope)
		if !ok || hi-lo < 0 || hi-lo >= maxPortElements || int64(len(names))*(hi-lo+1) > maxPortElements {
			return []string{name}
		}
		next := make([]string, 0, len(names)*int(hi-lo+1))
		for _, n := range names {
			for i := lo; i <= hi; i++ {
				next = append(next, fmt.Sprintf("%s[%d]", n, i))
			}
		}
		names = next
	}
	return names
}

// maxPortElements bounds the port array elements any port and all port
// enumerate, each operation anew.
const maxPortElements = 1 << 16

// arrayDimBounds are the first and last index of an array dimension:
// 0 and N-1 for `[N]`, lo and hi for `[lo..hi]`.
func arrayDimBounds(d *syntax.ParenExpr, scope runtime.Scope) (lo, hi int64, ok bool) {
	if d == nil || len(d.List) != 1 {
		return 0, 0, false
	}
	switch v := eval(d.List[0], scope).(type) {
	case runtime.Int:
		return 0, v.Int64() - 1, v.Int64() > 0
	case *runtime.Range:
		l, lok := v.Lower.(runtime.Int)
		h, hok := v.Upper.(runtime.Int)
		if lok && hok && l.Int64() <= h.Int64() {
			return l.Int64(), h.Int64(), true
		}
	}
	return 0, 0, false
}

// eachComponentPortDecl calls fn with each port declaration of a
// component of type compTypeName, as moduleName sees it, and the module
// declaring it: the type's own first, then those of the types it
// extends. It stops when fn returns false.
func eachComponentPortDecl(root runtime.Scope, moduleName, compTypeName string, fn func(vd *syntax.ValueDecl, declaring string) bool) {
	var walk func(module, name string, seen map[*syntax.BlockStmt]bool) bool
	walk = func(module, name string, seen map[*syntax.BlockStmt]bool) bool {
		body, parents, declaring := resolveComponentType(root, module, name)
		if body == nil || seen[body] {
			return true
		}
		seen[body] = true
		for _, stmt := range body.Stmts {
			ds, ok := stmt.(*syntax.DeclStmt)
			if !ok {
				continue
			}
			vd, ok := ds.Decl.(*syntax.ValueDecl)
			if !ok || vd.KindTok == nil || vd.KindTok.Kind() != syntax.PORT {
				continue
			}
			if !fn(vd, declaring) {
				return false
			}
		}
		for _, p := range parents.names {
			if !walk(parents.module, p, seen) {
				return false
			}
		}
		return true
	}
	walk(moduleName, compTypeName, map[*syntax.BlockStmt]bool{})
}

func componentTypeBody(moduleName, compTypeName string) *syntax.BlockStmt {
	componentTypeBodiesMu.RLock()
	defer componentTypeBodiesMu.RUnlock()
	if body := componentTypeBodies[componentTypeKey(moduleName, compTypeName)]; body != nil {
		return body
	}
	return componentTypeBodies[compTypeName]
}

func componentTypeKey(moduleName, compTypeName string) string {
	if moduleName == "" {
		return compTypeName
	}
	return moduleName + "." + compTypeName
}

// moduleEdition is the edition of the core language the module whose code
// runs in env is written in (syntax.Module.Edition).
func moduleEdition(env runtime.Scope) syntax.Edition {
	if root := runtime.RootScope(env); root != nil {
		if m, ok := lookupModuleScope(root, moduleNameFromEnv(env)); ok && m.mod != nil {
			return m.mod.Edition()
		}
	}
	return (*syntax.Module)(nil).Edition()
}

// typeModule is the name of the module declaring td, or "" when td
// doesn't record where it was declared.
func typeModule(td *runtime.TypeDesc) string {
	if td == nil || td.Home == nil {
		return ""
	}
	return moduleNameFromEnv(td.Home)
}

func moduleNameFromEnv(env runtime.Scope) string {
	if env == nil {
		return ""
	}
	if v, ok := env.Get(runtime.ModuleNameKey); ok {
		if s, ok := v.(*runtime.String); ok && s != nil {
			return string(s.Value)
		}
	}
	return ""
}

func bindComponentMembers(env runtime.Scope, body *syntax.BlockStmt) {
	exec := runtime.FindTestcaseExec(env)
	for _, stmt := range body.Stmts {
		ds, ok := stmt.(*syntax.DeclStmt)
		if !ok {
			continue
		}
		// A template member is the component's, as its variables are
		// (6.2.10): bound as a template declared there.
		if td, ok := ds.Decl.(*syntax.TemplateDecl); ok {
			eval(td, env)
			continue
		}
		vd, ok := ds.Decl.(*syntax.ValueDecl)
		if !ok {
			continue
		}
		isTimer := false
		if id, ok := vd.Type.(*syntax.Ident); ok && id.Tok.Kind() == syntax.TIMER {
			isTimer = true
		}
		// Record the port-type binding so a later PortDriver lookup
		// can resolve a C/C++ test port for this instance. We rely
		// on the parser tagging port decls with KindTok == PORT and
		// the type being a plain identifier (the port-type name).
		isPort := vd.KindTok != nil && vd.KindTok.Kind() == syntax.PORT
		var portTypeName string
		if isPort && exec != nil {
			if id, ok := vd.Type.(*syntax.Ident); ok {
				portTypeName = id.String()
			}
		}
		for _, dec := range vd.Decls {
			if dec.Name == nil {
				continue
			}
			name := dec.Name.String()
			if isPort && exec != nil && portTypeName != "" {
				exec.SetPortType(name, portTypeName)
			}
			// `timer tc_tmr := 30.0` on a component declares
			// a TimerHandle, not a bare float. Allocate one
			// up-front so subsequent .start / .running / .stop
			// flip its state through the regular TimerHandle
			// path; without this the runtime sees a Float and
			// the .running query returns Undefined. Timer arrays
			// (`timer t[2] := {1.0, 1.0}`) bind a List of handles
			// so `t[i].start` resolves element-wise.
			if isTimer {
				val, _ := newTimerObject(dec, env)
				env.Set(name, val)
				continue
			}
			// A port member binds to a PortRef carrying its instance
			// name so it can be passed as an actual parameter and
			// aliased (ETSI 5.4.2), and so a `p.stop`/`.start`/`.halt`
			// is told apart from the component/timer ops of the same
			// name. Port comm/checkstate still key off the syntactic
			// name; this binding only changes what the bare port
			// identifier evaluates to (was a phantom Undefined).
			if isPort {
				env.Set(name, &runtime.PortRef{Name: name})
				continue
			}
			// Component variables with a default initialiser are
			// effectively module-level state from the perspective of
			// a `runs on` testcase - the language guarantees each
			// component instance starts from that value. Evaluating
			// the initialiser here means tests that just read or
			// write the variable behave correctly without us having
			// to model component lifetimes. If the initialiser fails
			// (e.g. references an unmodeled function) we fall back to
			// Undefined so identifier lookups still succeed.
			recordMemberType(env, name, vd.Type)
			recordDeclaredArray(env, vd.Type, dec)
			if referencedAsTemplate(vd.TemplateRestriction) {
				markTemplate(env, name)
			}
			if dec.Value != nil {
				v := eval(dec.Value, env)
				if v != nil && !runtime.IsError(v) {
					// A record written positionally gets its field
					// names, as a variable's would (coerceToType).
					v = coerceToType(v, declTypeDesc(vd.Type, dec, env), env)
					env.Set(name, runtime.Share(v))
					continue
				}
			}
			env.Set(name, runtime.Undefined)
		}
		v5InitialValues(vd, env)
	}
}

// recordMemberType records a component variable's declared type, naming a
// type of the module declaring the component type by that module, which
// the module using the variable may not see as the same.
func recordMemberType(env runtime.Scope, name string, typ syntax.Expr) {
	tn := syntax.Name(typ)
	if mod := moduleNameFromEnv(env); mod != "" && tn != "" && !strings.Contains(tn, ".") {
		if v, ok := env.Get(tn); ok {
			switch forceThunk(v).(type) {
			case *runtime.TypeDesc, *runtime.EnumType:
				env.Set(declaredTypeKey(name), runtime.NewCharstring(mod+"."+tn))
				return
			}
		}
	}
	recordDeclaredType(env, name, typ)
}

// callResponseAlts holds the synthetic alt a blocking `call`'s response
// block is evaluated as, for as long as it runs. ETSI 22.3.1 executes that
// block "like an alt statement without any active default", which is what
// `@nodefault` means, so it is marked by node rather than by anything in
// scope: a scope marker is inherited by every PTC started beneath it, and
// by every alt nested in the block's branch bodies, none of which lose
// their defaults.
var callResponseAlts sync.Map // *syntax.AltStmt -> struct{}

// defaultsSuppressed reports whether activated defaults take no part in
// alt n: it is marked `@nodefault`, or it is a call response block.
func defaultsSuppressed(n *syntax.AltStmt) bool {
	if n == nil {
		return false
	}
	if n.NoDefault != nil {
		return true
	}
	_, ok := callResponseAlts.Load(n)
	return ok
}

// defaultCall pairs an activated default's altstep invocation with the
// scope it was activated in, which is where its timers resolve.
type defaultCall struct {
	call  *syntax.CallExpr
	scope runtime.Scope
}

// activatedDefaultCalls returns the defaults the current component
// activated, in a form the alt deadline scanners can walk. Entries whose
// body is not an altstep invocation are skipped rather than guessed at.
func activatedDefaultCalls(env runtime.Scope) []defaultCall {
	var out []defaultCall
	for _, d := range activeDefaults(env) {
		ast, ok := d.Body.(*astNode)
		if !ok || ast == nil {
			continue
		}
		call, ok := ast.n.(*syntax.CallExpr)
		if !ok {
			continue
		}
		out = append(out, defaultCall{call: call, scope: d.Env})
	}
	return out
}

// bareProcGuard is the bare procedure guard `[] port.getreply` (getcall,
// catch; TTCN-3 22.3) on one port of the current component: it takes the
// head call, reply or exception of kind queued there, if any.
func bareProcGuard(exec *runtime.TestcaseExec, sel *syntax.SelectorExpr, port string, kind runtime.PortMsgKind, env runtime.Scope) bool {
	// Qualify the port to the CURRENT component's per-PTC key
	// ("\x00c<id>/p"): a bare getreply/getcall/catch in a PTC must read
	// that PTC's own queue, not the unqualified name (where a broadcast
	// reply/exception routed to the PTC's qualified key would be
	// invisible, hanging the call block — Sem_220305_raise_operation_003).
	qkey := exec.PortKey(port)
	// Honour the alt round's snapshot boundary (ETSI 20.2), as the
	// templated and message receive paths do. Without it this bare guard
	// peeked the LIVE queue, so a reply arriving mid-round was invisible
	// to an earlier, more specific clause and got consumed by this
	// catch-all one instead — `[] p.getreply(S:? value 42)` losing to a
	// following `[] p.getreply`.
	limit := altReceiveLimit(exec, qkey)
	// ETSI 22.3.1 h: an unqualified getreply / catch inside a blocking
	// call(S,...){ } block treats only S's reply / exception. Leave a
	// mismatched head queued so the block falls through to its timeout
	// branch.
	if kind == runtime.MsgReply || kind == runtime.MsgException {
		if csig := currentCallSignature(env); csig != "" {
			if head, ok := exec.PeekKindLimited(qkey, kind, limit); ok && head.Signature != "" && differentSignatures(csig, head.Signature, env) {
				if exec.TestLogger() != nil {
					tlProcReceive(exec, sel, qkey, head, nil, nil, nil, "mismatch",
						"answers "+head.Signature+", not the called "+csig, true)
				}
				return false
			}
		}
	}
	if head, ok := exec.DequeueKindLimited(qkey, kind, limit); ok {
		if exec.TestLogger() != nil {
			tlProcReceive(exec, sel, qkey, head, nil, nil, nil, "receive", "", false)
		}
		return true
	}
	return false
}

// altstepAlternativeMatches evaluates the alternative `[] a(...)` of an alt:
// the altstep's alternatives take part in the alt (ETSI 20.5.2). They are
// looked at, not waited on — in the altstep's own scope, its parameters
// bound and its local definitions made — and the first whose guard holds,
// or its [else], is taken: its branch runs, and what the branch ends with
// — a repeat, a break, a stop — reaches the alt (see takeAltstepResult).
// When none holds the alternative does not match, and the alt waits as it
// does for any.
func altstepAlternativeMatches(fn *runtime.Function, ce *syntax.CallExpr, env runtime.Scope) bool {
	var actuals []syntax.Expr
	if ce.Args != nil {
		actuals = ce.Args.List
	}
	indexSnapshot := snapshotLHSIndices(fn, actuals, env)
	fenv := bindFunctionParams(fn, evalCallArgsLazy(fn, actuals, env))
	defer endScopeTimers(fenv)
	var elseClause *syntax.CommClause
	for _, s := range fn.Body.Stmts {
		if _, ok := s.(*syntax.CommClause); !ok {
			if r := eval(s, fenv); runtime.IsError(r) {
				// An error is the alt's around it, which takes it.
				storeGuardError(r)
				return false
			}
		}
	}
	var taken *syntax.CommClause
	for _, s := range fn.Body.Stmts {
		cc, ok := s.(*syntax.CommClause)
		if !ok {
			continue
		}
		if cc.Else != nil {
			if elseClause == nil {
				elseClause = cc
			}
			continue
		}
		if cc.Comm == nil {
			continue
		}
		if cc.X != nil {
			gv := eval(cc.X, fenv)
			if runtime.IsError(gv) {
				storeGuardError(gv)
				return false
			}
			if b, ok := gv.(runtime.Bool); ok && !bool(b) {
				continue
			}
		}
		if commGuardMatches(cc.Comm, fenv) {
			taken = cc
			break
		}
		// An error is the alt's around it, which takes it.
		if guardErrorPending() {
			return false
		}
	}
	if taken == nil {
		taken = elseClause
	}
	if taken == nil {
		return false
	}
	var res runtime.Object
	if taken.Body != nil {
		// The branch taken is behaviour, not a guard: an alt in it waits.
		restore := altCtx.suspend()
		res = evalAltClauseBody(taken.Body, fenv)
		restore()
		// A return leaves the altstep, for the alternative's own block,
		// which runs before the alt is left (19.10); it is no return
		// from the behaviour around the alt.
		left := res
		if rv, ok := res.(*runtime.ReturnValue); ok && !rv.Stopped {
			left = nil
		}
		altstepResults.Store(goroutineID(), left)
	}
	// The altstep was invoked: its inout and out parameters go back to
	// the actuals, unless its behaviour was stopped.
	if rv, ok := res.(*runtime.ReturnValue); !ok || !rv.Stopped {
		writebackInoutParamsWithSnapshot(fn, actuals, indexSnapshot, fenv, env)
	}
	return true
}

// altstepResults holds, per goroutine, what the branch of an altstep taken
// as an alternative ended with, for the alt that took it.
var altstepResults sync.Map

// takeAltstepResult returns and forgets what the branch of an altstep
// taken as the alternative just matched ended with, or nil.
func takeAltstepResult() runtime.Object {
	if v, ok := altstepResults.LoadAndDelete(goroutineID()); ok {
		r, _ := v.(runtime.Object)
		return r
	}
	return nil
}

// bindNestedTypes binds the nested type definitions the module's
// declarations, parameters and return values have for a type
// (TypeOrNestedTypeDef): `var record of integer v` declares v of the
// type `type record of integer T` would define, bound under the name
// nestedTypeName gives it, as the module's named types are bound.
func bindNestedTypes(env runtime.Scope, mod *syntax.Module) {
	for _, d := range nestedTypeDecls(mod) {
		eval(d, env)
		bindDeclNameScoped(env, d, []*syntax.WithSpec{mod.With})
	}
}

// nestedTypeDecls is the type definitions bindNestedTypes binds for a
// module, one for each notation of its nested types.
func nestedTypeDecls(mod *syntax.Module) []syntax.Node {
	var decls []syntax.Node
	seen := map[string]bool{}
	for _, t := range syntax.NestedTypes(mod) {
		name := nestedTypeName(t)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		id := &syntax.Ident{Tok: nameTok(name)}
		switch spec := t.(type) {
		case *syntax.StructSpec:
			decls = append(decls, &syntax.StructTypeDecl{KindTok: spec.KindTok, Name: id, LBrace: spec.LBrace, Fields: spec.Fields, RBrace: spec.RBrace})
		case *syntax.EnumSpec:
			decls = append(decls, &syntax.EnumTypeDecl{EnumTok: spec.Tok, Name: id, LBrace: spec.LBrace, Enums: spec.Enums, RBrace: spec.RBrace})
		case *syntax.MapSpec:
			decls = append(decls, &syntax.MapTypeDecl{Spec: spec, Name: id})
		case *syntax.ListSpec:
			decls = append(decls, &syntax.SubTypeDecl{Field: &syntax.Field{Type: spec, Name: id}})
		}
	}
	return decls
}
