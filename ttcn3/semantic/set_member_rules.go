// set_member_rules.go checks the members of superset, subset and
// permutation templates (ETSI ES 201 873-1 clauses B.1.2.6, B.1.2.7,
// B.1.3.3):
//
//   - a literal member is a value of the element type of the set of or
//     record of type (B.1.2.6 b, B.1.2.7 b, B.1.3.3 a);
//   - the template of an all from clause has elements of a type
//     compatible with the element type (B.1.2.6 c, B.1.2.7 c, B.1.3.3 b)
//     and is a specific value or a combined template, not a matching
//     mechanism as a whole (B.1.2.6 d, B.1.2.7 d, B.1.3.3 c);
//   - a member of a superset or subset is not omit, AnyValueOrNone,
//     superset or subset, and has no length restriction or ifpresent
//     (B.1.2.6 e, B.1.2.7 e);
//   - a member obeys the present template restriction: it is no
//     template(omit) parameter and no template list holding omit
//     (B.1.2.6 g, B.1.2.7 g, B.1.3.3 e).
package semantic

import (
	"fmt"

	"github.com/nokia/ntt/ttcn3"
	"github.com/nokia/ntt/ttcn3/syntax"
)

func (a *Analyzer) checkSetMemberRules(tree *ttcn3.Tree, mod *syntax.Module) []Diagnostic {
	if tree == nil || mod == nil {
		return nil
	}
	m := typeModel{tree: tree, db: a.db()}
	var diags []Diagnostic
	add := func(n syntax.Node, code, msg string) {
		diags = append(diags, Diagnostic{Code: code, Severity: SeverityError, Message: msg, Node: n, Span: syntax.SpanOf(n)})
	}
	var params map[string]bool // template(omit) parameters in scope
	syntax.Inspect(mod, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.TemplateDecl:
			params = omitParams(x.Params)
			if x.Base == nil {
				m.checkSetTemplate(x.Type, x.Value, params, add)
			}
		case *syntax.FuncDecl:
			params = omitParams(x.Params)
			if x.Return == nil || x.Return.Type == nil || x.Body == nil {
				return true
			}
			syntax.Inspect(x.Body, func(n syntax.Node) bool {
				if r, ok := n.(*syntax.ReturnStmt); ok && r.Result != nil {
					m.checkSetTemplate(x.Return.Type, r.Result, params, add)
				}
				return true
			})
		case *syntax.ValueDecl:
			if x.TemplateRestriction == nil {
				return true
			}
			for _, d := range x.Decls {
				if d != nil && len(d.ArrayDef) == 0 {
					m.checkSetTemplate(x.Type, d.Value, params, add)
				}
			}
		}
		return true
	})
	return diags
}

// omitParams are the template(omit) parameters of pars.
func omitParams(pars *syntax.FormalPars) map[string]bool {
	out := map[string]bool{}
	if pars == nil {
		return out
	}
	for _, p := range pars.List {
		if p != nil && p.Name != nil && p.TemplateRestriction != nil && p.TemplateRestriction.Tok != nil &&
			p.TemplateRestriction.Tok.Kind() == syntax.OMIT {
			out[p.Name.String()] = true
		}
	}
	return out
}

// checkSetTemplate checks the superset, subset or permutation templates
// in v, a template of the type t.
func (m typeModel) checkSetTemplate(t, v syntax.Expr, params map[string]bool, add func(syntax.Node, string, string)) {
	if t == nil || v == nil {
		return
	}
	elem, known := m.elemRootOfType(m.tree, t)
	switch x := unparen(v).(type) {
	case *syntax.CallExpr:
		switch kind := syntax.Name(x.Fun); kind {
		case "superset", "subset":
			m.checkSetMembers(kind, x, elem, known, params, add)
		}
	case *syntax.CompositeLiteral:
		for _, e := range x.List {
			if c, ok := e.(*syntax.CallExpr); ok && syntax.Name(c.Fun) == "permutation" {
				m.checkSetMembers("permutation", c, elem, known, params, add)
			}
		}
	}
}

