package interpreter_test

import (
	"testing"

	"github.com/nokia/ntt/interpreter"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3"
)

// TestImplicitOmitTrailingAndScope: with the optional attribute "implicit
// omit", a value list ending before trailing optional fields has them
// omitted (6.2.1.0), and an assignment in a testcase with that attribute
// omits the optional fields it leaves unset (6.2.1.1, 27.7).
func TestImplicitOmitTrailingAndScope(t *testing.T) {
	src := `module M {
		type record Inner { integer s1, integer s2 optional }
		type record R { integer f1, integer f2 optional, Inner f3 optional }
		type component C {}
		const R c_short := { 1 } with { optional "implicit omit" }
		const R c_dash := { 1, - } with { optional "implicit omit" }
		testcase tc() runs on C {
			var R v := { f1 := 1, f2 := 2, f3 := omit };
			v.f3.s1 := 5;
			if (c_short == { 1, omit, omit } and c_dash == { 1, omit, omit }
				and isbound(v.f3.s2) and not ispresent(v.f3.s2)) {
				setverdict(pass)
			} else {
				setverdict(fail)
			}
		} with { optional "implicit omit" }
	}`
	v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
	if err != nil || v != runtime.PassVerdict {
		t.Errorf("%s (%s) %v, want pass", v, reason, err)
	}
}
