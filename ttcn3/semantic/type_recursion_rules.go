// type_recursion_rules.go checks that type definitions resolve and
// values fit their fixed lengths (ETSI ES 201 873-1 clauses 6.2.0, 18,
// A.1.6.4.1):
//
//   - a type is no synonym of itself, through other synonyms (6.2.0);
//   - records and sets that need each other through mandatory fields
//     have no finite value (6.2.0); one needing itself is
//     recursive-record-field-non-optional's;
//   - index notation stays within the fixed length of a record of or set
//     of type (6.2.0);
//   - control behaviour has no self (18);
//   - a redirect `->` is followed by what it redirects (A.1.6.4.1).
package semantic

import (
	"fmt"

	"github.com/nokia/ntt/ttcn3"
	"github.com/nokia/ntt/ttcn3/syntax"
)

func (a *Analyzer) checkTypeRecursionRules(tree *ttcn3.Tree, mod *syntax.Module) []Diagnostic {
	if tree == nil || mod == nil {
		return nil
	}
	m := typeModel{tree: tree, db: a.db()}
	var diags []Diagnostic
	add := func(n syntax.Node, code, msg string) {
		diags = append(diags, Diagnostic{Code: code, Severity: SeverityError, Message: msg, Node: n, Span: syntax.SpanOf(n)})
	}
	checkSynonymCycles(mod, add)
	checkMandatoryCycles(mod, add)
	syntax.Inspect(mod, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.ValueDecl:
			if x.Type == nil {
				return true
			}
			for _, d := range x.Decls {
				if d != nil && len(d.ArrayDef) == 0 {
					if cl, ok := d.Value.(*syntax.CompositeLiteral); ok {
						m.checkIndexWithinLength(x.Type, cl, add)
					}
				}
			}
		case *syntax.TemplateDecl:
			if cl, ok := x.Value.(*syntax.CompositeLiteral); ok && x.Type != nil && x.Base == nil {
				m.checkIndexWithinLength(x.Type, cl, add)
			}
		case *syntax.ControlPart:
			checkNoSelf(x.Body, add)
		case *syntax.FuncDecl:
			if x.Modif != nil && x.Modif.String() == "@control" {
				checkNoSelf(x.Body, add)
			}
		case *syntax.RedirectExpr:
			if x.ValueTok == nil && x.ParamTok == nil && x.SenderTok == nil && x.IndexTok == nil && x.TimestampTok == nil && x.VerdictTok == nil {
				add(x, "redirect-empty", "a redirect `->` is followed by a value, parameter, sender, index or timestamp redirect (ETSI A.1.6.4.1)")
			}
		}
		return true
	})
	return diags
}

// checkSynonymCycles reports a type defined as a synonym of itself,
// through other synonyms of the module (6.2.0).
func checkSynonymCycles(mod *syntax.Module, add func(syntax.Node, string, string)) {
	of := map[string]string{}
	decl := map[string]*syntax.Field{}
	syntax.Inspect(mod, func(n syntax.Node) bool {
		d, ok := n.(*syntax.SubTypeDecl)
		if !ok || d.Field == nil || d.Field.Name == nil || d.Field.ValueConstraint != nil || d.Field.LengthConstraint != nil {
			return true
		}
		if ref, ok := d.Field.Type.(*syntax.RefSpec); ok {
			if id, ok := ref.X.(*syntax.Ident); ok {
				of[d.Field.Name.String()] = id.String()
				decl[d.Field.Name.String()] = d.Field
			}
		}
		return true
	})
	for name, f := range decl {
		seen := map[string]bool{name: true}
		for t, ok := of[name]; ok; t, ok = of[t] {
			if t == name {
				add(f.Name, "type-synonym-cycle", fmt.Sprintf("type %s is defined through itself and resolves to no type (ETSI 6.2.0)", name))
				break
			}
			if seen[t] {
				break
			}
			seen[t] = true
		}
	}
}

// checkMandatoryCycles reports a record or set type that, through the
// mandatory fields of other records and sets of the module, needs a value
// of itself (6.2.0).
func checkMandatoryCycles(mod *syntax.Module, add func(syntax.Node, string, string)) {
	structs := map[string]*syntax.StructTypeDecl{}
	syntax.Inspect(mod, func(n syntax.Node) bool {
		if d, ok := n.(*syntax.StructTypeDecl); ok && d.Name != nil && d.KindTok != nil && d.KindTok.Kind() != syntax.UNION {
			structs[d.Name.String()] = d
		}
		return true
	})
	// needs is the record and set types a value of the named one has
	// mandatory fields of, and the first such field.
	needs := func(name string) map[string]*syntax.Field {
		out := map[string]*syntax.Field{}
		for _, f := range structs[name].Fields {
			if f == nil || f.Optional != nil || len(f.ArrayDef) > 0 {
				continue
			}
			if ref, ok := f.Type.(*syntax.RefSpec); ok {
				if t := syntax.Name(ref.X); structs[t] != nil && t != name && out[t] == nil {
					out[t] = f
				}
			}
		}
		return out
	}
	for name, d := range structs {
		for t, f := range needs(name) {
			// Does t need name back?
			seen := map[string]bool{t: true}
			stack := []string{t}
			for len(stack) > 0 {
				cur := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if cur == name {
					break
				}
				for next := range needs(cur) {
					if next == name {
						add(f, "mandatory-recursion", fmt.Sprintf(
							"%s and %s need values of each other through mandatory fields: they have no finite value (ETSI 6.2.0)", d.Name, t))
						stack = nil
						break
					}
					if !seen[next] {
						seen[next] = true
						stack = append(stack, next)
					}
				}
			}
		}
	}
}

// checkIndexWithinLength reports index notation in cl beyond the fixed
// length of the record of or set of type t.
func (m typeModel) checkIndexWithinLength(t syntax.Expr, cl *syntax.CompositeLiteral, add func(syntax.Node, string, string)) {
	f, _ := m.subtypeField(m.tree, t)
	if f == nil {
		return
	}
	le := f.LengthConstraint
	if ls, ok := f.Type.(*syntax.ListSpec); ok && ls.Length != nil {
		le = ls.Length
	}
	if le == nil {
		return
	}
	spec, ok := parseLengthExpr(le, "")
	if !ok || spec.max < 0 {
		return
	}
	for _, e := range cl.List {
		if i, node, ok := indexAssignmentValue(e); ok && i >= int64(spec.max) {
			add(node, "index-beyond-length", fmt.Sprintf("index %d is beyond %s of the type %s (ETSI 6.2.0)", i, sourceText(le), f.Name))
		}
	}
}

// checkNoSelf reports self in the control behaviour body (18).
func checkNoSelf(body *syntax.BlockStmt, add func(syntax.Node, string, string)) {
	if body == nil {
		return
	}
	syntax.Inspect(body, func(n syntax.Node) bool {
		if id, ok := n.(*syntax.Ident); ok && id.Tok != nil && id.String() == "self" {
			add(id, "self-in-control", "control behaviour runs on no component: it has no self (ETSI 18)")
		}
		return true
	})
}
