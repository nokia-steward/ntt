package interpreter_test

import (
	"testing"

	"github.com/nokia/ntt/interpreter"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3"
)

// TestIsvalueIncompleteRecord: isvalue of a record a field of which was
// never given a value is false; it is not completely initialised
// (7.1.8.3). With every field given one, omit included, it is true.
func TestIsvalueIncompleteRecord(t *testing.T) {
	src := `module M {
		type record R { integer f1, integer f2, integer f3 optional }
		type component C {}
		testcase tc() runs on C {
			var R v;
			v.f1 := 1;
			var boolean before := isvalue(v);
			v.f2 := 2;
			v.f3 := omit;
			if (not before and isvalue(v)) { setverdict(pass) } else { setverdict(fail) }
		}
	}`
	v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
	if err != nil || v != runtime.PassVerdict {
		t.Errorf("%s (%s) %v, want pass", v, reason, err)
	}
}
