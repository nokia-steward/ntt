package interpreter_test

import (
	"testing"

	"github.com/nokia/ntt/interpreter"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3"
)

// TestProcedureAndComponentOperations: catch(S, T:t) catches exceptions of
// type T only (22.3.6); getcall matches no out parameter (22.3.2); the
// alt of `@nodefault a();` considers no default (20.5.2); `c.killed;`
// with defaults active is an alt whose defaults apply (21.3.8); a port
// connected to a component that ended is no longer connected (21.3.3).
func TestProcedureAndComponentOperations(t *testing.T) {
	for name, body := range map[string]string{
		"catch with a type": `connect(self:p, self:p);
			p.raise(S, "x");
			alt {
				[] p.catch(S, integer:?) { setverdict(fail) }
				[] p.catch(S, charstring:?) { setverdict(pass) }
			}`,
		"getcall ignores out parameters": `connect(self:p, self:p);
			p.call(S:{ p_in := 1, p_out := 99 }, nowait);
			alt {
				[] p.getcall(S:{ p_in := 1, p_out := 0 }) { setverdict(pass) }
				[] p.getcall { setverdict(fail) }
			}`,
		"@nodefault altstep call": `connect(self:q, self:q);
			activate(a_any());
			q.send(1);
			T.start(0.1);
			@nodefault a_one();`,
		"killed with defaults": `var C c := C.create alive;
			c.start(f_wait());
			T.start(0.1);
			activate(a_kill(c));
			c.killed;
			setverdict(pass)`,
		"connection to an ended component": `var C c := C.create;
			connect(self:q, c:q);
			c.start(f_nothing());
			c.done;
			if (q.checkstate("Connected")) { setverdict(fail) } else { setverdict(pass) }`,
	} {
		src := `module M {
			signature S(in integer p_in, out integer p_out) exception (charstring, integer);
			type port P procedure { inout S }
			type port Q message { inout integer }
			type component C { port P p; port Q q; timer T }
			altstep a_any() runs on C { [] q.receive { setverdict(fail) } }
			altstep a_one() runs on C { [] q.receive(integer:2) { setverdict(fail) } [] T.timeout { setverdict(pass) } }
			altstep a_kill(C c) runs on C { [] T.timeout { c.kill; repeat } }
			function f_wait() runs on C { T.start(5.0); T.timeout }
			function f_nothing() runs on C { }
			testcase tc() runs on C { ` + body + ` }
		}`
		v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc",
			interpreter.TestcaseOptions{DeterministicClock: true, DeterministicScheduler: true})
		if err != nil || v != runtime.PassVerdict {
			t.Errorf("%s: %s (%s) %v", name, v, reason, err)
		}
	}
}
