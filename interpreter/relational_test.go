package interpreter_test

import (
	"testing"

	"github.com/nokia/ntt/interpreter"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3"
)

// TestFloatOrder: minus zero is less than zero, and not_a_number is equal
// to itself and greater than any other float, infinity included (7.1.3).
func TestFloatOrder(t *testing.T) {
	for name, cond := range map[string]string{
		"minus zero":      `mz < pz and pz > mz and mz <= pz and not (pz <= mz) and mz != pz and mz == -0.0`,
		"minus zero self": `mz <= mz and mz >= mz and not (mz < mz)`,
		"not_a_number":    `infinity < not_a_number and not_a_number > infinity and not_a_number == not_a_number and not (not_a_number < not_a_number) and not_a_number >= not_a_number`,
		"infinities":      `-infinity < -1.0e300 and 1.0e300 < infinity and -infinity < mz`,
		"ordinary":        `-1.5 < pz and 2.0 >= 2.0 and not (2.0 > 2.0)`,
	} {
		src := `module M {
			type component C {}
			testcase tc() runs on C {
				var float pz := 0.0, mz := -0.0;
				if (` + cond + `) { setverdict(pass) } else { setverdict(fail) }
			}
		}`
		v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
		if err != nil || v != runtime.PassVerdict {
			t.Errorf("%s: %s (%s) %v", name, v, reason, err)
		}
	}
}

// TestAnytypeAlternativesOfModules: types of the same name declared in two
// modules are different anytype alternatives (7.1.3); a type imported from
// a module is that module's alternative.
func TestAnytypeAlternativesOfModules(t *testing.T) {
	a := `module A {
		type integer MyInt;
		const anytype c_any := { MyInt := 1 };
	}`
	for name, tc := range map[string]struct {
		src  string
		want runtime.Verdict
	}{
		"own type": {`module M {
			import from A { const c_any };
			type integer MyInt;
			type component C {}
			testcase tc() runs on C {
				var anytype v := { MyInt := 1 };
				if (v != c_any) { setverdict(pass) } else { setverdict(fail) }
			}
		}`, runtime.PassVerdict},
		"imported type": {`module M {
			import from A all;
			type component C {}
			testcase tc() runs on C {
				var anytype v := { MyInt := 1 };
				var anytype w := c_any;
				if (v == c_any and w == v) { setverdict(pass) } else { setverdict(fail) }
			}
		}`, runtime.PassVerdict},
	} {
		v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, tc.src), parse(t, a)}, "M.tc", interpreter.TestcaseOptions{})
		if err != nil || v != tc.want {
			t.Errorf("%s: %s (%s) %v, want %s", name, v, reason, err, tc.want)
		}
	}
}
