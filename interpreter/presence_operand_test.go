package interpreter_test

import (
	"testing"

	"github.com/nokia/ntt/interpreter"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3"
)

// TestPresenceOperands: a presence operator resolves its reference left
// to right and evaluates nothing after a part that is not there; an
// index expression is evaluated once, and its error, or an omitted
// index, is an error of the call (7.1.8.0).
func TestPresenceOperands(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want runtime.Verdict
	}{
		"nothing after an omitted field": {`var R v_r := { f1 := omit };
			if (ispresent(v_r.f1.g1[f()]) or vc != 0) { setverdict(fail) } else { setverdict(pass) }`, runtime.PassVerdict},
		"nothing after a missing element": {`var RoRoI v_l := { { 1 } };
			if (isbound(v_l[4][f()]) or vc != 0) { setverdict(fail) } else { setverdict(pass) }`, runtime.PassVerdict},
		"an index evaluated once": {`var RoRoI v_l := { { 1 } };
			if (not isbound(v_l[0][f()]) or vc != 1) { setverdict(fail) } else { setverdict(pass) }`, runtime.PassVerdict},
		"an omitted index": {`var RoI v_l := { 1 }; var O v_o := { i := omit };
			log(isbound(v_l[v_o.i])); setverdict(pass)`, runtime.ErrorVerdict},
		"no reference": {`var integer z := 0; log(isbound(1 / z)); setverdict(pass)`, runtime.ErrorVerdict},
	} {
		src := `module M {
			type record of integer RoI;
			type record of RoI RoRoI;
			type record Inner { RoI g1 }
			type record R { Inner f1 optional }
			type record O { integer i optional }
			type component C { var integer vc := 0 }
			function f() runs on C return integer { vc := vc + 1; return 0 }
			testcase tc() runs on C { ` + tc.body + ` }
		}`
		v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
		if err != nil || v != tc.want {
			t.Errorf("%s: %s (%s) %v, want %s", name, v, reason, err, tc.want)
		}
	}
}
