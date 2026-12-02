package semantic

import (
	"slices"
	"testing"

	"github.com/nokia/ntt/ttcn3"
)

// Port type definitions (6.2.9, 14) and procedure-based operations (22.3).
func TestProcedureOperationForms(t *testing.T) {
	const decls = `signature S(in integer p_in, out integer p_out) return integer exception (integer);
		signature N(in integer p_x) noblock;
		type port P procedure { inout S, N }
		type port Q procedure { in S }
		type component C { port P p; port Q q }
	`
	cases := []struct {
		name, defs, want string
	}{
		{"second address type", "type port M message { inout integer; address charstring; address integer }", "port-type-address-twice"},
		{"second map parameter list", "type port M message { inout integer; map param (in integer a); map param (in integer b) }", "port-type-param-list-twice"},
		{"template map parameter", "type port M message { inout integer; map param (template integer a) }", "port-type-param-not-value"},
		{"procedure port lists a type", "type port M procedure { inout integer }", "procedure-port-lists-type"},
		{"procedure port lists no signature", "type port M procedure { inout S, S_undefined }", "procedure-port-unknown-signature"},
		{"timeout caught outside a call", "function f() runs on C { alt { [] p.catch(timeout) {} } }", "catch-timeout-outside-call"},
		{"timeout caught with a redirect", "function f() runs on C { var C v; p.call(S:{1, -}, 1.0) { [] p.catch(timeout) -> sender v {} } }", "catch-timeout-criteria"},
		{"any exception with a value", "function f() runs on C { var integer v; p.catch -> value v }", "catch-any-value"},
		{"exception of no listed type", `function f() runs on C { p.catch(S, charstring:"x") }`, "catch-exception-type"},
		{"signature in no out list", "function f() runs on C { q.catch(S, integer:?) }", "catch-signature-not-out"},
		{"exception into a variable of another type", "function f() runs on C { var charstring v; p.catch(S, integer:?) -> value v }", "catch-value-redirect-type"},
		{"redirect of no parameter", "function f() runs on C { var integer v; p.getcall(N:{?}) -> param(v := p_y) }", "param-redirect-unknown"},
		{"parameter into a variable of another type", "function f() runs on C { var charstring v; p.getcall(N:{?}) -> param(v) }", "param-redirect-type"},
		{"reply without its value", "function f() runs on C { p.reply(S:{-, 1}) }", "reply-without-value"},
		{"reply value without a return type", "function f() runs on C { p.reply(N:{1} value 5) }", "reply-value-without-return"},
		{"reply value of another type", `function f() runs on C { p.reply(S:{-, 1} value "five") }`, "reply-value-type"},
		{"reply value not specific", "function f() runs on C { p.reply(S:{-, 1} value ?) }", "reply-value-not-specific"},
		{"reply of too few parameters", "function f() runs on C { p.reply(S:{1} value 2) }", "reply-missing-parameters"},

		{"timeout caught in a call", "function f() runs on C { p.call(S:{1, -}, 1.0) { [] p.catch(timeout) {} } }", ""},
		{"listed exception", "function f() runs on C { var integer v; p.catch(S, integer:?) -> value v }", ""},
		{"parameter redirect", "function f() runs on C { var integer v; p.getcall(N:{?}) -> param(v) }", ""},
		{"named parameter redirect", "function f() runs on C { var integer v; p.getcall(N:{?}) -> param(v := p_x) }", ""},
		{"reply with its value", "function f() runs on C { p.reply(S:{-, 1} value 5) }", ""},
	}
	ruleCodes := []string{"port-type-address-twice", "port-type-param-list-twice", "port-type-param-not-value", "procedure-port-lists-type",
		"procedure-port-unknown-signature", "catch-timeout-outside-call", "catch-timeout-criteria", "catch-any-value", "catch-exception-type",
		"catch-signature-not-out", "catch-value-redirect-type", "param-redirect-unknown", "param-redirect-type", "reply-without-value",
		"reply-value-without-return", "reply-value-type", "reply-value-not-specific", "reply-missing-parameters"}
	for _, c := range cases {
		tree := parse(t, "module M {\n"+decls+c.defs+"\n}")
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
