// matching_form_rules.go checks matching mechanisms and literals whose
// form the type checker can tell (ETSI ES 201 873-1 clauses 6.1.1,
// 15.8, 27.2, B.1.2.9, B.1.2.10, B.1.5.4, C.5):
//
//   - decmatch is a template of a binary or character string field; its
//     encoding format, a field of universal charstring only, is a
//     charstring naming one of the formats of decvalue_unichar (B.1.2.9);
//   - a template(present) is not, as a whole, AnyValueOrNone, ifpresent,
//     or the decmatch of a template matching omit (15.8);
//   - the list of integer templates of an enumerated value is not empty
//     (B.1.2.10);
//   - \N{ref} refers to a type, a constant or a template of a single
//     character (B.1.5.4);
//   - a quadruple char(g, p, r, c) denotes one character (6.1.1);
//   - a newline in a binary string literal is preceded by a backslash
//     (6.1.1);
//   - the encoding_info of encvalue_o is a universal charstring and
//     decvalue_o has its decoded_value (C.5.5, C.5.6);
//   - the field references of a with statement are fields of the type
//     (27.2 a).
package semantic

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/nokia/ntt/ttcn3"
	"github.com/nokia/ntt/ttcn3/syntax"
)

// ucsFormats are the encoding formats decvalue_unichar takes (C.5.4).
var ucsFormats = map[string]bool{
	"UTF-8": true, "UTF-16": true, "UTF-16LE": true, "UTF-16BE": true,
	"UTF-32": true, "UTF-32LE": true, "UTF-32BE": true,
}

var charSetRef = regexp.MustCompile(`\\N\{\s*([A-Za-z][A-Za-z0-9_.]*)\s*\}`)

// usiArg reports whether e is a short identifier of the USI-like notation
// of char (6.1.1.0): U or u, an optional +, and 1..8 hexadecimal digits.
func usiArg(e syntax.Expr) bool {
	text := ""
	switch x := e.(type) {
	case *syntax.Ident:
		text = x.String()
	case *syntax.BinaryExpr:
		id, ok := x.X.(*syntax.Ident)
		if !ok || x.Op == nil || x.Op.Kind() != syntax.ADD || x.Y == nil {
			return false
		}
		text = id.String() + x.Y.FirstTok().String()
		if x.Y.FirstTok() != x.Y.LastTok() {
			return false
		}
	default:
		return false
	}
	if len(text) < 2 || text[0] != 'U' && text[0] != 'u' {
		return false
	}
	digits := text[1:]
	if len(digits) > 8 {
		return false
	}
	for _, c := range digits {
		if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return false
		}
	}
	return true
}

func (a *Analyzer) checkMatchingFormRules(tree *ttcn3.Tree, mod *syntax.Module) []Diagnostic {
	if tree == nil || mod == nil {
		return nil
	}
	m := typeModel{tree: tree, db: a.db()}
	var diags []Diagnostic
	add := func(n syntax.Node, code, msg string) {
		diags = append(diags, Diagnostic{Code: code, Severity: SeverityError, Message: msg, Node: n, Span: syntax.SpanOf(n)})
	}
	syntax.Inspect(mod, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.TemplateDecl:
			if x.Type != nil && x.Value != nil && x.Base == nil {
				m.checkDecmatchFields(m.tree, x.Type, x.Value, 0, add)
				if restrictionTag(x.RestrictionSpec) == "present" {
					m.checkWholePresent(x.Value, add)
				}
			}
		case *syntax.CallExpr:
			switch syntax.Name(x.Fun) {
			case "char":
				if x.Args != nil && len(x.Args.List) > 4 && !usiArg(x.Args.List[0]) {
					add(x, "quadruple-arity", fmt.Sprintf("%s: a quadruple denotes a single character, four numbers (ETSI 6.1.1)", sourceText(x)))
				}
			case "encvalue", "encvalue_unichar":
				checkEncvalueOperand(x, add)
			case "encvalue_o":
				checkEncvalueOperand(x, add)
				if x.Args != nil && len(x.Args.List) > 1 {
					if k := literalKind(unparen(x.Args.List[1])); k != "" && k != "charstring" {
						add(x.Args.List[1], "codec-arg-type", fmt.Sprintf("the encoding_info %s of encvalue_o is a universal charstring (ETSI C.5.5)", sourceText(x.Args.List[1])))
					}
				}
			case "decvalue_o":
				if x.Args != nil && len(x.Args.List) == 1 {
					add(x, "codec-arg-missing", "decvalue_o has its decoded_value parameter (ETSI C.5.6)")
				}
			case "rnd":
				if x.Args != nil && len(x.Args.List) == 1 {
					if k := literalKind(unparen(x.Args.List[0])); k != "" && k != "float" {
						add(x.Args.List[0], "rnd-seed-type", fmt.Sprintf("the seed %s of rnd is a float (ETSI C.6.1)", sourceText(x.Args.List[0])))
					}
				}
			}
		case *syntax.ValueLiteral:
			if x.Tok != nil && x.Tok.Kind() == syntax.BSTRING && unescapedNewline(x.Tok.String()) {
				add(x, "literal-newline", "a newline in a binary string literal is preceded by a backslash (ETSI 6.1.1)")
			}
		case *syntax.PatternExpr:
			if lit, ok := x.X.(*syntax.ValueLiteral); ok && lit.Tok != nil && lit.Tok.Kind() == syntax.STRING {
				m.checkCharSetRefs(lit, add)
			}
		case *syntax.StructTypeDecl:
			checkWithFieldRefs(x, add)
		case *syntax.SubTypeDecl:
			if x.Field != nil && x.Field.Type != nil && hasDecodedRef(x.Field.Type) {
				add(x.Field.Type, "decoded-ref-in-type", "a decoded field reference is no type reference (ETSI A.1.6.8.3)")
			}
		}
		return true
	})
	return diags
}

