package interpreter_test

import (
	"testing"

	"github.com/nokia/ntt/interpreter"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3"
)

// TestSendReceiver: sending on a port neither connected nor mapped is an
// error (22.2.1 f), but for the MTC of a testcase without a system
// clause, whose ports are the test system interface (16.3); a sender
// stored in a variable of an incompatible component type is an error
// (6.3.3, 22.2.2).
func TestSendReceiver(t *testing.T) {
	for name, tc := range map[string]struct {
		header, body string
		want         runtime.Verdict
	}{
		"system clause": {"system C", `p.send(1); setverdict(pass)`, runtime.ErrorVerdict},
		"MTC only":      {"", `p.send(1); p.receive(integer:1); setverdict(pass)`, runtime.PassVerdict},
		"PTC":           {"", `var C c := C.create; c.start(f()); c.done; setverdict(pass)`, runtime.ErrorVerdict},
		"incompatible sender": {"", `var C c := C.create; connect(self:p, c:p); c.start(g());
			var D d; p.receive -> sender d; setverdict(pass)`, runtime.ErrorVerdict},
		"compatible sender": {"", `var C c := C.create; connect(self:p, c:p); c.start(g());
			var C d; p.receive -> sender d; setverdict(pass)`, runtime.PassVerdict},
	} {
		src := `module M {
			type port P message { inout integer }
			type component C { port P p }
			type component D { port P p; var integer extra }
			function f() runs on C { p.send(1) }
			function g() runs on C { p.send(1) }
			testcase tc() runs on C ` + tc.header + ` { ` + tc.body + ` }
		}`
		v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
		if err != nil || v != tc.want {
			t.Errorf("%s: %s (%s) %v, want %s", name, v, reason, err, tc.want)
		}
	}
}
