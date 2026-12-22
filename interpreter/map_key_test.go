package interpreter_test

import (
	"testing"

	"github.com/nokia/ntt/interpreter"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3"
)

// TestMapKeys: a key of any type indexes a map (6.2.15); a key is
// completely initialised (6.2.15.4 a) and holds no matching symbol
// (6.2.15.9).
func TestMapKeys(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want runtime.Verdict
	}{
		"float keys": {`var MF m := { [1.0] := "a", [2.1] := "b" };
			if (m[2.1] == "b" and lengthof(m) == 2) { setverdict(pass) }`, runtime.PassVerdict},
		"record keys": {`var MR m := { [{1, 2}] := 12 };
			m[{1, 2}] := 13;
			if (m[{1, 2}] == 13 and lengthof(m) == 1) { setverdict(pass) }`, runtime.PassVerdict},
		"maps equal whatever the order": {`var MR a := { [{1, 2}] := 1, [{3, 4}] := 2 };
			var MR b := { [{3, 4}] := 2, [{1, 2}] := 1 };
			if (a == b) { setverdict(pass) }`, runtime.PassVerdict},
		"partial key on the left": {`var MR m := { [{1, 2}] := 12 };
			var K k; k.a := 1;
			m[k] := 1;
			setverdict(pass)`, runtime.ErrorVerdict},
		"partial key on the right": {`var MR m := { [{1, 2}] := 12 };
			var K k; k.a := 1;
			var integer i := m[k];
			setverdict(pass)`, runtime.ErrorVerdict},
		"missing key on the right": {`var MF m := { [1.0] := "a" };
			var charstring s := m[2.0];
			setverdict(pass)`, runtime.ErrorVerdict},
		"isbound of a missing key": {`var MF m := { [1.0] := "a" };
			if (not isbound(m[2.0]) and not ispresent(m[2.0])) { setverdict(pass) }`, runtime.PassVerdict},
		"matching symbol as a key": {`var template charstring t := ?;
			var template MF m := { [t] := ? };
			setverdict(pass)`, runtime.ErrorVerdict},
	} {
		src := `module M {
			type record K { integer a, integer b }
			type map from float to charstring MF;
			type map from K to integer MR;
			type component C {}
			testcase tc() runs on C { ` + tc.body + ` }
		}`
		v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
		if err != nil || v != tc.want {
			t.Errorf("%s: %s (%s) %v, want %s", name, v, reason, err, tc.want)
		}
	}
}

// TestFieldTypeSubtype: `type T.f S` keeps the subtyping of field f
// (6.2.1.1).
func TestFieldTypeSubtype(t *testing.T) {
	for name, tc := range map[string]struct {
		value string
		want  runtime.Verdict
	}{
		"inside":  {"10", runtime.PassVerdict},
		"outside": {"11", runtime.ErrorVerdict},
	} {
		src := `module M {
			type record R { integer f1 (1 .. 10), charstring f2 optional }
			type R CR ({1, omit}, {2, "xyz"});
			type CR.f1 I;
			type component C {}
			testcase tc() runs on C { var I v := ` + tc.value + `; setverdict(pass) }
		}`
		v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
		if err != nil || v != tc.want {
			t.Errorf("%s: %s (%s) %v, want %s", name, v, reason, err, tc.want)
		}
	}
}
