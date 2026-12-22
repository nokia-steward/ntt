// return_value_rules.go checks the return statements of functions (ETSI
// ES 201 873-1 clauses 16.1.0 g, h and A.1.6.8.2): a literal returned is
// a value of the return type, a template returned is of a compatible
// type, a pattern is returned for a string type only, and a
// function returning a value, or a template(value), returns no matching
// mechanism (?, *, a pattern).
package semantic

import (
	"fmt"

	"github.com/nokia/ntt/ttcn3"
	"github.com/nokia/ntt/ttcn3/syntax"
)

func (a *Analyzer) checkReturnValueRules(tree *ttcn3.Tree, mod *syntax.Module) []Diagnostic {
	if tree == nil || mod == nil {
		return nil
	}
	m := typeModel{tree: tree, db: a.db()}
	var diags []Diagnostic
	add := func(n syntax.Node, code, msg string) {
		diags = append(diags, Diagnostic{Code: code, Severity: SeverityError, Message: msg, Node: n, Span: syntax.SpanOf(n)})
	}
	syntax.Inspect(mod, func(n syntax.Node) bool {
		f, ok := n.(*syntax.FuncDecl)
		if !ok || f.Return == nil || f.Return.Type == nil || f.Body == nil || len(f.Return.ArrayDef) > 0 {
			return true
		}
		root, known := m.typeRoot(tree, f.Return.Type, 0)
		if !known || !root.primitive() {
			return true
		}
		// `return template T` has a restriction spec without a kind;
		// `return template(value) T` returns values only.
		r := f.Return.Restriction
		value := r == nil || r.Tok != nil && r.Tok.Kind() == syntax.VALUE
		syntax.Inspect(f.Body, func(n syntax.Node) bool {
			if _, ok := n.(*syntax.FuncDecl); ok {
				return false
			}
			r, ok := n.(*syntax.ReturnStmt)
			if !ok || r.Result == nil {
				return true
			}
			e := unparen(r.Result)
			if lit := literalKind(e); lit != "" && lit != "verdict" && !literalOfKind(lit, root.kind) {
				add(r.Result, "return-value-type", fmt.Sprintf("%s returns %s, no value of %s (ETSI 16.1.0 g)", f.Name, sourceText(r.Result), root.kind))
				return true
			}
			if _, ok := e.(*syntax.PatternExpr); ok && !hasLength(root.kind) {
				add(r.Result, "return-pattern-type", fmt.Sprintf("%s returns a pattern, no template of %s (ETSI 16.1.0, A.1.6.8.2)", f.Name, root.kind))
				return true
			}
			if value && isMatchingMechanism(e) {
				add(r.Result, "return-matching-mechanism", fmt.Sprintf("%s returns the matching mechanism %s, not a value of %s (ETSI 16.1.0, A.1.6.8.2)", f.Name, sourceText(r.Result), root.kind))
				return true
			}
			if id, ok := e.(*syntax.Ident); ok {
				defs := tree.LookupWithDB(id, m.db)
				if len(defs) == 1 {
					if td, ok := defs[0].Node.(*syntax.TemplateDecl); ok && td.Type != nil {
						if tr, ok := m.typeRoot(defs[0].Tree, td.Type, 0); ok && tr.primitive() && !assignable(root, tr) {
							add(r.Result, "return-template-type", fmt.Sprintf("%s returns the template %s of %s, not of %s (ETSI 16.1.0 h)", f.Name, id, tr.kind, root.kind))
						}
					}
				}
			}
			return true
		})
		return true
	})
	return diags
}
