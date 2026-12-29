package interpreter_test

import (
	"testing"

	"github.com/nokia/ntt/interpreter"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3"
)

// TestUninitialisedOperands: lengthof of an uninitialised variable
// (16.1.2 a), a matching template not completely initialised at the time
// of the receiving operation (15.1) and an uninitialised parameter of a
// signature template the operation looks at (15.2) are errors.
func TestUninitialisedOperands(t *testing.T) {
	const window = `timer t := 1.0; t.start; `
	for name, tc := range map[string]struct {
		body string
		want runtime.Verdict
	}{
		"lengthof":                    {`var charstring s; var integer n := lengthof(s); setverdict(pass)`, runtime.ErrorVerdict},
		"lengthof of an empty string": {`var charstring s := ""; if (lengthof(s) == 0) { setverdict(pass) }`, runtime.PassVerdict},
		"lengthof of a field's missing attribute": {`var RoU e := R.f1.encode;
			if (lengthof(e) == 0 and lengthof(R.f1.variant) == 0) { setverdict(pass) }`, runtime.PassVerdict},
		"receive": {window + `var template R m; m.f1 := 1; p.send(R:{1, "a"});
			alt { [] p.receive(m) { setverdict(fail) } [] t.timeout { setverdict(pass) } }`, runtime.ErrorVerdict},
		"receive, never assigned": {window + `var template R m; p.send(R:{1, "a"});
			alt { [] p.receive(m) { setverdict(fail) } [] t.timeout { setverdict(pass) } }`, runtime.ErrorVerdict},
		"receive, wildcards": {window + `var template R m; m.f1 := ?; m.f2 := ?; p.send(R:{1, "a"});
			alt { [] p.receive(m) { setverdict(pass) } [] t.timeout { setverdict(fail) } }`, runtime.PassVerdict},
		"any from receive": {window + `var template R m; m.f1 := 1; pa[1].send(R:{1, "a"});
			alt { [] any from pa.receive(m) { setverdict(fail) } [] t.timeout { setverdict(pass) } }`, runtime.ErrorVerdict},
		"call": {`var template integer u; q.call(S:{a := 1, b := -, c := u}, nowait); setverdict(pass)`, runtime.ErrorVerdict},
		"getcall": {window + `var template integer u; q.call(S:{1, -, 3}, nowait);
			alt { [] q.getcall(S:{1, -, u}) { setverdict(fail) } [] t.timeout { setverdict(pass) } }`, runtime.ErrorVerdict},
		"getcall, out parameter not looked at": {window + `var template integer u; q.call(S:{1, -, 3}, nowait);
			alt { [] q.getcall(S:{a := 1, b := u, c := 3}) { setverdict(pass) } [] t.timeout { setverdict(fail) } }`, runtime.PassVerdict},
	} {
		src := `module M {
			type record R { integer f1, charstring f2 }
			type record of universal charstring RoU;
			signature S(in integer a, out integer b, inout integer c);
			type port P message { inout R }
			type port Q procedure { inout S }
			type component C { port P p, pa[2]; port Q q }
			testcase tc() runs on C {
				connect(self:p, self:p); connect(self:pa[1], self:pa[1]); connect(self:q, self:q);
				` + tc.body + `
			}
		}`
		v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
		if err != nil || v != tc.want {
			t.Errorf("%s: %s (%s) %v, want %s", name, v, reason, err, tc.want)
		}
	}
}

// TestAllFromMatchingAttributes: `all from` a template with a length
// restriction or ifpresent gives its elements (B.1.2.6, B.1.2.7).
func TestAllFromMatchingAttributes(t *testing.T) {
	src := `module M {
		type set of integer SoI;
		type component C {}
		template SoI src := {1, 2} length(1..10);
		template SoI opt := {1, 2} ifpresent;
		testcase tc() runs on C {
			template SoI super := superset(all from src);
			template SoI sub := subset(all from opt);
			if (match(SoI:{3, 4}, super) or match(SoI:{3}, sub)) { setverdict(fail, "matches other elements") }
			if (not match(SoI:{2, 1, 5}, super) or not match(SoI:{2}, sub)) { setverdict(fail, "does not match") }
			setverdict(pass)
		}
	}`
	v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
	if err != nil || v != runtime.PassVerdict {
		t.Errorf("%s (%s) %v, want pass", v, reason, err)
	}
}
