package semantic

import (
	"slices"
	"testing"

	"github.com/nokia/ntt/ttcn3"
)

// Subtype definitions of basic and string types, and values of them
// (6.1.2, A.1.6.1.1, B.1.4.1).
func TestSubtypeDefinitionRules(t *testing.T) {
	cases := []struct {
		name, defs, want string
	}{
		{"range on boolean", "type boolean B (false .. true);", "subtype-range-on-type"},
		{"reversed range", "type integer I (10 .. 0);", "subtype-range-reversed"},
		{"integer range up to -infinity", "type integer I (-infinity .. -infinity);", "subtype-integer-infinity"},
		{"charstring bound outside the set", "type charstring C (char(0, 0, 0, 32) .. char(0, 0, 0, 200));", "subtype-char-out-of-set"},
		{"universal bound on an empty position", "type universal charstring U (char(0, 0, 3, 112) .. char(0, 0, 3, 162));", "subtype-char-empty-position"},
		{"listed value of another type", `type integer I (1, 2, "three");`, "subtype-list-value-mismatch"},
		{"listed float in an integer type", "type integer I (1, 2.0);", "subtype-list-value-mismatch"},
		{"listed type of another root", "type bitstring B1 ('0'B); type integer I1 (0, 1); type bitstring B (B1, I1);", "subtype-list-type-mismatch"},
		{"range mixed with values", `type charstring C ("a" .. "c", "xyz");`, "subtype-char-mixed"},
		{"length on integer", "type integer I length(1);", "subtype-length-on-type"},
		{"pattern outside the parent", `type charstring S (pattern "abc*"); type S S2 (pattern "d*");`, "subtype-pattern-not-subset"},
		{"value on an empty position", "type universal charstring U (char(0, 0, 3, 112) .. char(0, 0, 3, 127)); const U c := char(0, 0, 3, 120);", "value-char-empty-position"},
		{"template length conflict", "type charstring S length(1 .. 3); template S t := ? length(5);", "template-length-conflict"},
		{"string longer than an indirect parent", `type charstring S length(1 .. 3); type S L ("a" .. "z"); type L LL; const LL c := "abcd";`, "subtype-length-violation"},

		{"integer range to infinity", "type integer I (-infinity .. 10, 20 .. infinity);", ""},
		{"float range of infinities", "type float F (-infinity .. -infinity); const F c := -infinity;", ""},
		{"charstring range in the set", `type charstring C ("a" .. "z");`, ""},
		{"universal range of assigned characters", "type universal charstring U (char(0, 0, 3, 177) .. char(0, 0, 3, 201));", ""},
		{"types and a range mixed", `type charstring C1 ("a" .. "c"); type charstring C (C1, "x" .. "z");`, ""},
		{"listed types of one root", "type integer I1 (1 .. 5); type integer I (I1, 10, 20 .. 30);", ""},
		{"pattern within the parent", `type charstring S (pattern "abc*"); type S S2 (pattern "abcd*");`, ""},
		{"template length within", "type charstring S length(1 .. 3); template S t := ? length(2);", ""},
	}
	ruleCodes := []string{"subtype-range-on-type", "subtype-range-reversed", "subtype-integer-infinity", "subtype-char-out-of-set",
		"subtype-char-empty-position", "subtype-list-value-mismatch", "subtype-list-type-mismatch", "subtype-char-mixed",
		"subtype-length-on-type", "subtype-pattern-not-subset", "value-char-empty-position", "template-length-conflict",
		"subtype-length-violation", "value-constraint-violation"}
	for _, c := range cases {
		tree := parse(t, "module M {\n"+c.defs+"\n}")
		got := codes(NewAnalyzer(&ttcn3.DB{}).Analyze(tree))
		var hit []string
		for _, code := range got {
			if slices.Contains(ruleCodes, code) {
				hit = append(hit, code)
			}
		}
		switch {
		case c.want == "" && len(hit) > 0:
			t.Errorf("%s: unexpected %v", c.name, hit)
		case c.want != "" && !slices.Contains(got, c.want):
			t.Errorf("%s: expected %s, got %v", c.name, c.want, got)
		}
	}
}
