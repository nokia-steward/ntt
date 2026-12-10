package builtins

import (
	"testing"

	"github.com/nokia/ntt/runtime"
)

// TestRangeSkipsEmptyPositions: an unassigned character between the bounds
// of a range is no value of it (6.1.2.3, B.1.2.5 d).
func TestRangeSkipsEmptyPositions(t *testing.T) {
	r := &runtime.Range{Lower: runtime.NewUniversalString("Ρ"), Upper: runtime.NewUniversalString("Σ")}
	for s, want := range map[string]bool{
		"Ρ":  true,
		"Σ":  true,
		"΢":  false, // unassigned
		"ΡΣ": true,
	} {
		if got := matchRange(runtime.NewUniversalString(s), r); got != want {
			t.Errorf("%q in (U+03A1..U+03A3) = %v, want %v", s, got, want)
		}
	}
	ascii := &runtime.Range{Lower: runtime.NewCharstring("\x00"), Upper: runtime.NewCharstring("\x7f")}
	if !matchRange(runtime.NewCharstring("\x00a\x7f"), ascii) {
		t.Errorf("control characters are positions of the table")
	}
}

// TestAny2UnistrCanonical: the "canonical" format writes fields in
// assignment notation, an unbound one as "-" (C.1.33).
func TestAny2UnistrCanonical(t *testing.T) {
	inner := runtime.NewRecord()
	inner.Set("a", runtime.NewInt("2"))
	inner.Set("b", runtime.Undefined)
	outer := runtime.NewRecord()
	outer.Set("field1", runtime.NewInt("1"))
	outer.Set("field2", inner)
	canon := runtime.NewCharstring("canonical")
	for _, tc := range []struct {
		args []runtime.Object
		want string
	}{
		{[]runtime.Object{outer, canon}, "{ field1 := 1, field2 := { a := 2, b := - } }"},
		{[]runtime.Object{runtime.Undefined, canon}, "-"},
		{[]runtime.Object{&runtime.List{Elements: []runtime.Object{runtime.NewInt("1"), runtime.Undefined}}, canon}, "{ 1, - }"},
	} {
		if got := Any2Unistr(tc.args...).(*runtime.String).String(); got != tc.want {
			t.Errorf("any2unistr = %q, want %q", got, tc.want)
		}
	}
}

// TestPermutationMembersInitialised: what a permutation lists is
// completely initialised (15.7.3 b).
func TestPermutationMembersInitialised(t *testing.T) {
	if r := Permutation(runtime.NewInt("1"), runtime.Undefined); !runtime.IsError(r) {
		t.Errorf("permutation(1, <unbound>) = %v, want an error", r)
	}
	if r := Permutation(runtime.NewInt("1"), runtime.Any); runtime.IsError(r) {
		t.Errorf("permutation(1, ?) = %v", r)
	}
}
