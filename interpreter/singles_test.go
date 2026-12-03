package interpreter_test

import (
	"testing"

	"github.com/nokia/ntt/interpreter"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3"
)

// TestSmallRuntimeRules: select union of an uninitialised union (19.3.2),
// a send to a component the port is not connected to (22.1.3) and
// istemplatekind of an uninitialised variable (C.3.5) are errors; a
// character may be beyond Unicode's range (C.1.12); (all from t) is a
// template list (B.1.2.1).
func TestSmallRuntimeRules(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want runtime.Verdict
	}{
		"select union of an unbound union": {`var U u; select union (u) { case (i) {} case else {} } setverdict(pass)`, runtime.ErrorVerdict},
		"send to an unconnected component": {`var C a := C.create, b := C.create; connect(mtc:p, a:p);
			p.send(1) to b; setverdict(pass)`, runtime.ErrorVerdict},
		"istemplatekind of an unbound variable": {`var template integer t; log(istemplatekind(t, "value")); setverdict(pass)`, runtime.ErrorVerdict},
		"character beyond Unicode": {`var universal charstring s := char(127, 255, 255, 255);
			if (unichar2int(s) == 2147483647) { setverdict(pass) } else { setverdict(fail, unichar2int(s)) }`, runtime.PassVerdict},
		"template list of all from": {`template RoI t := { 20, 21 };
			if (match(0, (all from t)) or not match(21, (all from t))) { setverdict(fail) } else { setverdict(pass) }`, runtime.PassVerdict},
	} {
		src := `module M {
			type union U { integer i, charstring s }
			type record of integer RoI;
			type port P message { inout integer }
			type component C { port P p }
			testcase tc() runs on C { ` + tc.body + ` }
		}`
		v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
		if err != nil || v != tc.want {
			t.Errorf("%s: %s (%s) %v, want %s", name, v, reason, err, tc.want)
		}
	}
}

// TestOrderNamesAndRnd: the left hand side of an assignment is evaluated
// before its right (19.1.1); execute() passes actuals in assignment
// notation to the formals they name (5.4.2); rnd() is the number of the
// last one generated as seed, and a seed that is no number is an error
// (C.6.1).
func TestOrderNamesAndRnd(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want runtime.Verdict
	}{
		"assignment order": {`var RoI l := { 0 }; l[fl()] := fr();
			if (vs == "LR" and l == { 1 }) { setverdict(pass) } else { setverdict(fail, vs) }`, runtime.PassVerdict},
		"rnd of the last": {`var float a := rnd(0.5); var float b := rnd(); var float c := rnd(a);
			if (b == c and rnd(0.5) == a) { setverdict(pass) } else { setverdict(fail) }`, runtime.PassVerdict},
		"rnd of infinity": {`log(rnd(infinity)); setverdict(pass)`, runtime.ErrorVerdict},
	} {
		src := `module M {
			type record of integer RoI;
			type component C { var charstring vs := "" }
			function fl() runs on C return integer { vs := vs & "L"; return 0 }
			function fr() runs on C return integer { vs := vs & "R"; return 1 }
			testcase tc() runs on C { ` + tc.body + ` }
		}`
		v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
		if err != nil || v != tc.want {
			t.Errorf("%s: %s (%s) %v, want %s", name, v, reason, err, tc.want)
		}
	}
	src := `module M {
		type component C {}
		testcase tc(integer p_a, integer p_b := 7) runs on C {
			if (p_a == 5 and p_b == 7) { setverdict(pass) } else { setverdict(fail, p_a, p_b) }
		}
		control { execute(tc(p_a := 5)) }
	}`
	v, reason, err := interpreter.RunControlWith([]*ttcn3.Tree{parse(t, src)}, "M", interpreter.TestcaseOptions{})
	if err != nil || v != runtime.PassVerdict {
		t.Errorf("named actuals: %s (%s) %v", v, reason, err)
	}
}

// TestComponentLifetimes: a call whose behaviour is stopped ends with an
// error without a catch (stop) clause (21.3.10); `all component.running`
// does not ask a PTC another component stopped (21.3.6); a timer a
// component variable refers to outlives the function declaring it (12).
func TestComponentLifetimes(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want runtime.Verdict
	}{
		"call stopped": {`var C c := C.create; setverdict(pass); c.call(f_stop()); setverdict(fail)`, runtime.ErrorVerdict},
		"running without a stopped PTC": {`var C a := C.create, b := C.create;
			a.start(f_wait()); b.start(f_wait()); b.stop;
			if (all component.running) { setverdict(pass) } else { setverdict(fail) }`, runtime.PassVerdict},
		"timer kept by a component variable": {`f_timer();
			if (vc_t.running) { setverdict(pass) } else { setverdict(fail) }`, runtime.PassVerdict},
	} {
		src := `module M {
			type component C { var timer vc_t := null }
			function f_stop() runs on C { self.stop }
			function f_wait() runs on C { timer T := 5.0; T.start; T.timeout }
			function f_timer() runs on C { timer T := 1.0; T.start; vc_t := T }
			testcase tc() runs on C { ` + tc.body + ` }
		}`
		v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc",
			interpreter.TestcaseOptions{DeterministicClock: true, DeterministicScheduler: true})
		if err != nil || v != tc.want {
			t.Errorf("%s: %s (%s) %v, want %s", name, v, reason, err, tc.want)
		}
	}
}

// TestPredefinedEdges: decoding nothing, or with a format decvalue_unichar
// does not take, is an error (7.3); any2unistr's canonical form of an
// unbound value is "-" (C.1.33); sizeof of a template list of records is
// the number its members give (C.2.2); a template list has no substring
// (C.4.2).
func TestPredefinedEdges(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want runtime.Verdict
	}{
		"decoding nothing": {`var bitstring b := ''B; var R r := b => R; setverdict(pass)`, runtime.ErrorVerdict},
		"decoding format":  {`var universal charstring u := "x"; var charstring f := "UTF-9"; var R r := u => (R, f); setverdict(pass)`, runtime.ErrorVerdict},
		"canonical unbound": {`var template integer t;
			if (any2unistr(t, "canonical") == "-") { setverdict(pass) } else { setverdict(fail) }`, runtime.PassVerdict},
		"sizeof of a template list": {`template R t := ({ f1 := 1, f2 := omit }, { f1 := 2, f2 := omit });
			if (sizeof(t) == 1) { setverdict(pass) } else { setverdict(fail, sizeof(t)) }`, runtime.PassVerdict},
		"substr of a template list": {`template charstring t := ("ab", "cd"); log(substr(t, 0, 1)); setverdict(pass)`, runtime.ErrorVerdict},
	} {
		src := `module M {
			type record R { integer f1, integer f2 optional }
			type component C {}
			testcase tc() runs on C { ` + tc.body + ` }
		}`
		v, reason, err := interpreter.RunTestcaseWith([]*ttcn3.Tree{parse(t, src)}, "M.tc", interpreter.TestcaseOptions{})
		if err != nil || v != tc.want {
			t.Errorf("%s: %s (%s) %v, want %s", name, v, reason, err, tc.want)
		}
	}
}
