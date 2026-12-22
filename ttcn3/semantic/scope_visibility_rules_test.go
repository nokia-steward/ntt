package semantic

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nokia/ntt/ttcn3"
)

// A local definition is visible in its own scope unit and the ones it
// contains only (5.2, 19.2, 19.3).
func TestScopeVisibilityRules(t *testing.T) {
	cases := []struct {
		name, defs string
		want       bool
	}{
		{"constant of another function", `
			function f_a() { const integer c_a := 1; }
			function f_b() return integer { return c_a; }`, true},
		{"variable of a test case in a component", `
			type component D { var integer vc_x := v_tc; }
			testcase TC() runs on C { var integer v_tc := 1; }`, true},
		{"if header variable after the statement", `
			testcase TC() runs on C {
				var integer v_a := 0;
				if (var integer v_x := 1; v_x > 0) { v_a := v_x; }
				v_a := v_x;
			}`, true},
		{"select union header variable after the statement", `
			type union U { integer a, boolean b }
			testcase TC() runs on C {
				select union (var U v_u := { a := 1 }; v_u) { case (a) { } }
				v_u := { b := true };
			}`, true},
		{"parameter of another function", `
			function f_a(integer p_x) { }
			function f_b() return integer { return p_x; }`, true},

		{"own variable", `
			testcase TC() runs on C { var integer v_x := 1; v_x := v_x + 1; }`, false},
		{"variable of an enclosing block", `
			testcase TC() runs on C { var integer v_x := 1; if (true) { v_x := 2; } }`, false},
		{"field named like another function's variable", `
			type record R { integer v_x }
			function f_a() { var integer v_x := 1; }
			function f_b() { var R r := { v_x := 2 }; r.v_x := 3; }`, false},
		{"named parameter like another function's variable", `
			function f_a(integer v_x) { }
			function f_b() { var integer v_y := 1; f_a(v_x := v_y); }`, false},
		{"union alternative like another function's variable", `
			type union U { integer a, boolean b }
			function f_a() { var integer a := 1; }
			function f_b() { var U v_u := { a := 1 }; select union (v_u) { case (a) { } } }`, false},
		{"module constant of the name", `
			const integer c_a := 2;
			function f_a() { const integer c_a := 1; }
			function f_b() return integer { return c_a; }`, false},
	}
	for _, c := range cases {
		tree := parse(t, `module M {
			type component C {}
			`+c.defs+`
		}`)
		got := codes(NewAnalyzer(&ttcn3.DB{}).Analyze(tree))
		if has := slices.Contains(got, "local-definition-not-visible"); has != c.want {
			t.Errorf("%s: local-definition-not-visible %v, want %v (%v)", c.name, has, c.want, got)
		}
	}
}

func TestDefinitionNotImportedRejected(t *testing.T) {
	tree := parse(t, `module A {
		type component C {}
		testcase TC() runs on C {
			var MyInt v_i := 1;
		}
	}
	module B {
		type integer MyInt;
	}`)
	diags := NewAnalyzer(&ttcn3.DB{}).Analyze(tree)
	if !containsCode(diags, "definition-not-imported") {
		t.Fatalf("expected definition-not-imported, got %v", codes(diags))
	}
}

func TestDefinitionImportedAccepted(t *testing.T) {
	tree := parse(t, `module A {
		import from B { type MyInt }
		type component C {}
		testcase TC() runs on C {
			var MyInt v_i := 1;
			var B.MyInt v_j := 2;
		}
	}
	module B {
		type integer MyInt;
	}`)
	diags := NewAnalyzer(&ttcn3.DB{}).Analyze(tree)
	if containsCode(diags, "definition-not-imported") {
		t.Fatalf("unexpected definition-not-imported, got %v", codes(diags))
	}
}

