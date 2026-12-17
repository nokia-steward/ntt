package interpreter

import (
	"os"
	"strings"

	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3/syntax"
)

// componentDefinitions are the constants, variables, timers, ports and
// templates a component of type name, as module sees it, has, those of
// the types it extends too: each name and how it is declared.
func componentDefinitions(root runtime.Scope, module, name string) (map[string]string, bool) {
	defs := map[string]string{}
	found := false
	var walk func(module, name string, seen map[*syntax.BlockStmt]bool)
	walk = func(module, name string, seen map[*syntax.BlockStmt]bool) {
		body, parents, _ := resolveComponentType(root, module, name)
		if body == nil || seen[body] {
			return
		}
		found = true
		seen[body] = true
		for _, stmt := range body.Stmts {
			ds, ok := stmt.(*syntax.DeclStmt)
			if !ok {
				continue
			}
			switch d := ds.Decl.(type) {
			case *syntax.ValueDecl:
				kind := ""
				if d.KindTok != nil {
					kind = d.KindTok.String()
				}
				for _, dc := range d.Decls {
					if dc != nil && dc.Name != nil {
						defs[dc.Name.String()] = kind + " " + syntax.Name(d.Type)
					}
				}
			case *syntax.TemplateDecl:
				defs[syntax.Name(d.Name)] = "template " + syntax.Name(d.Type)
			}
		}
		for _, p := range parents.names {
			walk(parents.module, p, seen)
		}
	}
	walk(module, name, map[*syntax.BlockStmt]bool{})
	return defs, found
}

// componentCompatible reports whether the component ref is of a type
// compatible with the component type name: whether its type has every
// definition of name's (6.3.3). known is false when name is no component
// type or ref's type cannot be told.
func componentCompatible(env runtime.Scope, name string, ref *runtime.ComponentRef) (compatible, known bool) {
	if ref == nil || ref.TypeName == "" || name == "" {
		return false, false
	}
	root := runtime.RootScope(env)
	want, ok := componentDefinitions(root, moduleNameFromEnv(env), name)
	if !ok {
		return false, false
	}
	if name == ref.TypeName {
		return true, true
	}
	have, ok := componentDefinitions(root, ref.Module, ref.TypeName)
	if !ok {
		return false, false
	}
	for def, decl := range want {
		if have[def] != decl {
			return false, true
		}
	}
	return true, true
}

// portIncompatibleWith returns a port of the component type want, as
// wantModule sees it, that the component type have of haveModule lacks,
// or "" when have is mtc- or system-compatible with want, which looks at
// port definitions only (6.3.3), or either type cannot be told.
func portIncompatibleWith(root runtime.Scope, wantModule, want, haveModule, have string) string {
	if want == "" || have == "" || (want == have && wantModule == haveModule) {
		return ""
	}
	wantDefs, ok := componentDefinitions(root, wantModule, want)
	if !ok {
		return ""
	}
	haveDefs, ok := componentDefinitions(root, haveModule, have)
	if !ok {
		return ""
	}
	for name, decl := range wantDefs {
		if strings.HasPrefix(decl, "port ") && haveDefs[name] != decl {
			return name
		}
	}
	return ""
}

// interfaceClauseError is the error of calling fn, declared with an mtc
// or a system clause, in a testcase whose MTC or test system interface
// is of a component type not compatible with the clause's (6.3.3,
// 16.1.0). nil when there is none.
func interfaceClauseError(fn *runtime.Function, env runtime.Scope) runtime.Object {
	if fn.Mtc == "" && fn.System == "" {
		return nil
	}
	exec := runtime.FindTestcaseExec(env)
	if exec == nil {
		return nil
	}
	module, mtc, system := exec.InterfaceTypes()
	root := runtime.RootScope(env)
	if name := portIncompatibleWith(root, fn.Module, fn.Mtc, module, mtc); name != "" {
		return runtime.Errorf("%s %s requires an mtc of type %s; the MTC, of type %s, has no port %s (ETSI 6.3.3)", fn.Kind, fn.Name, fn.Mtc, mtc, name)
	}
	if name := portIncompatibleWith(root, fn.Module, fn.System, module, system); name != "" {
		return runtime.Errorf("%s %s requires a system of type %s; the test system interface, of type %s, has no port %s (ETSI 6.3.3)", fn.Kind, fn.Name, fn.System, system, name)
	}
	return nil
}

// senderRedirectError is the error of the sender redirect of r storing
// the sender of msg, a component, in a variable of a component type it
// is not compatible with: one whose definitions are not all the
// component's (6.3.3, 22.2.2). nil when there is none, or what the
// variable or the sender is cannot be told.
func senderRedirectError(r *syntax.RedirectExpr, msg runtime.PortMessage, env runtime.Scope) runtime.Object {
	if r == nil || r.Sender == nil || msg.Sender == nil {
		return nil
	}
	id, ok := r.Sender.(*syntax.Ident)
	if !ok {
		return nil
	}
	target := declaredTypeName(env, id.String())
	if target == "" {
		return nil
	}
	root := runtime.RootScope(env)
	want, ok := componentDefinitions(root, moduleNameFromEnv(env), target)
	if !ok {
		return nil
	}
	ref, ok := msg.Sender.(*runtime.ComponentRef)
	if !ok {
		// An address of the SUT, not a component.
		return runtime.Errorf("the sender, %s, is no component and is stored in %s of component type %s (ETSI 22.2.2)", msg.Sender.Inspect(), id.String(), target)
	}
	if ref == nil || ref.TypeName == "" || target == ref.TypeName {
		return nil
	}
	have, ok := componentDefinitions(root, ref.Module, ref.TypeName)
	if !ok {
		return nil
	}
	for name, decl := range want {
		if have[name] != decl {
			return runtime.Errorf("the sender, a component of type %s, is stored in %s of type %s, which it is not compatible with: it has no %s (ETSI 6.3.3)", ref.TypeName, id.String(), target, name)
		}
	}
	return nil
}

// createHostError is the error of the create operation n naming a host
// the component cannot be deployed on (21.3.1): every component runs on
// the local host, so any host but that one. nil when n names none.
func createHostError(n *syntax.CallExpr, env runtime.Scope) runtime.Object {
	if n.Args == nil || len(n.Args.List) < 2 || isNotUsed(n.Args.List[1]) {
		return nil
	}
	v := eval(n.Args.List[1], env)
	if runtime.IsError(v) {
		return v
	}
	s, ok := v.(*runtime.String)
	if !ok {
		return nil
	}
	host := strings.ToLower(s.String())
	switch host {
	case "", "localhost", "127.0.0.1", "::1":
		return nil
	}
	if local, err := os.Hostname(); err == nil && strings.EqualFold(local, host) {
		return nil
	}
	return runtime.Errorf("the component cannot be deployed on host %q: components run on the local host only (ETSI 21.3.1)", s.String())
}
