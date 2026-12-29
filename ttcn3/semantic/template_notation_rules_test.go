package semantic

import (
	"slices"
	"testing"

	"github.com/nokia/ntt/ttcn3"
)

// Assignment notation (6.2, A.1.6.1.3), template forms (B.1.2.5, B.1.4.1,
// 15.11) and the members of superset, subset and permutation (B.1.2.6,
// B.1.2.7, B.1.3.3).
func TestTemplateNotationRules(t *testing.T) {
	const types = `type record R { integer a, charstring b optional }
		type union U { integer i, charstring s }
		type record of integer RoI;
		type record of charstring RoCS;
		type set of integer SoI;
		type enumerated E { e_a(1, 2 .. 5), e_b }
		signature S(in integer p_a);
	`
	cases := []struct {
		name, defs, want string
	}{
		{"unknown record field", "const R c := { a := 1, c := 2 };", "notation-unknown-field"},
		{"type name as a record field", "const R c := { integer := 1 };", "notation-unknown-field"},
		{"unknown union alternative", "const U c := { x := 1 };", "notation-unknown-field"},
		{"union as a value list", "template U t := { 1 };", "notation-union-value-list"},
		{"unknown signature parameter", "template S t := { p_b := 1 };", "notation-unknown-parameter"},
		{"anytype as a field", "const anytype c := { anytype := { integer := 1 } };", "notation-anytype-field"},
		{"float index", "const RoI c := { [1.0] := 1 };", "notation-index-not-integer"},
		{"boolean range", "template boolean t := (false .. true);", "range-bounds-type"},
		{"long character bound", `template charstring t := ("ab" .. "cd");`, "range-bound-length"},
		{"float length", `template charstring t := "a" & ? length(1.0) & "b";`, "length-not-integer"},
		{"complement in a concatenation", "template bitstring t := '0'B & complement('1'B) & '1'B;", "concat-operand-mechanism"},
		{"enumerated value without a value list", "template E t := e_b(?);", "enum-template-no-value-list"},
		{"enumerated value list of charstrings", `template E t := e_a("x");`, "enum-template-not-integer"},
		{"superset member of another type", `template SoI t := superset (1, "two");`, "set-member-type"},
		{"omit in a subset", "template SoI t := subset (1, omit);", "set-member-mechanism"},
		{"length on a subset member", "template SoI t := subset (1, ? length(1));", "set-member-mechanism"},
		{"all from of another element type", `template RoCS m := { "a" }; template SoI t := superset (all from m);`, "all-from-element-type"},
		{"all from AnyValue", "template RoI m := ?; template RoI t := { permutation(0, all from m) };", "all-from-whole-mechanism"},
		{"permutation member with omit", "template integer m := (1, omit); template RoI t := { permutation(m, 2) };", "set-member-not-present"},
		{"template(omit) parameter in a superset", "function f(template(omit) integer p) return template SoI { return superset (1, p) }", "set-member-not-present"},

		{"known fields", `const R c := { a := 1, b := "x" };`, ""},
		{"union alternative", `const U c := { s := "x" };`, ""},
		{"index notation", "const RoI c := { [0] := 1, [2] := 3 };", ""},
		{"anytype field", "const anytype c := { integer := 1 };", ""},
		{"integer range", "template integer t := (1 .. 5);", ""},
		{"character range", `template charstring t := ("a" .. "f") length(3);`, ""},
		{"length on AnyValue in a concatenation", `template charstring t := "ab" & ? length(4);`, ""},
		{"enumerated value list of integers", "template E t := e_a((1 .. 3));", ""},
		{"superset of integers", "template SoI m := { 1, 2 }; template SoI t := superset (1, all from m);", ""},
		{"permutation with *", "template RoI t := { permutation(1, *) };", ""},
	}
	ruleCodes := []string{"notation-unknown-field", "notation-union-value-list", "notation-unknown-parameter", "notation-anytype-field",
		"notation-index-not-integer", "range-bounds-type", "range-bound-length", "length-not-integer", "concat-operand-mechanism",
		"enum-template-no-value-list", "enum-template-not-integer", "set-member-type", "set-member-mechanism",
		"all-from-element-type", "all-from-whole-mechanism", "set-member-not-present"}
	for _, c := range cases {
		tree := parse(t, "module M {\n"+types+c.defs+"\n}")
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