func TestFieldNameOutsideTypeRejected(t *testing.T) {
	tree := parse(t, `module M {
		type record R { integer field1 }
		type component C {}
		testcase TC() runs on C {
			var R v_r := { field1 := 1 };
			var integer v_i := field1;
		}
	}`)
	diags := NewAnalyzer(&ttcn3.DB{}).Analyze(tree)
	if !containsCode(diags, "field-name-outside-type") {
		t.Fatalf("expected field-name-outside-type, got %v", codes(diags))
	}
}

func TestFieldNameInRedirectAccepted(t *testing.T) {
	tree := parse(t, `module M {
		type enumerated E { field2, other }
		type record R { integer field1[2], charstring field2, E e }
		type port P message { inout R }
		type component C { port P p }
		testcase TC() runs on C {
			var integer v_int;
			var R v_r := { field1 := { 1, 2 }, field2 := "a", e := field2 };
			p.receive(R:?) -> value (v_int := field1[1]);
		}
	}`)
	diags := NewAnalyzer(&ttcn3.DB{}).Analyze(tree)
	if containsCode(diags, "field-name-outside-type") {
		t.Fatalf("unexpected field-name-outside-type, got %v", codes(diags))
	}
}

// A definition of a module in another file is visible only through an
// import too (8.2.3.1), and a module's own definition hides a like-named
// one of a module it does not import.
func TestDefinitionOfAnotherFileNotImported(t *testing.T) {
	dir := t.TempDir()
	write := func(name, src string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	a := write("A.ttcn3", `module A {
		const integer c_a := 1;
		const integer c_x := 1;
		type integer MyInt;
	}`)
	b := write("B.ttcn3", `module B {
		import from A all;
		type component C {}
	}`)
	cases := []struct {
		name, defs string
		want       bool
	}{
		{"constant", `testcase TC() runs on C { var integer v := c_a; }`, true},
		{"type", `testcase TC() runs on C { var MyInt v := 1; }`, true},
		{"imported through another module", `
			import from B all;
			testcase TC() runs on C { var integer v := c_a; }`, true},
		{"imported", `
			import from A { const c_a }
			testcase TC() runs on C { var integer v := c_a; }`, false},
		{"own like-named definition", `
			const integer c_x := 2;
			testcase TC() runs on C { var integer v := c_x; }`, false},
		{"unknown name", `testcase TC() runs on C { var integer v := c_nowhere; }`, false},
		{"import of a module not found", `
			import from Missing all;
			testcase TC() runs on C { var integer v := c_a; }`, false},
	}
	for i, c := range cases {
		// The parser caches files by path.
		m := write(fmt.Sprintf("M%d.ttcn3", i), `module M {
			type component C {}
			`+c.defs+`
		}`)
		db := &ttcn3.DB{}
		db.Index(a, b, m)
		got := codes(NewAnalyzer(db).Analyze(ttcn3.ParseFile(m)))
		if has := slices.Contains(got, "definition-not-imported"); has != c.want {
			t.Errorf("%s: definition-not-imported %v, want %v (%v)", c.name, has, c.want, got)
		}
	}
}

// An import makes visible what it names (8.2.3), never a private definition
// (8.2.5), and the imports of a module only with `import all` and if they
// are not private, as they are by default.
func TestImportVisibility(t *testing.T) {
	dir := t.TempDir()
	write := func(name, src string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	files := []string{
		write("A.ttcn3", `module A {
			friend module F;
			group g { const integer c_g := 1; }
			const integer c_a := 1;
			const integer c_b := 2;
			private const integer c_p := 3;
			friend const integer c_f := 4;
			const integer red := 5;
			const integer vc_n := 6;
			type enumerated E { blue, green }
			type component CA { var integer v_member }
		}`),
		write("Grp.ttcn3", `module Grp {
			group h { group sub { const integer c_h := 1; } }
			group k { group sub { const integer c_k := 1; } }
		}`),
		write("Prv.ttcn3", `module Prv { import from A all; }`),
		write("Pub.ttcn3", `module Pub { public import from A all; }`),
		write("Col.ttcn3", `module Col { type enumerated RGB { red, yellow } }`),
	}
	const use = `testcase TC() runs on C { var integer v := %s; }`
	cases := []struct {
		name, module, defs string
		want               bool
	}{
		{"named", "M", `import from A { const c_a }` + fmt.Sprintf(use, "c_a"), false},
		{"not named", "M", `import from A { const c_a }` + fmt.Sprintf(use, "c_b"), true},
		{"not named, with prefix", "M", `import from A { const c_a }` + fmt.Sprintf(use, "A.c_b"), true},
		{"named, with prefix", "M", `import from A { const c_a }` + fmt.Sprintf(use, "A.c_a"), false},
		{"another kind", "M", `import from A { type all }` + fmt.Sprintf(use, "c_a"), true},
		{"excepted", "M", `import from A all except { const c_b }` + fmt.Sprintf(use, "c_b"), true},
		{"not excepted", "M", `import from A all except { const c_b }` + fmt.Sprintf(use, "c_a"), false},
		{"group", "M", `import from A { group g }` + fmt.Sprintf(use, "c_g"), false},
		{"outside the group", "M", `import from A { group g }` + fmt.Sprintf(use, "c_a"), true},
		{"excepted by one item, imported by another", "M", `import from A { group g except { const c_g }; const c_g }` + fmt.Sprintf(use, "c_g"), false},
		{"sub-group by its path", "M", `import from Grp { group h.sub }` + fmt.Sprintf(use, "c_h"), false},
		{"sub-group of another group", "M", `import from Grp { group h.sub }` + fmt.Sprintf(use, "c_k"), true},
		{"two imports", "M", `import from A { const c_a } import from A { const c_b }` + fmt.Sprintf(use, "c_b"), false},
		{"private", "M", `import from A all;` + fmt.Sprintf(use, "c_p"), true},
		{"private, imported by name", "M", `import from A { const c_p }`, true},
		{"friend definition, not a friend", "M", `import from A all;` + fmt.Sprintf(use, "c_f"), true},
		{"friend definition, a friend", "F", `import from A all;` + fmt.Sprintf(use, "c_f"), false},
		{"import all of a private import", "M", `import from Prv { import all }` + fmt.Sprintf(use, "c_a"), true},
		{"import all of a public import", "M", `import from Pub { import all }` + fmt.Sprintf(use, "c_a"), false},
		{"public import without import all", "M", `import from Pub all;` + fmt.Sprintf(use, "c_a"), true},
		{"enumerated value with its type", "M", `import from A { type E }
			testcase TC() runs on C { var E v := green; }`, false},
		{"enumerated value named like a constant not imported", "M", `
			import from A { type E } import from Col all;
			testcase TC() runs on C { var RGB v := red; }`, false},
		{"member of an imported component", "M", `import from A { type CA }
			testcase TC() runs on CA { v_member := 1; }`, false},
		{"own definition", "M", `import from A { const c_a } const integer c_b := 9;` + fmt.Sprintf(use, "c_b"), false},
		{"local definition", "M", `import from A { const c_a }
			testcase TC() runs on C { var integer c_b := 1; c_b := c_b + 1; }`, false},
		{"field name", "M", `import from A { const c_a } type record R { integer c_b }
			testcase TC() runs on C { var R r := { c_b := 1 }; r.c_b := 2; }`, false},
		{"label", "M", `import from A { const c_a }
			testcase TC() runs on C { label c_b; }`, false},
	}
	for i, c := range cases {
		m := write(fmt.Sprintf("V%d.ttcn3", i), `module `+c.module+` { type component C {} `+c.defs+` }`)
		db := &ttcn3.DB{}
		db.Index(append(slices.Clone(files), m)...)
		got := codes(NewAnalyzer(db).Analyze(ttcn3.ParseFile(m)))
		has := slices.Contains(got, "definition-not-visible") || slices.Contains(got, "definition-not-imported")
		if has != c.want {
			t.Errorf("%s: reported %v, want %v (%v)", c.name, has, c.want, got)
		}
	}
}
