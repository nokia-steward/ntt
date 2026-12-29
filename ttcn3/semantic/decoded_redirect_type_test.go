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

// The types catch is given are in the exception list of the signature
// (6.3.4); a decoded field reference `f => T` is of type T (7.3).
func TestCatchTypeAndDecodedReference(t *testing.T) {
	for _, tt := range []struct {
		stmt, code string
		want       bool
	}{
		{`p.catch(S, charstring:?);`, "catch-exception-type-not-in-list", false},
		{`p.catch(S, MyString:?);`, "catch-exception-type-not-in-list", true},
		{`var integer v := v_r.payload => I;`, "type-incompatible-value", false},
		{`var charstring v := v_r.payload => I;`, "type-incompatible-value", true},
	} {
		codes := analyzeCodes(t, `module M {
			signature S() exception (charstring);
			type port P procedure { inout S }
			type charstring MyString;
			type integer I;
			type record R { bitstring payload }
			type component C { port P p }
			testcase tc() runs on C {
				var R v_r := { payload := '01'B };
				`+tt.stmt+`
			}
		}`)
		if got := hasCode(codes, tt.code); got != tt.want {
			t.Errorf("%s: %s = %v, want %v (%v)", tt.stmt, tt.code, got, tt.want, codes)
		}
	}
}
