package interpreter_test

import (
	"testing"

	"github.com/nokia/ntt/interpreter"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3"
)

// TestProcedureQueueTop: a procedure port has one queue for its calls,
// replies and exceptions; getreply, catch and check look at its top entry
// only (22.3, 22.4).
func TestProcedureQueueTop(t *testing.T) {
	src := `module M {
		signature S(in integer p) return integer exception (charstring);
		type port PP procedure { inout S }
		type component C { port PP q1, q2; timer T := 1.0 }
		testcase tc() runs on C {
			connect(mtc:q1, mtc:q2);
			q1.call(S:{1}, nowait);
			q1.call(S:{2}, nowait);
			q2.getcall(S:{1});
			q2.raise(S, charstring:"e");
			q2.getcall(S:{2});
			q2.reply(S:{2} value 7);
			T.start;
			alt {
			[] q1.check(getreply) { setverdict(fail) }
			[] q1.check(catch(S, charstring:"e")) { setverdict(pass) }
			[] T.timeout { setverdict(inconc) }
			}
		}
	}`
	v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
	if err != nil || v != runtime.PassVerdict {
		t.Errorf("%s (%s) %v, want pass", v, reason, err)
	}
}
