package vm

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nokia/ntt/internal/t3xf"
	"github.com/nokia/ntt/internal/runtime"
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
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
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
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte(`module B { const integer c_x := 1; const integer c_y := 2; }`), 0o644); err != nil {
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
