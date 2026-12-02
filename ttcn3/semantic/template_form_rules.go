// template_form_rules.go checks the form of matching mechanisms in
// template bodies (ETSI ES 201 873-1 clauses B.1.2.5, B.1.4.1, 15.11,
// A.1.6.1.3):
//
//   - the bounds of a value range are integers, floats, or characters of
//     a charstring or universal charstring, one each, none an empty
//     position of the code table (B.1.2.5);
//   - a length restriction is an integer (B.1.4.1);
//   - a complemented list, a template list or a value range is no operand
//     of a concatenation (15.11, A.1.6.1.3);
//   - a template of an enumerated value with arguments names a value with
//     an associated value list, and gives it integer templates: integers
//     and integer ranges (A.1.6.1.3).
package semantic

import (
	"fmt"

	"github.com/nokia/ntt/ttcn3"
	"github.com/nokia/ntt/ttcn3/syntax"
)

func (a *Analyzer) checkTemplateFormRules(tree *ttcn3.Tree, mod *syntax.Module) []Diagnostic {
	if tree == nil || mod == nil {
		return nil
	}
	m := typeModel{tree: tree, db: a.db()}
	var diags []Diagnostic
	add := func(n syntax.Node, code, msg string) {
		diags = append(diags, Diagnostic{Code: code, Severity: SeverityError, Message: msg, Node: n, Span: syntax.SpanOf(n)})
	}
	check := func(t, v syntax.Expr) {
		if t == nil || v == nil {
			return
		}
		root, known := m.typeRoot(tree, t, 0)
		if !known {
			return
		}
		m.checkTemplateForm(root, v, add)
	}
	syntax.Inspect(mod, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.TemplateDecl:
			if x.Base == nil {
				check(x.Type, x.Value)
			}
		case *syntax.ValueDecl:
			if x.TemplateRestriction == nil {
				return true
			}
			for _, d := range x.Decls {
				if d != nil && len(d.ArrayDef) == 0 {
					check(x.Type, d.Value)
				}
			}
		case *syntax.LengthExpr:
			if x.Size != nil {
				for _, e := range x.Size.List {
					m.checkLengthBound(e, add)
				}
			}
		}
		return true
	})
	return diags
}

// checkTemplateForm checks the template body v of the root type root.
func (m typeModel) checkTemplateForm(root rootType, v syntax.Expr, add func(syntax.Node, string, string)) {
	switch x := unparen(v).(type) {
	case *syntax.BinaryExpr:
		switch {
		case x.Op == nil:
		case x.Op.Kind() == syntax.RANGE:
			checkRangeBounds(root.kind, x, add)
		case x.Op.Kind() == syntax.CONCAT:
			for _, op := range concatOperands(x) {
				if what := notConcatenable(op); what != "" {
					add(op, "concat-operand-mechanism", fmt.Sprintf(
						"%s, %s, is no operand of a concatenation (ETSI 15.11, A.1.6.1.3)", sourceText(op), what))
				}
			}
		}
	case *syntax.CallExpr:
		if root.kind == "enumerated" {
			m.checkEnumTemplate(root, x, add)
		}
	}
}

// checkRangeBounds reports the bounds of the value range b no template of
// the root kind has.
func checkRangeBounds(kind string, b *syntax.BinaryExpr, add func(syntax.Node, string, string)) {
	switch kind {
	case "integer", "float":
		return
	case "charstring", "universal charstring":
	default:
		add(b, "range-bounds-type", fmt.Sprintf(
			"%s: the bounds of a value range are integers, floats or characters, not of %s (ETSI B.1.2.5)", sourceText(b), kind))
		return
	}
	for _, e := range []syntax.Expr{b.X, b.Y} {
		bound, _ := stripExcl(e)
		if lit, ok := unparen(bound).(*syntax.ValueLiteral); ok && lit.Tok != nil && lit.Tok.Kind() == syntax.STRING {
			if s, err := syntax.Unquote(lit.Tok.String()); err == nil && len([]rune(s)) != 1 {
				add(bound, "range-bound-length", fmt.Sprintf(
					"%s: a bound of a character range is one character (ETSI B.1.2.5)", sourceText(bound)))
				continue
			}
		}
		if r, ok := charBound(bound); ok && kind == "universal charstring" && emptyCodePosition(r) {
			add(bound, "range-bound-empty-position", fmt.Sprintf(
				"%s is an empty position of the code table (ETSI B.1.2.5 c)", sourceText(bound)))
		}
	}
}

