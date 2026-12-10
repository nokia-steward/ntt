package semantic

import (
	"slices"
	"testing"

	"github.com/nokia/ntt/ttcn3"
)

// Definition forms (8.1, 8.2, 16.1, 6.2.5, 27), enumerated value lists
// (6.2.4), return values (16.1.0), literals and matching forms (6.1.1,
// 15.8, B.1.2.9, B.1.2.10, B.1.5.4, C.5).
func TestDefinitionFormRules(t *testing.T) {
	const types = `type record R { integer a, boolean b optional }
		type record Msg { integer id, octetstring o, universal charstring u, integer i }
		type integer Payload with { encode "JSON" }
		type enumerated Days { Christmas(0), Other(2 .. 365) }
		type component C {}
	`
	cases := []struct {
		name, header, defs, want string
	}{
		{"two core language strings", `language "TTCN-3:2022", "TTCN-3:2023"`, "", "module-language-twice"},
		{"group identifier twice", "", "group g { } group g { }", "group-name-not-unique"},
		{"private group", "", "private group g { }", "group-visibility"},
		{"public friend module", "", "public friend module N;", "friend-module-visibility"},
		{"external function with runs on", "", "external function fx() runs on C return integer;", "external-function-clause"},
		{"control function with an mtc clause", "", "function @control f() mtc C { }", "control-function-clause"},
		{"private module control function", "", "private function control() { }", "control-function-visibility"},
		{"friend module control function", "", "friend function control() { }", "control-function-visibility"},
		{"return clause of any", "", "external function fx() return any;", "return-open-type"},
		{"second default alternative", "", "type union U { @default integer i, @default charstring s }", "union-default-twice"},
		{"alternative of a default field's name", "", "type union U { @default R r, charstring a }", "union-effective-field-twice"},
		{"optional attribute on a type", "", `type record S { integer a optional } with { optional "implicit omit" }`, "optional-attribute-forbidden"},
		{"second optional attribute", "", `template R t := { a := 1 } with { optional "implicit omit"; optional "explicit omit" }`, "optional-attribute-twice"},
		{"encode with and without override", "", `type integer I with { encode override "A"; encode "B" }`, "encode-modifier-differs"},
		{"float enumerated value", "", "type enumerated E { e_a (1.0), e_b }", "enum-value-not-integer"},
		{"overlapping enumerated ranges", "", "type enumerated E { e_a (1 .. 5), e_b (4 .. 8) }", "enum-values-overlap"},
		{"enumerated value of rnd", "", "type enumerated E { e_a (float2int(rnd() * 10.0)), e_b }", "enum-value-not-static"},
		{"returned literal of another type", "", `function f() return integer { return "seven" }`, "return-value-type"},
		{"AnyValue returned as a value", "", "function f() return template(value) integer { return ? }", "return-matching-mechanism"},
		{"template of another type returned", "", `template charstring t := "a"; function f() return template integer { return t }`, "return-template-type"},
		{"pattern returned for an integer", "", `function f() return template integer { return pattern "a*" }`, "return-pattern-type"},
		{"literal of another type", "", `template integer t := "abc";`, "literal-type-mismatch"},
		{"record values out of order", "", `const R c := { true, 1 };`, "literal-type-mismatch"},
		{"charstring value list", "", `template charstring t := { "a", ?, "c" };`, "notation-list-for-string"},
		{"decmatch of an integer field", "", "template Msg t := { i := decmatch Payload:? };", "decmatch-field-type"},
		{"encoding format of an octetstring field", "", `template Msg t := { o := decmatch ("UTF-8") Payload:? };`, "decmatch-format-field"},
		{"unknown encoding format", "", `template Msg t := { u := decmatch ("ISO-8859-1") Payload:? };`, "decmatch-format-unknown"},
		{"whole present template *", "", "template(present) R t := *;", "present-whole-any-or-none"},
		{"empty list of an enumerated value", "", "template Days t := Other();", "enum-template-empty-list"},
		{"unresolved character set reference", "", `template charstring t := pattern "\N{c_undefined}";`, "charset-ref-unresolved"},
		{"character set reference of two characters", "", `const charstring c := "ab"; template charstring t := pattern "\N{c}";`, "charset-ref-not-one-char"},
		{"quadruple of eight numbers", "", "const universal charstring c := char(0, 0, 1, 113, 0, 0, 1, 114);", "quadruple-arity"},
		{"with reference to no field", "", `type record S { integer a } with { encode (c) "Rule" }`, "with-field-ref-unknown"},

		{"private control function another calls", "", "private function @control f() { } function control() { f() }", ""},
		{"five short identifiers", "", "const universal charstring c := char(U0171, u0171, U+0171, u+171, U00000171);", ""},
		{"core language and a package", `language "TTCN-3:2023", "TTCN-3:2018 Object-Oriented"`, "", ""},
		{"subgroups of the same name in different groups", "", "group g1 { group s { } } group g2 { group s { } }", ""},
		{"distinct enumerated ranges", "", "type enumerated E { e_a (1 .. 3), e_b (4 .. 8) }", ""},
		{"template returned as a template", "", "function f() return template integer { return ? }", ""},
		{"present template with * in a field", "", "template(present) R t := { a := 1, b := * };", ""},
		{"encoding format of a universal charstring field", "", `template Msg t := { u := decmatch ("UTF-8") Payload:? };`, ""},
		{"character set reference of one character", "", `const charstring c := "a"; template charstring t := pattern "\N{c}";`, ""},
	}
	ruleCodes := []string{"module-language-twice", "group-name-not-unique", "group-visibility", "friend-module-visibility",
		"external-function-clause", "control-function-clause", "control-function-visibility", "return-open-type", "union-default-twice", "union-effective-field-twice",
		"optional-attribute-forbidden", "optional-attribute-twice", "encode-modifier-differs", "enum-value-not-integer",
		"enum-values-overlap", "enum-value-not-static", "return-value-type", "return-matching-mechanism", "return-template-type", "return-pattern-type",
		"literal-type-mismatch", "notation-list-for-string", "decmatch-field-type", "decmatch-format-field", "decmatch-format-unknown",
		"present-whole-any-or-none", "enum-template-empty-list", "charset-ref-unresolved", "charset-ref-not-one-char",
		"quadruple-arity", "with-field-ref-unknown"}
	for _, c := range cases {
		tree := parse(t, "module M "+c.header+" {\n"+types+c.defs+"\n}")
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
