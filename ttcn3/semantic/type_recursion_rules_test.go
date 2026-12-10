package semantic

import (
	"slices"
	"testing"

	"github.com/nokia/ntt/ttcn3"
)

// Type definitions that resolve, lengths of index notation (6.2.0), self
// in control (18) and empty redirects (A.1.6.4.1).
func TestTypeRecursionRules(t *testing.T) {
	cases := []struct {
		name, defs, want string
	}{
		{"synonym of itself", "type T2 T1; type T1 T2;", "type-synonym-cycle"},
		{"mandatory mutual recursion", "type record A { integer f1, B f2 } type record B { boolean f1, A f2 }", "mandatory-recursion"},
		{"index beyond a fixed length", "type record length(2) of integer Pair; const Pair c := { [0] := 1, [2] := 3 };", "index-beyond-length"},
		{"self in control", "type component C {} control { var C v := self; }", "self-in-control"},
		{"empty redirect", "type component C {} testcase tc() runs on C { var C c := C.create; c.done -> ; }", "redirect-empty"},

		{"rnd with an integer seed", "function f() return float { return rnd(1) }", "rnd-seed-type"},
		{"decoded field reference in a type", `type record I { integer f } with { encode "X" } type record PDU { octetstring p } type PDU.p=>I D;`, "decoded-ref-in-type"},
		{"untyped value encoded", "type record R { integer a } function f() return bitstring { return encvalue({ a := 1 }) }", "codec-operand-untyped"},
		{"pattern of a constant set at run time", `function g() return charstring { return "a" } const charstring c := g(); type charstring S (pattern "{c}*");`, "subtype-pattern-not-static"},
		{"decoded into a variable of another type", `type record R1 { integer f1 } type record R2 { charstring f2 } signature S(in octetstring p_enc) noblock;
			type port P procedure { inout S } type component C { port P p } template R1 m := ?;
			function f() runs on C { var R2 v; p.getcall(S:{decmatch m}) -> param(v := @decoded p_enc) }`, "decoded-target-type"},
		{"rnd with a float seed", "function f() return float { return rnd(1.0) }", ""},
		{"optional mutual recursion", "type record A { integer f1, B f2 optional } type record B { boolean f1, A f2 }", ""},
		{"index within a fixed length", "type record length(2) of integer Pair; const Pair c := { [0] := 1, [1] := 3 };", ""},
		{"self in a testcase", "type component C {} testcase tc() runs on C { var C v := self; }", ""},
		{"value redirect", "type component C {} testcase tc() runs on C { var C c := C.create; var verdicttype v; c.done -> value v; }", ""},
	}
	ruleCodes := []string{"type-synonym-cycle", "mandatory-recursion", "index-beyond-length", "self-in-control", "redirect-empty",
		"rnd-seed-type", "decoded-ref-in-type", "codec-operand-untyped", "subtype-pattern-not-static", "decoded-target-type"}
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
