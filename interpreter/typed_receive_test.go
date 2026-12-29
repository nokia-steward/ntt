package interpreter_test

import (
	"testing"

	"github.com/nokia/ntt/interpreter"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3"
)

// TestTypedReceive: a typed receive template does not match a message
// sent as a value of another type, one of the same structure or an alias
// of it, for communication operations require strong typing (6.3.4).
func TestTypedReceive(t *testing.T) {
	for name, tc := range map[string]struct {
		send string
		want runtime.Verdict
	}{
		"same structure": {`R1:{ f := 1 }`, runtime.PassVerdict},
		"alias":          {`v_alias`, runtime.PassVerdict},
	} {
		src := `module M {
			type record R1 { integer f }
			type record R2 { integer f }
			type R2 Alias;
			type port P message { inout R1, R2, Alias }
			type component C { port P p }
			function f() runs on C {
				var Alias v_alias := { f := 1 };
				p.send(` + tc.send + `)
			}
			testcase tc() runs on C {
				var C c := C.create; connect(self:p, c:p); c.start(f());
				alt {
				[] p.receive(R2:?) { setverdict(fail) }
				[] p.receive(R1:?) { setverdict(pass) }
				[] p.receive(Alias:?) { setverdict(pass) }
				}
			}
		}`
		v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
		if err != nil || v != tc.want {
			t.Errorf("%s: %s (%s) %v, want %s", name, v, reason, err, tc.want)
		}
	}
}
