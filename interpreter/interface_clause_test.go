package interpreter_test

import (
	"testing"

	"github.com/nokia/ntt/interpreter"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3"
)

// TestInterfaceClause: calling a function whose mtc or system clause
// names a component type the running MTC or test system interface is not
// compatible with, one lacking a port of it, is an error (6.3.3, 16.1.0).
func TestInterfaceClause(t *testing.T) {
	for name, tc := range map[string]struct {
		clause, header string
		want           runtime.Verdict
	}{
		"mtc compatible":      {"mtc CA", "runs on CA", runtime.PassVerdict},
		"mtc incompatible":    {"mtc CA", "runs on CX", runtime.ErrorVerdict},
		"system compatible":   {"system CA", "runs on CX system CA", runtime.PassVerdict},
		"system incompatible": {"system CA", "runs on CA system CX", runtime.ErrorVerdict},
		"system is the MTC":   {"system CA", "runs on CA", runtime.PassVerdict},
		"variables only":      {"mtc CV", "runs on CX", runtime.PassVerdict},
	} {
		src := `module M {
			type port P message { inout integer }
			type component CA { port P p }
			type component CX { port P q }
			type component CV { var integer v }
			function f() ` + tc.clause + ` { setverdict(pass) }
			function g() { f() }
			testcase tc() ` + tc.header + ` { g() }
		}`
		v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
		if err != nil || v != tc.want {
			t.Errorf("%s: %s (%s) %v, want %s", name, v, reason, err, tc.want)
		}
	}
}
