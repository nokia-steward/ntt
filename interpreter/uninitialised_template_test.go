package interpreter_test

import (
	"testing"

	"github.com/nokia/ntt/interpreter"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3"
)

// TestUninitialisedTemplates: matching against an uninitialised template,
// or a template list with an uninitialised member, and sending a value
// that is not completely initialised are errors (15.9, 15.7.1, 22.2.1);
// an enumerated value is matched with any integer template (B.1.2.10).
func TestUninitialisedTemplates(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want runtime.Verdict
	}{
		"unbound template field": {`var template R t; t.f1 := 1;
			log(match(5, t.f2)); setverdict(pass)`, runtime.ErrorVerdict},
		"unbound member of a template list": {`var integer u;
			log(match(1, (1, u))); setverdict(pass)`, runtime.ErrorVerdict},
		"element of a value sent": {`var RoI v; v[2] := 3;
			p.send(v); setverdict(pass)`, runtime.ErrorVerdict},
		"enumerated value with integer templates": {`
			if (match(Other(25), Other(5..6, mw_greater20)) and not match(Other(10), Other(complement(0..20)))) { setverdict(pass) } else { setverdict(fail) }`, runtime.PassVerdict},
	} {
		src := `module M {
			type record R { integer f1, integer f2 }
			type record of integer RoI;
			type enumerated Days { Christmas(0), Easter(1), Other(2..365) }
			type port P message { inout RoI }
			type component C { port P p }
			template integer mw_greater20 := complement(0 .. 20);
			testcase tc() runs on C { connect(self:p, self:p); ` + tc.body + ` }
		}`
		v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
		if err != nil || v != tc.want {
			t.Errorf("%s: %s (%s) %v, want %s", name, v, reason, err, tc.want)
		}
	}
}
