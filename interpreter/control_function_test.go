package interpreter_test

import (
	"testing"

	"github.com/nokia/ntt/interpreter"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3"
)

// TestModuleControlFunction: a module control function is the control
// part, its formal parameters taking their defaults (26.2), whether the
// control part runs or a testcase it executes is run alone.
func TestModuleControlFunction(t *testing.T) {
	src := `module M {
		type component C {}
		testcase TC(integer p_value) runs on C { if (p_value == 5) { setverdict(pass) } else { setverdict(fail, p_value) } }
		function control(integer p_value := 5) { execute(TC(p_value)); }
	}`
	if v, reason, err := interpreter.RunControlWith([]*ttcn3.Tree{parse(t, src)}, "M", interpreter.TestcaseOptions{}); err != nil || v != runtime.PassVerdict {
		t.Errorf("control: %s (%s) %v", v, reason, err)
	}
	if v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.TC", interpreter.TestcaseOptions{}); err != nil || v != runtime.PassVerdict {
		t.Errorf("testcase: %s (%s) %v", v, reason, err)
	}
}

// TestControlComponent: the functions a module control function with
// runs on calls, which run on its control component, see and change the
// component's variables (26.2), both when the control part runs and when
// it gives a testcase its actuals.
func TestControlComponent(t *testing.T) {
	src := `module M {
		type component C {}
		type component CtrlC { var integer vc_value := 7; }
		testcase TC(integer p_value) runs on C { if (p_value == 8) { setverdict(pass) } else { setverdict(fail, p_value) } }
		function f_increment() runs on CtrlC { vc_value := vc_value + 1; }
		function control() runs on CtrlC { f_increment(); execute(TC(vc_value)); }
	}`
	if v, reason, err := interpreter.RunControlWith([]*ttcn3.Tree{parse(t, src)}, "M", interpreter.TestcaseOptions{}); err != nil || v != runtime.PassVerdict {
		t.Errorf("control: %s (%s) %v", v, reason, err)
	}
	if v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.TC", interpreter.TestcaseOptions{}); err != nil || v != runtime.PassVerdict {
		t.Errorf("testcase: %s (%s) %v", v, reason, err)
	}
}

// TestCallControlPart: a control part, shorthand or module control
// function, is called from another module's control part as
// `M.control(...)` (8.3), and a conformance run of the called module's
// testcases goes through the caller.
func TestCallControlPart(t *testing.T) {
	src := `module M {
		import from A all;
		import from B all;
		control { A.control(); B.control(1); }
	}
	module A {
		type component C {}
		testcase TC_A() runs on C { setverdict(pass) }
		control { execute(TC_A()); }
	}
	module B {
		type component C {}
		testcase TC_B(integer p) runs on C { if (p == 1) { setverdict(pass) } else { setverdict(fail, p) } }
		function control(integer p) { execute(TC_B(p)); }
	}`
	trees := []*ttcn3.Tree{parse(t, src)}
	if v, reason, err := interpreter.RunControlWith(trees, "M", interpreter.TestcaseOptions{}); err != nil || v != runtime.PassVerdict {
		t.Errorf("control: %s (%s) %v", v, reason, err)
	}
	if got := interpreter.ControlModuleFor(trees, "B"); got != "M" {
		t.Errorf("ControlModuleFor(B) = %q, want M", got)
	}
}

// TestMapElementExpansion: an element of a map, a part of which is
// assigned, is expanded, and so is the map, unbound (6.2.15.7 a, b).
func TestMapElementExpansion(t *testing.T) {
	src := `module M {
		type record R { integer f1, integer f2 }
		type record of integer RoI;
		type map from charstring to map from charstring to integer MM;
		type map from charstring to R RM;
		type map from charstring to RoI LM;
		type component C {}
		testcase tc() runs on C {
			var MM mm; var RM rm; var LM lm;
			mm["x"]["y"] := 1;
			rm["a"].f1 := 2;
			lm["b"][1] := 3;
			if (mm["x"]["y"] == 1 and lengthof(mm) == 1 and rm["a"].f1 == 2 and not isbound(rm["a"].f2)
			    and lm["b"][1] == 3 and not isbound(lm["b"][0])) {
				setverdict(pass);
			} else {
				setverdict(fail, mm, rm, lm);
			}
		}
	}`
	v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
	if err != nil || v != runtime.PassVerdict {
		t.Errorf("%s (%s) %v", v, reason, err)
	}
}