// checkLengthBound reports a length that is no integer.
func (m typeModel) checkLengthBound(e syntax.Expr, add func(syntax.Node, string, string)) {
	bounds := []syntax.Expr{e}
	if b, ok := e.(*syntax.BinaryExpr); ok && b.Op != nil && b.Op.Kind() == syntax.RANGE {
		bounds = []syntax.Expr{b.X, b.Y}
	}
	for _, x := range bounds {
		if k := literalKind(unparen(x)); k != "" && k != "integer" {
			add(x, "length-not-integer", fmt.Sprintf("the length %s is no integer (ETSI B.1.4.1, A.1.6.1.3)", sourceText(x)))
		}
	}
}

// notConcatenable names the matching mechanism e is when it is one a
// concatenation does not take, or "".
func notConcatenable(e syntax.Expr) string {
	switch x := e.(type) {
	case *syntax.CallExpr:
		if syntax.Name(x.Fun) == "complement" {
			return "a complemented list"
		}
	case *syntax.ParenExpr:
		if len(x.List) > 1 {
			return "a template list"
		}
	case *syntax.BinaryExpr:
		if x.Op != nil && x.Op.Kind() == syntax.RANGE {
			return "a value range"
		}
	}
	return ""
}

// checkEnumTemplate checks the template call of an enumerated value of
// the enumerated type root.
func (m typeModel) checkEnumTemplate(root rootType, call *syntax.CallExpr, add func(syntax.Node, string, string)) {
	name := syntax.Name(call.Fun)
	decl := m.enumDeclNamed(root.name)
	if decl == nil || name == "" {
		return
	}
	var item syntax.Expr
	for _, e := range decl.Enums {
		if n := syntax.Name(enumItemName(e)); n == name {
			item = e
		}
	}
	if item == nil {
		return
	}
	if _, ok := item.(*syntax.CallExpr); !ok {
		add(call, "enum-template-no-value-list", fmt.Sprintf(
			"%s has no associated value list to match (ETSI A.1.6.1.3)", name))
		return
	}
	if call.Args == nil || len(call.Args.List) == 0 {
		add(call, "enum-template-empty-list", fmt.Sprintf("%s: the list of integer templates of an enumerated value is not empty (ETSI B.1.2.10)", sourceText(call)))
		return
	}
	for _, a := range call.Args.List {
		bounds := []syntax.Expr{a}
		if b, ok := unparen(a).(*syntax.BinaryExpr); ok && b.Op != nil && b.Op.Kind() == syntax.RANGE {
			bounds = []syntax.Expr{b.X, b.Y}
		}
		for _, x := range bounds {
			x, _ = stripExcl(x)
			if k := literalKind(unparen(x)); k != "" && k != "integer" {
				add(x, "enum-template-not-integer", fmt.Sprintf(
					"%s: the templates of an associated value list are integer templates (ETSI A.1.6.1.3)", sourceText(x)))
			}
		}
	}
}

// enumItemName is the identifier of the enumerated item e, `e_a` or
// `e_a(1, 2 .. 5)`.
func enumItemName(e syntax.Expr) syntax.Expr {
	if c, ok := e.(*syntax.CallExpr); ok {
		return c.Fun
	}
	return e
}

// enumDeclNamed is the enumerated type declaration of the module named
// name, or nil.
func (m typeModel) enumDeclNamed(name string) *syntax.EnumTypeDecl {
	var found *syntax.EnumTypeDecl
	syntax.Inspect(m.tree.Root, func(n syntax.Node) bool {
		if d, ok := n.(*syntax.EnumTypeDecl); ok && d.Name != nil && d.Name.String() == name {
			found = d
		}
		return found == nil
	})
	return found
}
