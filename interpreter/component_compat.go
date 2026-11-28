package interpreter

import (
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
