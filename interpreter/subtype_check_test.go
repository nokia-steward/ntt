package interpreter_test

import (
	"testing"

	"github.com/nokia/ntt/interpreter"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3"
)

// TestSubtypeCheck: storing in a definition of a subtype a value its list,
// range, pattern or length subtyping does not allow is an error (6.1.2,
// 6.2.13); an element assigned past a length restriction too (15.6.3).
func TestSubtypeCheck(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want runtime.Verdict
	}{
		"range and length":   {`var charstring s := "ab"; var Lower v := "abc"; v := s`, runtime.ErrorVerdict},
		"in range":           {`var Lower v := "abc"; v := "xyz"`, runtime.PassVerdict},
		"list of types":      {`var Mixed v := 3; v := 25; v := 7`, runtime.ErrorVerdict},
		"listed":             {`var Mixed v := 3; v := 10; v := 25`, runtime.PassVerdict},
		"record list":        {`var RS v := { f1 := 1, f2 := "a" }; v.f1 := 6`, runtime.ErrorVerdict},
		"named fields":       {`var RS v := { f1 := 3, f2 := "x" }`, runtime.PassVerdict},
		"length of":          {`var RoI v := {}; var RoI3 w; v := {1, 2, 3, 4}; w := v`, runtime.ErrorVerdict},
		"built element-wise": {`var RoI3 w; w[0] := 1; w[1] := 2`, runtime.PassVerdict},
		"template element":   {`var template RoI3 t := ?; t[5] := 1`, runtime.ErrorVerdict},
	} {
		src := `module M {
			type charstring Lower ("a" .. "z") length (3 .. 9);
			type integer Small (1 .. 5);
			type integer Mixed (Small, 10, 20 .. 30);
			type record R { integer f1, charstring f2 }
			type R RS ({ f1 := 1, f2 := "a" }, { f1 := (2 .. 5) });
			type record of integer RoI;
			type record length (1 .. 3) of integer RoI3;
			type component C {}
			testcase tc() runs on C { ` + tc.body + `; setverdict(pass) }
		}`
		v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
		if err != nil || v != tc.want {
			t.Errorf("%s: %s (%s) %v, want %s", name, v, reason, err, tc.want)
		}
	}
}
