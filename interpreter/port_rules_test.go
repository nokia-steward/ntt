package interpreter_test

import (
	"testing"

	"github.com/nokia/ntt/interpreter"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3"
)

// TestReceiveOutsideTheTemplateSubtype: a received value not complying
// with the subtype of the template's type is never provided for matching
// (B.1.5.0).
func TestReceiveOutsideTheTemplateSubtype(t *testing.T) {
	for name, tc := range map[string]struct {
		sent string
		want runtime.Verdict
	}{
		"outside": {`"xyz"`, runtime.PassVerdict},
		"inside":  {`"abc"`, runtime.FailVerdict},
	} {
		src := `module M {
			type charstring Abc ("a".."c");
			type port P message { inout charstring }
			type component C { port P p }
			template Abc mw_any := pattern "*";
			testcase tc() runs on C {
				connect(self:p, self:p);
				p.send(charstring:` + tc.sent + `);
				alt {
					[] p.receive(mw_any) { setverdict(fail) }
					[] p.receive(charstring:?) { setverdict(pass) }
				}
			}
		}`
		v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
		if err != nil || v != tc.want {
			t.Errorf("%s: %s (%s) %v, want %s", name, v, reason, err, tc.want)
		}
	}
}

// TestSendOnADisconnectedPort: sending on a port that was connected and is
// no longer is an error, a port of the MTC of a testcase without a system
// clause included (22.2.1 f); one never connected is that MTC's test
// system interface.
func TestSendOnADisconnectedPort(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want runtime.Verdict
	}{
		"disconnected":         {`var C c := C.create; connect(mtc:p, c:p); disconnect(mtc:p, c:p); setverdict(pass); p.send(1)`, runtime.ErrorVerdict},
		"never connected":      {`p.send(1); p.receive(integer:1); setverdict(pass)`, runtime.PassVerdict},
		"unbound length bound": {`var integer n; var template charstring t := ? length(n); setverdict(pass)`, runtime.ErrorVerdict},
	} {
		src := `module M {
			type port P message { inout integer }
			type component C { port P p }
			testcase tc() runs on C { ` + tc.body + ` }
		}`
		v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
		if err != nil || v != tc.want {
			t.Errorf("%s: %s (%s) %v, want %s", name, v, reason, err, tc.want)
		}
	}
}
