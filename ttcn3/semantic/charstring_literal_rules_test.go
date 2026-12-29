package semantic

import "testing"

// A charstring holds the characters 0 to 127 (6.1.1); a literal with
// others is a universal charstring (6.5 f).
func TestCharstringLiteralCharacters(t *testing.T) {
	for _, tt := range []struct {
		decl string
		want bool
	}{
		{`var charstring v := "abc";`, false},
		{`var universal charstring v := "Ŵabc";`, false},
		{`var charstring v := "Ŵabc";`, true},
		{`var S v := "Ŵabc";`, true},
		{`var charstring v; v := "Ŵ";`, true},
	} {
		codes := analyzeCodes(t, `module M {
			type charstring S (pattern "?*");
			function f() { `+tt.decl+` }
		}`)
		got := hasCode(codes, "type-incompatible-value") || hasCode(codes, "type-incompatible-assignment")
		if got != tt.want {
			t.Errorf("%s: got %v, want %v (%v)", tt.decl, got, tt.want, codes)
		}
	}
}
