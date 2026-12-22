package vm

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nokia/ntt/internal/runtime"
	"github.com/nokia/ntt/internal/t3xf"
)

// TestImportedModules runs a test case whose module imports definitions
// from modules in other files, refers to some with their module prefix and
// declares definitions named like those of the modules it imports, with the
// files given in either order.
func TestImportedModules(t *testing.T) {
	srcs := map[string]string{
		"Types.ttcn3": `module Types {
			group g_types {
				type record Msg { integer id, charstring text optional }
			}
			const integer c_x := 1;
			const Msg c_msg := { id := 7, text := "seven" };
			function f_id(Msg p_m) return integer { return p_m.id }
			function f() return integer { return 10 }
		}`,
		"Test.ttcn3": `module Test {
			import from Types all;
			const integer c_x := 2;
			function f() return integer { return 20 }
			type component C {}
			testcase tc() runs on C {
				var Msg v_m := { id := 1, text := omit };
				v_m.id := v_m.id + c_msg.id;
				if (v_m.id == 8 and c_x == 2 and f() == 20 and Types.c_x == 1 and Types.f() == 10 and
				    f_id({ id := 3, text := "x" }) == 3 and Types.f_id(c_msg) == 7) {
					setverdict(pass);
				} else {
					setverdict(fail);
				}
			}
		}`,
	}
	dir := t.TempDir()
	for name, src := range srcs {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, order := range [][]string{{"Test.ttcn3", "Types.ttcn3"}, {"Types.ttcn3", "Test.ttcn3"}} {
		var files []string
		for _, f := range order {
			files = append(files, filepath.Join(dir, f))
		}
		b, err := t3xf.CompileImage(files...)
		if err != nil {
			t.Fatalf("%v: %v", order, err)
		}
		img, err := Load(b)
		if err != nil {
			t.Fatalf("%v: %v", order, err)
		}
		m := New(img)
		if err := m.Init(); err != nil {
			t.Fatalf("%v: %v", order, err)
		}
		tc, _ := m.Names["Test.tc"].(*runtime.Function)
		if tc == nil {
			t.Fatalf("%v: no Test.tc", order)
		}
		v, err := m.RunTestcase(tc)
		if err != nil || v != runtime.VerdictPass {
			t.Errorf("%v: verdict %v, %v; want pass", order, v, err)
		}
	}
}

// TestModuleConstantsOfSeveralModules: each module's constants keep their
// own values in an image of several modules.
func TestModuleConstantsOfSeveralModules(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "A.ttcn3")
	b := filepath.Join(dir, "B.ttcn3")
	if err := os.WriteFile(a, []byte(`module A {
		const integer c_x := 3;
		type component C {}
		testcase tc() runs on C { if (c_x == 3) { setverdict(pass) } else { setverdict(fail) } }
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte(`module B { const integer c_x := 1; const integer c_y := 2; }`), 0o600); err != nil {
		t.Fatal(err)
	}
	img, err := t3xf.CompileImage(a, b)
	if err != nil {
		t.Fatal(err)
	}
	im, err := Load(img)
	if err != nil {
		t.Fatal(err)
	}
	m := New(im)
	if err := m.Init(); err != nil {
		t.Fatal(err)
	}
	if v, err := m.RunTestcase(m.Names["A.tc"].(*runtime.Function)); err != nil || v != runtime.VerdictPass {
		t.Errorf("verdict %v, %v; want pass", v, err)
	}
}

// runImage compiles files into one image and runs the test case tc of it.
func runImage(t *testing.T, tc string, files ...string) (runtime.Verdict, error) {
	t.Helper()
	b, err := t3xf.CompileImage(files...)
	if err != nil {
		return "", err
	}
	img, err := Load(b)
	if err != nil {
		t.Fatal(err)
	}
	m := New(img)
	if err := m.Init(); err != nil {
		t.Fatal(err)
	}
	fn, _ := m.Names[tc].(*runtime.Function)
	if fn == nil {
		t.Fatalf("no %s", tc)
	}
	return m.RunTestcase(fn)
}

func writeFiles(t *testing.T, srcs map[string]string) map[string]string {
	t.Helper()
	dir := t.TempDir()
	paths := map[string]string{}
	for name, src := range srcs {
		paths[name] = filepath.Join(dir, name)
		if err := os.WriteFile(paths[name], []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return paths
}

// TestModulesImportingEachOther: modules that import each other use each
// other's types, with their fields, in either order of their files.
func TestModulesImportingEachOther(t *testing.T) {
	files := writeFiles(t, map[string]string{
		"A.ttcn3": `module A {
			import from B all;
			type record ARec { integer a, BRec b optional }
			function f_a(BRec p_b) return integer { return p_b.x + 1 }
			type component C {}
			testcase tc() runs on C {
				var BRec v_b := { x := 41, s := "hi" };
				var ARec v_a := { a := 1, b := v_b };
				if (v_a.b.x == 41 and f_a({ x := 1, s := "y" }) == 2 and
				    f_b({ a := 5, b := omit }) == 5 and B.c_b.s == "bee") {
					setverdict(pass);
				} else {
					setverdict(fail);
				}
			}
		}`,
		"B.ttcn3": `module B {
			import from A all;
			type record BRec { integer x, charstring s }
			const BRec c_b := { x := 2, s := "bee" };
			function f_b(ARec p_a) return integer { return p_a.a }
		}`,
	})
	for _, order := range [][]string{{"A.ttcn3", "B.ttcn3"}, {"B.ttcn3", "A.ttcn3"}} {
		v, err := runImage(t, "A.tc", files[order[0]], files[order[1]])
		if err != nil || v != runtime.VerdictPass {
			t.Errorf("%v: verdict %v, %v; want pass", order, v, err)
		}
	}
}

// TestAddressTypeInImportCycle: the address type of a port, and a component
// type extended, of a module that imports the one using them.
func TestAddressTypeInImportCycle(t *testing.T) {
	files := writeFiles(t, map[string]string{
		"A.ttcn3": `module A {
			import from B all;
			type component CA extends CB { var integer v_a := 1 }
			function f_x(P.address p) return integer { return p.host }
			testcase tc() runs on CA {
				var P.address a := { host := 5 };
				var U u := { n := 3 };
				if (a.host == 5 and v_b == 7 and v_a == 1 and u.n == 3 and
				    f_x({ host := 9 }) == 9 and match(5, t_b)) {
					setverdict(pass);
				} else {
					setverdict(fail);
				}
			}
		}`,
		"B.ttcn3": `module B {
			import from A all;
			type record Ad { integer host }
			type port P message { address Ad; inout integer }
			type union U { charstring s, integer n }
			template integer t_b := (1..10);
			type component CB { var integer v_b := 7; port P p }
		}`,
	})
	for _, order := range [][]string{{"A.ttcn3", "B.ttcn3"}, {"B.ttcn3", "A.ttcn3"}} {
		v, err := runImage(t, "A.tc", files[order[0]], files[order[1]])
		if err != nil || v != runtime.VerdictPass {
			t.Errorf("%v: verdict %v, %v; want pass", order, v, err)
		}
	}
}

// TestSelectiveImports: an import makes visible what it names (8.2.3):
// definitions by kind and name, groups, less what it excepts, never a
// private definition, and the imports of the module only when it says so.
func TestSelectiveImports(t *testing.T) {
	lib := map[string]string{
		"L.ttcn3": `module L {
			import from Base all;
			public import from Pub all;
			group g_one {
				const integer c_g1 := 11;
				function f_g1() return integer { return 12 }
			}
			group g_two { const integer c_g2 := 21; }
			const integer c_a := 1;
			const integer c_b := 2;
			template integer t_t := 3;
			type enumerated E { e_one, e_two }
			private const integer c_priv := 4;
			function f_l() return integer { return 5 }
		}`,
		"Base.ttcn3": `module Base { const integer c_base := 100; }`,
		"Pub.ttcn3":  `module Pub { const integer c_pub := 200; }`,
	}
	cases := []struct {
		imports, cond string
		visible       bool
	}{
		{`import from L { const c_a }`, `c_a == 1`, true},
		{`import from L { const c_a }`, `c_b == 2`, false},
		{`import from L { const all }`, `c_a + c_b + c_g2 == 24`, true},
		{`import from L { const all }`, `f_l() == 5`, false},
		{`import from L all except { const c_b }`, `c_a == 1 and f_l() == 5`, true},
		{`import from L all except { const c_b }`, `c_b == 2`, false},
		{`import from L { group g_one }`, `c_g1 == 11 and f_g1() == 12`, true},
		{`import from L { group g_one }`, `c_g2 == 21`, false},
		{`import from L { group g_one except { const c_g1 } }`, `f_g1() == 12`, true},
		{`import from L { group g_one except { const c_g1 } }`, `c_g1 == 11`, false},
		{`import from L { group g_one except { const c_g1 }; const c_g1 }`, `c_g1 == 11`, true},
		{`import from L { type E }`, `e_two == e_two`, true},
		{`import from L { template all }`, `valueof(t_t) == 3`, true},
		{`import from L all`, `c_priv == 4`, false},
		{`import from L all`, `c_base == 100`, false},
		// L's import of Base is private, as imports are by default.
		{`import from L { import all }`, `c_base == 100`, false},
		{`import from L { import all }`, `c_pub == 200`, true},
		{`import from L all`, `c_pub == 200`, false},
		{`import from L { import all }`, `Pub.c_pub == 200`, true},
		{`import from L { const c_a }`, `L.c_a == 1`, true},
		{`import from L { const c_a }`, `L.c_b == 2`, false},
		{``, `L.c_a == 1`, false},
	}
	for i, c := range cases {
		srcs := map[string]string{
			fmt.Sprintf("T%d.ttcn3", i): `module T {
				` + c.imports + `
				type component C {}
				testcase tc() runs on C { if (` + c.cond + `) { setverdict(pass) } else { setverdict(fail) } }
			}`,
		}
		for k, v := range lib {
			srcs[k] = v
		}
		files := writeFiles(t, srcs)
		v, err := runImage(t, "T.tc", files["L.ttcn3"], files["Base.ttcn3"], files["Pub.ttcn3"], files[fmt.Sprintf("T%d.ttcn3", i)])
		switch {
		case c.visible && (err != nil || v != runtime.VerdictPass):
			t.Errorf("%s, %s: verdict %v, %v; want pass", c.imports, c.cond, v, err)
		case !c.visible && (err == nil || !strings.Contains(err.Error(), "undefined")):
			t.Errorf("%s, %s: %v, %v; want undefined", c.imports, c.cond, v, err)
		}
	}
}
