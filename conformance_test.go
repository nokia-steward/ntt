package main

import (
	"testing"

	"github.com/nokia/ntt/ttcn3"
)

func TestParseVerdictAnnotation(t *testing.T) {
	cases := []struct {
		src  string
		want string
	}{
		{"// @verdict pass accept, ttcn3verdict:pass", "pass"},
		{"// @verdict pass accept, ttcn3verdict:fail", "fail"},
		{"// @verdict pass accept, ttcn3verdict:inconc", "inconc"},
		{"// @verdict  pass accept", "pass"},
		{"// @verdict  pass reject", "reject"},
		{"// @verdict inconclusive", ""},
		{"// nothing here", ""},
		{`/** @verdict  pass accept, ttcn3verdict:pass */`, "pass"},
	}
	for _, tc := range cases {
		got := parseVerdictAnnotation(tc.src)
		if got != tc.want {
			t.Errorf("parseVerdictAnnotation(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}
}

// The harness runs the testcase the control part executes first, also
// through a function the control part calls.
func TestFirstTestcaseName(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{`module M { testcase a() {} testcase b() {} control { execute(b()) } }`, "M.b"},
		{`module M { testcase a() {} testcase b() {} function f() { execute(b()) } control { f(); execute(a()) } }`, "M.b"},
		{`module M { testcase a() {} testcase b() {} }`, "M.a"},
	} {
		got, ok := firstTestcaseName(ttcn3.Parse(tc.src))
		if !ok || got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.src, got, tc.want)
		}
	}
}
