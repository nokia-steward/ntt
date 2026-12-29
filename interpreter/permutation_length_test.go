package interpreter_test

import (
	"testing"

	"github.com/nokia/ntt/interpreter"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3"
)

// TestPermutationBoundedStar: a `* length(n..m)` inside a permutation
// matches n to m of the elements the permutation takes (B.1.3.3 note 2).
func TestPermutationBoundedStar(t *testing.T) {
	src := `module M {
		type record of integer RoI;
		type component C {}
		template RoI mw := { permutation(1, 2, * length(1)) };
		template RoI mw2 := { permutation(1, * length(0 .. 2)), 9 };
		testcase tc() runs on C {
			if (match({1, 3, 2}, mw) and match({2, 3, 1}, mw) and not match({1, 2}, mw) and not match({1, 3, 4, 2}, mw)
				and match({1, 9}, mw2) and match({5, 1, 6, 9}, mw2) and not match({5, 6, 7, 1, 9}, mw2)) {
				setverdict(pass)
			} else {
				setverdict(fail)
			}
		}
	}`
	v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
	if err != nil || v != runtime.PassVerdict {
		t.Errorf("%s (%s) %v, want pass", v, reason, err)
	}
}
