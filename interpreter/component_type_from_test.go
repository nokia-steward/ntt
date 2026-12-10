package interpreter_test

import (
	"testing"

	"github.com/nokia/ntt/interpreter"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3"
)

// TestComponentTypeChecks: `from CT:?` matches a sender of a component
// type compatible with CT only (6.2.11, 6.3.3); a create naming a host
// the component cannot be deployed on is an error (21.3.1); a constant
// of a scope with the optional attribute "implicit omit" has its unset
// optional fields omitted (10, 27.7).
func TestComponentTypeChecks(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want runtime.Verdict
	}{
		"from incompatible type": {`timer T := 1.0; var CB c := CB.create; connect(self:p, c:p); c.start(f()); T.start;
			alt { [] p.receive from CA:? { setverdict(fail) } [] p.receive from CB:? { setverdict(pass) } [] T.timeout { setverdict(inconc) } }`, runtime.PassVerdict},
		"local host":   {`var CA c := CA.create("ptc", "localhost"); setverdict(pass)`, runtime.PassVerdict},
		"remote host":  {`var CA c := CA.create("ptc", "nonexistent.host.invalid"); setverdict(pass)`, runtime.ErrorVerdict},
		"scoped const": {`if (isbound(c_r.b) and not ispresent(c_r.b)) { setverdict(pass) } else { setverdict(fail) }`, runtime.PassVerdict},
	} {
		src := `module M {
			type port P message { inout integer }
			type component CM { port P p }
			type component CA { var integer a; port P p }
			type component CB { var float b; port P p }
			type record R { integer a, integer b optional }
			group g { const R c_r := { a := 1 } } with { optional "implicit omit" }
			function f() runs on CB { p.send(1) }
			testcase tc() runs on CM { ` + tc.body + ` }
		}`
		v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
		if err != nil || v != tc.want {
			t.Errorf("%s: %s (%s) %v, want %s", name, v, reason, err, tc.want)
		}
	}
}
