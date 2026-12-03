package interpreter_test

import (
	"testing"

	"github.com/nokia/ntt/interpreter"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3"
)

// TestPatternFieldReferenceAndConcatenation: a pattern may refer to a
// field of a definition, `{c_rec.f}` (B.1.5.2), and a pattern written as a
// concatenation reads the characters of a value in it as pattern text
// (B.1.5.0).
func TestPatternFieldReferenceAndConcatenation(t *testing.T) {
	src := `module M {
		type record R { charstring f }
		type component C {}
		const R c_rec := { f := "r" };
		const charstring c_value := "ab?";
		template charstring mw_tail := pattern "?xyz*0";
		template charstring mw_field := pattern "x{c_rec.f}";
		template charstring mw_concat := pattern c_value & mw_tail;
		testcase tc() runs on C {
			if (match("xr", mw_field) and not match("xq", mw_field)
				and match("ab12xyz0", mw_concat) and not match("ab1xyz0", mw_concat)) {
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
