package interpreter_test

import (
	"testing"

	"github.com/nokia/ntt/interpreter"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3"
)

// TestCatchAnyCatchesTheCallTimeout: a catch of any exception also catches
// the timeout exception of the blocking call (22.3.6), unless the call
// block has a catch(timeout) clause (ETSI Sem_220301_CallOperation_020).
func TestCatchAnyCatchesTheCallTimeout(t *testing.T) {
	for name, guard := range map[string]string{
		"bare":       `[] p.catch { setverdict(pass) }`,
		"any port":   `[] any port.catch { setverdict(pass) }`,
		"timeout":    `[] p.catch(timeout) { setverdict(pass) }`,
		"redirected": `[] p.catch -> sender v_c { setverdict(pass) }`,
		// A catch(timeout) clause takes the timeout, though after it.
		"catch(timeout) after": `[] p.catch { setverdict(fail) } [] p.catch(timeout) { setverdict(pass) }`,
	} {
		src := `module M {
			signature S() exception (integer);
			type port P procedure { inout S }
			type component C { port P p }
			function server() runs on C { p.getcall(S:{}) }
			testcase tc() runs on C {
				var C v_c;
				var C ptc := C.create;
				connect(mtc:p, ptc:p);
				ptc.start(server());
				p.call(S:{}, 0.05) { ` + guard + ` }
			}
		}`
		v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
		if err != nil || v != runtime.PassVerdict {
			t.Errorf("%s: %s (%s) %v", name, v, reason, err)
		}
	}
}
