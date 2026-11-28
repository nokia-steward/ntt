package interpreter_test

import (
	"testing"

	"github.com/nokia/ntt/interpreter"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3"
)

// TestPromotedFields: a field of an embedded field whose name is unique
// at its depth is promoted, read and written through the embedding
// record (6.2.1.4).
func TestPromotedFields(t *testing.T) {
	src := `module M {
		type component C {}
		type record Point { integer x, integer y }
		type record Inner { Point, integer z }
		type record Outer { Inner, integer z }
		testcase tc() runs on C {
			var Outer o;
			o.x := 1;
			o.Inner.Point.y := 2;
			o.z := 3;
			o.Inner.z := 4;
			if (o.Inner.Point.x == 1 and o.y == 2 and o.z == 3 and o.Inner.z == 4) {
				setverdict(pass);
			} else {
				setverdict(fail, o);
			}
		}
	}`
	v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
	if err != nil || v != runtime.PassVerdict {
		t.Errorf("%s (%s) %v", v, reason, err)
	}
}

// TestStringElementsAndLocalFuzzy: an uninitialised string has no element
// but the first, and no string an element past its end (6.1.1.1); a
// local @fuzzy template is evaluated each time it is referenced (15.0).
func TestStringElementsAndLocalFuzzy(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want runtime.Verdict
	}{
		"first element of an unbound string": {`var charstring s; s[0] := "a";
			if (s == "a") { setverdict(pass) } else { setverdict(fail, s) }`, runtime.PassVerdict},
		"second element of an unbound string": {`var charstring s; s[1] := "a"; setverdict(pass)`, runtime.ErrorVerdict},
		"bit past the end":                    {`var bitstring b := '1'B; b[4] := '1'B; setverdict(pass)`, runtime.ErrorVerdict},
		"bit at the end": {`var bitstring b := '1'B; b[1] := '0'B;
			if (b == '10'B) { setverdict(pass) } else { setverdict(fail, b) }`, runtime.PassVerdict},
		"local fuzzy template": {`template @fuzzy integer t := f();
			var integer a := valueof(t); var integer b := valueof(t);
			if (a == 1 and b == 2) { setverdict(pass) } else { setverdict(fail, a, b) }`, runtime.PassVerdict},
	} {
		src := `module M {
			type component C { var integer vc := 0 }
			function f() runs on C return integer { vc := vc + 1; return vc }
			testcase tc() runs on C { ` + tc.body + ` }
		}`
		v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
		if err != nil || v != tc.want {
			t.Errorf("%s: %s (%s) %v, want %s", name, v, reason, err, tc.want)
		}
	}
}
