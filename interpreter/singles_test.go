package interpreter_test

import (
	"testing"

	"github.com/nokia/ntt/interpreter"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3"
)

// TestSmallRuntimeRules: select union of an uninitialised union (19.3.2),
// a send to a component the port is not connected to (22.1.3) and
// istemplatekind of an uninitialised variable (C.3.5) are errors; a
// character may be beyond Unicode's range (C.1.12); (all from t) is a
// template list (B.1.2.1).
func TestSmallRuntimeRules(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want runtime.Verdict
	}{
		"select union of an unbound union": {`var U u; select union (u) { case (i) {} case else {} } setverdict(pass)`, runtime.ErrorVerdict},
		"send to an unconnected component": {`var C a := C.create, b := C.create; connect(mtc:p, a:p);
			p.send(1) to b; setverdict(pass)`, runtime.ErrorVerdict},
		"istemplatekind of an unbound variable": {`var template integer t; log(istemplatekind(t, "value")); setverdict(pass)`, runtime.ErrorVerdict},
		"character beyond Unicode": {`var universal charstring s := char(127, 255, 255, 255);
			if (unichar2int(s) == 2147483647) { setverdict(pass) } else { setverdict(fail, unichar2int(s)) }`, runtime.PassVerdict},
		"template list of all from": {`template RoI t := { 20, 21 };
			if (match(0, (all from t)) or not match(21, (all from t))) { setverdict(fail) } else { setverdict(pass) }`, runtime.PassVerdict},
	} {
		src := `module M {
			type union U { integer i, charstring s }
			type record of integer RoI;
			type port P message { inout integer }
			type component C { port P p }
			testcase tc() runs on C { ` + tc.body + ` }
		}`
		v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
		if err != nil || v != tc.want {
			t.Errorf("%s: %s (%s) %v, want %s", name, v, reason, err, tc.want)
		}
	}
}
