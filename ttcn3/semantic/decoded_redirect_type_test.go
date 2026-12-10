package semantic

import "testing"

// A field decoded with @decoded that the template matches with decmatch
// is stored into a variable of a type compatible with the decmatch
// template's (22.2.2 m).
func TestDecodedRedirectType(t *testing.T) {
	for _, tt := range []struct {
		target string
		want   bool
	}{
		{"v_i", false},
		{"v_w", true},
		{"v_s", true},
	} {
		codes := analyzeCodes(t, `module M {
			type record R { integer id, octetstring payload }
			type record W { integer num }
			type port P message { inout R }
			type component C { port P p }
			testcase tc() runs on C {
				var integer v_i; var W v_w; var charstring v_s;
				p.receive(R:{ id := ?, payload := decmatch integer:? }) -> value (`+tt.target+` := @decoded payload);
			}
		}`)
		if got := hasCode(codes, "decoded-redirect-type"); got != tt.want {
			t.Errorf("%s: got %v, want %v (%v)", tt.target, got, tt.want, codes)
		}
	}
}