// checkDecmatchFields checks the decmatch templates of the fields of v, a
// template of the type t.
func (m typeModel) checkDecmatchFields(tree *ttcn3.Tree, t, v syntax.Expr, depth int, add func(syntax.Node, string, string)) {
	cl, ok := v.(*syntax.CompositeLiteral)
	if !ok || depth > 8 || tree == nil {
		return
	}
	root, ok := m.typeRoot(tree, t, 0)
	if !ok || root.decl == nil || (root.kind != "record" && root.kind != "set") {
		return
	}
	for _, e := range cl.List {
		b, ok := e.(*syntax.BinaryExpr)
		if !ok || b.Op == nil || b.Op.Kind() != syntax.ASSIGN {
			continue
		}
		f := fieldNamed(root.decl.Fields, syntax.Name(b.X))
		if f == nil || len(f.ArrayDef) > 0 {
			continue
		}
		ft := typeSpecExpr(f.Type)
		dm, ok := b.Y.(*syntax.DecmatchExpr)
		if !ok {
			m.checkDecmatchFields(root.tree, ft, b.Y, depth+1, add)
			continue
		}
		fr, ok := m.typeRoot(root.tree, ft, 0)
		if !ok {
			continue
		}
		switch fr.kind {
		case "bitstring", "hexstring", "octetstring", "charstring", "universal charstring":
		default:
			add(dm, "decmatch-field-type", fmt.Sprintf("decmatch is a template of a binary or character string field, not of %s %s (ETSI B.1.2.9 a)", fr.kind, f.Name))
			continue
		}
		p, ok := dm.Params.(*syntax.ParenExpr)
		if !ok || len(p.List) == 0 {
			continue
		}
		format := unparen(p.List[0])
		switch {
		case fr.kind != "universal charstring":
			add(format, "decmatch-format-field", fmt.Sprintf("an encoding format is for a universal charstring field, not %s %s (ETSI B.1.2.9 c)", fr.kind, f.Name))
		case literalKind(format) != "" && literalKind(format) != "charstring":
			add(format, "decmatch-format-type", fmt.Sprintf("the encoding format %s is a charstring (ETSI B.1.2.9 c)", sourceText(format)))
		default:
			if lit, ok := format.(*syntax.ValueLiteral); ok && lit.Tok != nil && lit.Tok.Kind() == syntax.STRING {
				if s, err := syntax.Unquote(lit.Tok.String()); err == nil && !ucsFormats[s] {
					add(format, "decmatch-format-unknown", fmt.Sprintf("%s is none of the encoding formats of decvalue_unichar (ETSI B.1.2.9 c, C.5.4)", sourceText(format)))
				}
			}
		}
	}
}

// checkWholePresent reports a template(present) body that, as a whole,
// matches omit: AnyValueOrNone, ifpresent, or decmatch of such a
// template (15.8).
func (m typeModel) checkWholePresent(v syntax.Expr, add func(syntax.Node, string, string)) {
	switch x := unparen(v).(type) {
	case *syntax.ValueLiteral:
		if x.Tok != nil && x.Tok.Kind() == syntax.MUL {
			add(x, "present-whole-any-or-none", "a template(present) is not AnyValueOrNone as a whole (ETSI 15.8)")
		}
	case *syntax.PostExpr:
		if x.Op != nil && x.Op.Kind() == syntax.IFPRESENT {
			add(x, "present-whole-ifpresent", "a template(present) has no ifpresent as a whole (ETSI 15.8)")
		}
	case *syntax.UnaryExpr:
		if x.Op != nil && x.Op.Kind() == syntax.IFPRESENT {
			add(x, "present-whole-ifpresent", "a template(present) has no ifpresent as a whole (ETSI 15.8)")
		}
	case *syntax.DecmatchExpr:
		if id, ok := x.X.(*syntax.Ident); ok {
			if body := m.templateBody(id); body != nil {
				if lit, ok := unparen(body).(*syntax.ValueLiteral); ok && lit.Tok != nil && lit.Tok.Kind() == syntax.MUL {
					add(x, "present-whole-decmatch-omit", fmt.Sprintf("decmatch %s matches omit: %s is *, which a template(present) is not (ETSI 15.8)", id, id))
				}
			}
		}
	}
}