func (m typeModel) checkSetMembers(kind string, call *syntax.CallExpr, elem rootType, known bool, params map[string]bool, add func(syntax.Node, string, string)) {
	if call.Args == nil {
		return
	}
	clause := map[string]string{"superset": "B.1.2.6", "subset": "B.1.2.7", "permutation": "B.1.3.3"}[kind]
	for _, a := range call.Args.List {
		if fe, ok := a.(*syntax.FromExpr); ok {
			m.checkAllFromMember(kind, clause, fe, elem, known, add)
			continue
		}
		e := unparen(a)
		if kind != "permutation" {
			if what := forbiddenSetMember(e); what != "" {
				add(a, "set-member-mechanism", fmt.Sprintf("%s: a member of %s is not %s (ETSI %s e)", sourceText(a), kind, what, clause))
				continue
			}
		}
		if lit := literalKind(e); lit != "" && known && elem.primitive() && !literalOfKind(lit, elem.kind) {
			add(a, "set-member-type", fmt.Sprintf("%s: a member of %s is a value of %s (ETSI %s)", sourceText(a), kind, elem.kind, clause))
			continue
		}
		if m.notPresent(e, params) {
			add(a, "set-member-not-present", fmt.Sprintf(
				"%s: a member of %s obeys the present template restriction (ETSI %s, 15.8)", sourceText(a), kind, clause))
		}
	}
}

// checkAllFromMember checks the template of an all from clause in a
// superset, subset or permutation of elements of the root elem.
func (m typeModel) checkAllFromMember(kind, clause string, fe *syntax.FromExpr, elem rootType, known bool, add func(syntax.Node, string, string)) {
	if fe.KindTok == nil || fe.KindTok.String() != "all" {
		return
	}
	id, ok := fe.X.(*syntax.Ident)
	if !ok {
		return
	}
	defs := m.tree.LookupWithDB(id, m.db)
	if len(defs) != 1 {
		return
	}
	td, ok := defs[0].Node.(*syntax.TemplateDecl)
	if !ok || td.Params != nil && len(td.Params.List) > 0 || td.Value == nil {
		return
	}
	if lit, ok := unparen(td.Value).(*syntax.ValueLiteral); ok && lit.Tok != nil && (lit.Tok.Kind() == syntax.ANY || lit.Tok.Kind() == syntax.MUL) {
		add(fe, "all-from-whole-mechanism", fmt.Sprintf(
			"all from %s: %s is a matching mechanism, not a specific value or a combined template (ETSI %s)", id, sourceText(td.Value), clause))
		return
	}
	if !known || !elem.primitive() || td.Type == nil {
		return
	}
	if src, ok := m.elemRootOfType(defs[0].Tree, td.Type); ok && src.primitive() && !assignable(elem, src) {
		add(fe, "all-from-element-type", fmt.Sprintf(
			"all from %s: elements of %s are not compatible with %s, the elements of the %s (ETSI %s)", id, src.kind, elem.kind, kind, clause))
	}
}

// forbiddenSetMember names what e is when it is a matching mechanism or
// attribute a member of a superset or subset is not, or "".
func forbiddenSetMember(e syntax.Expr) string {
	switch x := e.(type) {
	case *syntax.ValueLiteral:
		if x.Tok == nil {
			return ""
		}
		switch x.Tok.Kind() {
		case syntax.OMIT:
			return "omit"
		case syntax.MUL:
			return "AnyValueOrNone"
		}
	case *syntax.Ident:
		if x.Tok != nil && x.String() == "omit" {
			return "omit"
		}
	case *syntax.CallExpr:
		switch syntax.Name(x.Fun) {
		case "superset", "subset":
			return syntax.Name(x.Fun)
		}
	case *syntax.LengthExpr:
		return "length restricted"
	case *syntax.UnaryExpr:
		if x.Op != nil && x.Op.Kind() == syntax.IFPRESENT {
			return "ifpresent"
		}
	case *syntax.PostExpr:
		if x.Op != nil && x.Op.Kind() == syntax.IFPRESENT {
			return "ifpresent"
		}
	}
	return ""
}

// literalOfKind reports whether a literal of the kind lit is a value of
// the root kind.
func literalOfKind(lit, kind string) bool {
	switch {
	case lit == kind:
		return true
	case lit == "charstring" && isCharKind(kind):
		return true
	case lit == "verdict" && kind == "verdicttype":
		return true
	case lit == "integer" && kind == "float":
		return true
	}
	return false
}

// notPresent reports whether the member e does not obey the present
// template restriction: it is a template(omit) parameter, or a template
// definition whose body is a template list holding omit.
func (m typeModel) notPresent(e syntax.Expr, params map[string]bool) bool {
	id, ok := e.(*syntax.Ident)
	if !ok || id.Tok == nil {
		return false
	}
	if params[id.String()] {
		return true
	}
	body := m.templateBody(id)
	p, ok := unparen(body).(*syntax.ParenExpr)
	if !ok {
		if p2, ok2 := body.(*syntax.ParenExpr); ok2 {
			p = p2
		} else {
			return false
		}
	}
	for _, x := range p.List {
		if forbiddenSetMember(unparen(x)) == "omit" {
			return true
		}
	}
	return false
}
