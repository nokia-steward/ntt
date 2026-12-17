package semantic

import "testing"

// A definition without `runs on` cannot use the members of a component
// (16.1), but in `c:p` the port is the port of component c (21.1.1).
func TestRunsOnMissingRules(t *testing.T) {
	for _, tt := range []struct {
		stmt string
		want bool
	}{
		{`map(v_ptc:p, system:p);`, false},
		{`connect(v_ptc:pa[0], mtc:p);`, false},
		{`p.send(1);`, true},
		{`pa[0].send(1);`, true},
	} {
		codes := analyzeCodes(t, `module M {
			type port P message { inout integer }
			type component C { port P p; port P pa[2] }
			testcase tc() system C {
				var C v_ptc := C.create;
				`+tt.stmt+`
			}
		}`)
		if got := hasCode(codes, "runs-on-missing"); got != tt.want {
			t.Errorf("%s: runs-on-missing = %v, want %v (%v)", tt.stmt, got, tt.want, codes)
		}
	}
}