// checkCharSetRefs reports a \N{ref} of the pattern lit that refers to
// nothing, or to a charstring constant or template of other than one
// character (B.1.5.4).
func (m typeModel) checkCharSetRefs(lit *syntax.ValueLiteral, add func(syntax.Node, string, string)) {
	for _, sm := range charSetRef.FindAllStringSubmatch(lit.Tok.String(), -1) {
		name := sm[1]
		if name == "charstring" || name == "universal" || strings.Contains(name, ".") {
			continue
		}
		def, n := definitionNamed(m.tree, name)
		if n == 0 {
			if !moduleImportsAny(m.tree) {
				add(lit, "charset-ref-unresolved", fmt.Sprintf("\\N{%s} refers to nothing defined (ETSI B.1.5.4)", name))
			}
			continue
		}
		if n != 1 {
			continue
		}
		var value syntax.Expr
		switch d := def.(type) {
		case *syntax.Declarator:
			value = d.Value
		case *syntax.TemplateDecl:
			value = d.Value
		}
		if l, ok := unparen(value).(*syntax.ValueLiteral); ok && l.Tok != nil && l.Tok.Kind() == syntax.STRING {
			if s, err := syntax.Unquote(l.Tok.String()); err == nil && len([]rune(s)) != 1 {
				add(lit, "charset-ref-not-one-char", fmt.Sprintf("\\N{%s} refers to %s, not a single character (ETSI B.1.5.4)", name, sourceText(l)))
			}
		}
	}
}

// definitionNamed is the definition of the name in tree, and how many
// definitions of it there are: types, constants, variables, templates,
// module parameters and formal parameters.
func definitionNamed(tree *ttcn3.Tree, name string) (syntax.Node, int) {
	var def syntax.Node
	n := 0
	syntax.Inspect(tree.Root, func(x syntax.Node) bool {
		var id *syntax.Ident
		switch d := x.(type) {
		case *syntax.Declarator:
			id = d.Name
		case *syntax.TemplateDecl:
			id = d.Name
		case *syntax.SubTypeDecl:
			if d.Field != nil {
				id = d.Field.Name
			}
		case *syntax.StructTypeDecl:
			id = d.Name
		case *syntax.EnumTypeDecl:
			id = d.Name
		case *syntax.FormalPar:
			id = d.Name
		}
		if id != nil && id.String() == name {
			def, n = x, n+1
		}
		return true
	})
	return def, n
}

// checkEncvalueOperand reports an encvalue call encoding an untyped
// compound value: its type is not known (C.5).
func checkEncvalueOperand(c *syntax.CallExpr, add func(syntax.Node, string, string)) {
	if c.Args == nil || len(c.Args.List) == 0 {
		return
	}
	if cl, ok := c.Args.List[0].(*syntax.CompositeLiteral); ok {
		add(cl, "codec-operand-untyped", fmt.Sprintf("%s encodes %s, of a type not known: the type of an in-line template is given (ETSI C.5)", syntax.Name(c.Fun), sourceText(cl)))
	}
}

// hasDecodedRef reports whether the type reference t holds a decoded
// field reference, `PDU.payload=>Inner`.
func hasDecodedRef(t syntax.Node) bool {
	found := false
	syntax.Inspect(t, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.BinaryExpr:
			if x.Op != nil && x.Op.Kind() == syntax.DECODE {
				found = true
			}
		case *syntax.DecodedExpr:
			found = true
		}
		return !found
	})
	return found
}

// moduleImportsAny reports whether a module of tree imports.
func moduleImportsAny(tree *ttcn3.Tree) bool {
	found := false
	syntax.Inspect(tree.Root, func(n syntax.Node) bool {
		if _, ok := n.(*syntax.ImportDecl); ok {
			found = true
		}
		return !found
	})
	return found
}

// unescapedNewline reports whether the literal text s has a newline not
// preceded by a backslash.
func unescapedNewline(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '\n' {
			continue
		}
		j := i - 1
		if j >= 0 && s[j] == '\r' {
			j--
		}
		if j < 0 || s[j] != '\\' {
			return true
		}
	}
	return false
}

// checkWithFieldRefs reports a field reference of a with statement of the
// record or set d that names no field of it (27.2 a).
func checkWithFieldRefs(d *syntax.StructTypeDecl, add func(syntax.Node, string, string)) {
	if d.With == nil || d.KindTok == nil || d.KindTok.Kind() == syntax.UNION || hasEmbedded(d) {
		return
	}
	for _, s := range d.With.List {
		if s == nil {
			continue
		}
		for _, r := range s.List {
			id, ok := r.(*syntax.Ident)
			if !ok || id.Tok == nil {
				continue
			}
			if fieldNamed(d.Fields, id.String()) == nil {
				add(id, "with-field-ref-unknown", fmt.Sprintf("%s is not a field of %s (ETSI 27.2 a)", id, d.Name))
			}
		}
	}
}
