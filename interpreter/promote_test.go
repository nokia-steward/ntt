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

// TestArrayBoundsDefaultsAndPositions: a variable of an array type with a
// lower bound has it, one of a record of type starts at 0 (6.2.7); a
// default `-` of a modified template is its base's, and an empty
// modification changes no field (15.5); a value of
// another compatible set type is its fields by position (6.3.2.2).
func TestArrayBoundsDefaultsAndPositions(t *testing.T) {
	src := `module M {
		type component C {}
		type integer A[2 .. 5];
		type record length (4) of integer RoI;
		type set F { integer a, integer b }
		type set H { integer b, integer a }
		type record R { integer f1, integer f2 }
		template R m_r1(integer p := 5) := { f1 := p, f2 := 0 };
		template R m_r2(integer p := -) modifies m_r1 := { f2 := 1 };
		template R m_r3 modifies m_r1 := { };
		template R m_r4(integer p := 7) modifies m_r1 := { };
		testcase tc() runs on C {
			var A a := { 10, 20, 30, 40 };
			var RoI r := a;
			var H h := { a := 2, b := 1 };
			var F f := h;
			if (a[2] == 10 and a[5] == 40 and r[0] == 10 and valueof(m_r2()).f1 == 5 and valueof(m_r3).f1 == 5 and valueof(m_r4()).f1 == 7 and f.a == 1 and f.b == 2) {
				setverdict(pass);
			} else {
				setverdict(fail, a, r, f);
			}
		}
	}`
	v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
	if err != nil || v != runtime.PassVerdict {
		t.Errorf("%s (%s) %v", v, reason, err)
	}
}

// TestUnionDefaults: a union value with its @default alternative chosen
// is a value of that alternative's type, along nested defaults, and a
// value of that type one of the union (6.3.2.4).
func TestUnionDefaults(t *testing.T) {
	src := `module M {
		type component C {}
		type union UInner { @default integer i, boolean b }
		type union UOuter { @default UInner u, charstring s }
		type union UC { integer i }
		type union UA { integer i, charstring d }
		type union US { @default UC d, boolean b }
		testcase tc() runs on C {
			var UOuter o := 5;
			var integer n := o;
			var UInner w := { b := true };
			w := 7;
			var US s := { d := { i := 1 } };
			var UA a := s;
			if (ischosen(o.u.i) and o.u.i == 5 and n == 5 and ischosen(w.i) and w.i == 7 and ischosen(a.i) and a.i == 1) {
				setverdict(pass);
			} else {
				setverdict(fail, o, n, w, a);
			}
		}
	}`
	v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
	if err != nil || v != runtime.PassVerdict {
		t.Errorf("%s (%s) %v", v, reason, err)
	}
}
