// subtype_definition_rules.go checks the constraints of a subtype
// definition of a basic or string type (ETSI ES 201 873-1 clause 6.1.2,
// A.1.6.1.1) and the literal values declared of such subtypes:
//
//   - a range applies to integer, float, charstring and universal
//     charstring types only; its upper bound is not below its lower one;
//     an integer range is bounded below by -infinity and above by
//     infinity, not the other way round (6.1.2.3);
//   - the bounds of a charstring range are characters of the charstring
//     character set, and those of a universal charstring range are no
//     empty positions of the code table (6.1.2.3);
//   - a listed value is a literal of the type subtyped, a listed type a
//     subtype of it (6.1.2.1, 6.1.2.2);
//   - a charstring or universal charstring subtype does not mix ranges
//     with listed values or patterns (6.1.2.6.1);
//   - a length restriction applies to string, record of and set of types
//     only (A.1.6.1.1);
//   - the values of a pattern subtype of a pattern subtype are values of
//     the parent: two patterns starting with different literal characters
//     have none in common (6.1.2.5);
//   - a universal charstring constant of a range subtype is no empty
//     position of the code table (6.1.2.3);
//   - a template `? length(n)` of a type with a length restriction does
//     not conflict with it (B.1.4.1 d).
//
// Only literals are looked at; anything else is not reported.
package semantic

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/nokia/ntt/ttcn3"
	"github.com/nokia/ntt/ttcn3/syntax"
)

func (a *Analyzer) checkSubtypeDefinitionRules(tree *ttcn3.Tree, mod *syntax.Module) []Diagnostic {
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
		case *syntax.SubTypeDecl:
			if x.Field != nil && x.Field.Name != nil && len(x.Field.ArrayDef) == 0 {
				m.checkBasicSubtypeDecl(x.Field, add)
			}
		case *syntax.ValueDecl:
			if x.KindTok == nil || x.TemplateRestriction != nil || x.Type == nil {
				return true
			}
			for _, d := range x.Decls {
				if d != nil && d.Value != nil && len(d.ArrayDef) == 0 {
					m.checkEmptyPositionValue(x.Type, d.Value, add)
				}
			}
		case *syntax.TemplateDecl:
			if le, ok := unparen(x.Value).(*syntax.LengthExpr); ok && x.Type != nil {
				m.checkTemplateLengthConflict(x.Type, le, add)
			}
		}
		return true
	})
	return diags
}

func (m typeModel) checkBasicSubtypeDecl(f *syntax.Field, add func(syntax.Node, string, string)) {
	t, elems := constrainedType(f)
	if t == nil || elems {
		return
	}
	root, known := m.typeRoot(m.tree, t, 0)
	if !known || !root.primitive() {
		return
	}
	if f.LengthConstraint != nil && !hasLength(root.kind) {
		add(f.LengthConstraint, "subtype-length-on-type", fmt.Sprintf(
			"subtype %s: a length restriction applies to string, record of and set of types, not to %s (ETSI A.1.6.1.1)", f.Name, root.kind))
	}
	if f.ValueConstraint == nil {
		return
	}
	var ranges, others []syntax.Expr
	for _, e := range f.ValueConstraint.List {
		if b, ok := e.(*syntax.BinaryExpr); ok && b.Op != nil && b.Op.Kind() == syntax.RANGE {
			ranges = append(ranges, e)
			m.checkRangeEntry(f, root.kind, b, add)
			continue
		}
		others = append(others, e)
		m.checkListEntry(f, root.kind, e, add)
		if p, ok := e.(*syntax.PatternExpr); ok {
			m.checkPatternConstants(f, p, add)
		}
	}
	if isCharKind(root.kind) && len(ranges) > 0 && len(others) > 0 && !m.anyTypeRef(others) {
		add(others[0], "subtype-char-mixed", fmt.Sprintf(
			"subtype %s: a %s subtype mixes ranges with %s (ETSI 6.1.2.6.1)", f.Name, root.kind, sourceText(others[0])))
	}
	m.checkPatternInParent(f, t, add)
}

// patternRef is a reference {name} of a pattern.
var patternRef = regexp.MustCompile(`\{\s*([A-Za-z][A-Za-z0-9_]*)\s*\}`)

// checkPatternConstants reports a constant the pattern of the subtype f
// refers to that a function call of the module initialises: the values
// of a subtype are known statically (6.1.2.5).
func (m typeModel) checkPatternConstants(f *syntax.Field, p *syntax.PatternExpr, add func(syntax.Node, string, string)) {
	lit, ok := p.X.(*syntax.ValueLiteral)
	if !ok || lit.Tok == nil || lit.Tok.Kind() != syntax.STRING {
		return
	}
	funcs := map[string]bool{}
	syntax.Inspect(m.tree.Root, func(n syntax.Node) bool {
		if fd, ok := n.(*syntax.FuncDecl); ok && fd.Name != nil {
			funcs[fd.Name.String()] = true
		}
		return true
	})
	for _, sm := range patternRef.FindAllStringSubmatch(lit.Tok.String(), -1) {
		def, n := definitionNamed(m.tree, sm[1])
		d, ok := def.(*syntax.Declarator)
		if n != 1 || !ok || d.Value == nil {
			continue
		}
		if call := nonStaticCall(d.Value, funcs); call != "" {
			add(p, "subtype-pattern-not-static", fmt.Sprintf(
				"subtype %s: the pattern refers to %s, which %s initialises at run time (ETSI 6.1.2.5)", f.Name, sm[1], call))
		}
	}
}

// hasLength reports whether a type of the root kind can have a length
// restriction.
func hasLength(kind string) bool {
	switch kind {
	case "charstring", "universal charstring", "bitstring", "hexstring", "octetstring", "record of", "set of":
		return true
	}
	return false
}

func (m typeModel) checkRangeEntry(f *syntax.Field, kind string, b *syntax.BinaryExpr, add func(syntax.Node, string, string)) {
	switch kind {
	case "integer", "float", "charstring", "universal charstring":
	default:
		add(b, "subtype-range-on-type", fmt.Sprintf(
			"subtype %s: a range applies to integer, float, charstring and universal charstring types, not to %s (ETSI 6.1.2.3)", f.Name, kind))
		return
	}
	lo, _ := stripExcl(b.X)
	hi, _ := stripExcl(b.Y)
	if kind == "integer" {
		if isInfinityExpr(lo) && infinityValue(lo) > 0 || isInfinityExpr(hi) && infinityValue(hi) < 0 {
			add(b, "subtype-integer-infinity", fmt.Sprintf(
				"subtype %s: an integer range has -infinity as its lower and infinity as its upper bound only (ETSI 6.1.2.3)", f.Name))
			return
		}
	}
	if kind == "integer" || kind == "float" {
		if l, ok := numericValue(lo); ok {
			if h, ok := numericValue(hi); ok && h < l {
				add(b, "subtype-range-reversed", fmt.Sprintf(
					"subtype %s: the upper bound %s of the range is below its lower bound %s (ETSI 6.1.2.3)", f.Name, sourceText(hi), sourceText(lo)))
			}
		}
		return
	}
	l, lok := charBound(lo)
	h, hok := charBound(hi)
	if lok && hok && h < l {
		add(b, "subtype-range-reversed", fmt.Sprintf(
			"subtype %s: the upper bound %s of the range is below its lower bound %s (ETSI 6.1.2.3)", f.Name, sourceText(hi), sourceText(lo)))
	}
	for _, x := range []struct {
		e  syntax.Expr
		r  rune
		ok bool
	}{{lo, l, lok}, {hi, h, hok}} {
		switch {
		case !x.ok:
		case kind == "charstring" && x.r > 127:
			add(x.e, "subtype-char-out-of-set", fmt.Sprintf(
				"subtype %s: %s is no character of the charstring character set (ETSI 6.1.2.3)", f.Name, sourceText(x.e)))
		case kind == "universal charstring" && emptyCodePosition(x.r):
			add(x.e, "subtype-char-empty-position", fmt.Sprintf(
				"subtype %s: %s is an empty position of the code table (ETSI 6.1.2.3)", f.Name, sourceText(x.e)))
		}
	}
}

// checkListEntry reports a listed literal that is no value of the root
// kind, and a listed type that is no subtype of it.
func (m typeModel) checkListEntry(f *syntax.Field, kind string, e syntax.Expr, add func(syntax.Node, string, string)) {
	if r, ok := m.typeRoot(m.tree, e, 0); ok && typeRefName(e) != "" {
		if !assignable(rootType{kind: kind}, r) || r.kind != kind && !isCharKind(kind) {
			add(e, "subtype-list-type-mismatch", fmt.Sprintf(
				"subtype %s: %s is no subtype of %s (ETSI 6.1.2.2)", f.Name, sourceText(e), kind))
		}
		return
	}
	lit := literalKind(unparen(e))
	if lit == "" {
		return
	}
	ok := lit == kind
	switch {
	case lit == "charstring" && isCharKind(kind):
		ok = true
	case lit == "verdict" && kind == "verdicttype":
		ok = true
	case lit == "integer" && kind == "float":
		// Left to the type checker of values.
		ok = true
	}
	if !ok {
		add(e, "subtype-list-value-mismatch", fmt.Sprintf(
			"subtype %s: %s is no value of %s (ETSI 6.1.2.1)", f.Name, sourceText(e), kind))
	}
}

// anyTypeRef reports whether one of es refers to a type.
func (m typeModel) anyTypeRef(es []syntax.Expr) bool {
	for _, e := range es {
		if _, ok := m.typeRoot(m.tree, e, 0); ok && typeRefName(e) != "" {
			return true
		}
	}
	return false
}

// typeRefName is the name e refers to when it is a reference, or "".
func typeRefName(e syntax.Expr) string {
	switch e.(type) {
	case *syntax.Ident, *syntax.SelectorExpr:
		return syntax.Name(e)
	}
	return ""
}

// checkPatternInParent reports a pattern subtype of a pattern subtype
// whose values cannot be the parent's: the literal characters the two
// patterns start with differ (6.1.2.5).
func (m typeModel) checkPatternInParent(f *syntax.Field, t syntax.Expr, add func(syntax.Node, string, string)) {
	own := soleLiteralPattern(f.ValueConstraint)
	if own == nil {
		return
	}
	parent, _ := m.subtypeField(m.tree, t)
	if parent == nil {
		return
	}
	theirs := soleLiteralPattern(parent.ValueConstraint)
	if theirs == nil {
		return
	}
	a, b := patternPrefix(own), patternPrefix(theirs)
	if !strings.HasPrefix(a, b) && !strings.HasPrefix(b, a) {
		add(own, "subtype-pattern-not-subset", fmt.Sprintf(
			"subtype %s: the values of %s are no values of the parent type %s (ETSI 6.1.2.5)", f.Name, sourceText(own), parent.Name))
	}
}

// soleLiteralPattern is the pattern of a list holding one pattern of a
// string literal without @nocase, or nil.
func soleLiteralPattern(c *syntax.ParenExpr) *syntax.PatternExpr {
	if c == nil || len(c.List) != 1 {
		return nil
	}
	p, ok := c.List[0].(*syntax.PatternExpr)
	if !ok || p.NoCase != nil {
		return nil
	}
	if lit, ok := p.X.(*syntax.ValueLiteral); !ok || lit.Tok == nil || lit.Tok.Kind() != syntax.STRING {
		return nil
	}
	return p
}

// patternPrefix is the literal characters pattern p starts with, up to
// its first metacharacter.
func patternPrefix(p *syntax.PatternExpr) string {
	s, err := syntax.Unquote(p.X.(*syntax.ValueLiteral).Tok.String())
	if err != nil {
		return ""
	}
	if i := strings.IndexAny(s, `?*[]{}\#()|+"^`); i >= 0 {
		return s[:i]
	}
	return s
}

// checkEmptyPositionValue reports a universal charstring literal value of
// a subtype with a range constraint holding an empty position of the code
// table (6.1.2.3).
func (m typeModel) checkEmptyPositionValue(t, v syntax.Expr, add func(syntax.Node, string, string)) {
	f, tree := m.subtypeField(m.tree, t)
	for i := 0; f != nil && i < 8; i++ {
		ct, elems := constrainedType(f)
		if elems {
			return
		}
		if f.ValueConstraint != nil && hasRange(f.ValueConstraint) {
			if root, ok := m.typeRoot(tree, ct, 0); ok && root.kind == "universal charstring" {
				if r, ok := charBound(v); ok && emptyCodePosition(r) {
					add(v, "value-char-empty-position", fmt.Sprintf(
						"%s is an empty position of the code table, no value of %s (ETSI 6.1.2.3)", sourceText(v), f.Name))
				}
				return
			}
		}
		f, tree = m.subtypeField(tree, ct)
	}
}

func hasRange(c *syntax.ParenExpr) bool {
	for _, e := range c.List {
		if b, ok := e.(*syntax.BinaryExpr); ok && b.Op != nil && b.Op.Kind() == syntax.RANGE {
			return true
		}
	}
	return false
}

// checkTemplateLengthConflict reports a template `? length(...)` of a type
// whose length restriction no length of the template's satisfies
// (B.1.4.1 d).
func (m typeModel) checkTemplateLengthConflict(t syntax.Expr, le *syntax.LengthExpr, add func(syntax.Node, string, string)) {
	if v, ok := unparen(le.X).(*syntax.ValueLiteral); !ok || v.Tok == nil || v.Tok.Kind() != syntax.ANY && v.Tok.Kind() != syntax.MUL {
		return
	}
	own, ok := parseLengthExpr(le, "")
	if !ok {
		return
	}
	f, tree := m.subtypeField(m.tree, t)
	for i := 0; f != nil && i < 8; i++ {
		ct, elems := constrainedType(f)
		if elems {
			return
		}
		if f.LengthConstraint != nil {
			if theirs, ok := parseLengthExpr(f.LengthConstraint, ""); ok && !lengthsMeet(own, theirs) {
				add(le, "template-length-conflict", fmt.Sprintf(
					"%s conflicts with the length restriction %s of the type %s (ETSI B.1.4.1 d)", sourceText(le), sourceText(f.LengthConstraint), f.Name))
				return
			}
		}
		f, tree = m.subtypeField(tree, ct)
	}
}

// lengthsMeet reports whether some length satisfies both a and b.
func lengthsMeet(a, b lengthSpec) bool {
	lo := max(a.min, b.min)
	hi := a.max
	if hi < 0 || b.max >= 0 && b.max < hi {
		hi = b.max
	}
	return hi < 0 || lo <= hi
}

// charBound is the character a range bound or a value written as a
// single-character string or as char(g, p, r, c) stands for.
func charBound(e syntax.Expr) (rune, bool) {
	switch x := unparen(e).(type) {
	case *syntax.ValueLiteral:
		if x.Tok == nil || x.Tok.Kind() != syntax.STRING {
			return 0, false
		}
		s, err := syntax.Unquote(x.Tok.String())
		if err != nil {
			return 0, false
		}
		if r := []rune(s); len(r) == 1 {
			return r[0], true
		}
	case *syntax.CallExpr:
		if syntax.Name(x.Fun) != "char" || x.Args == nil || len(x.Args.List) != 4 {
			return 0, false
		}
		var r rune
		for _, a := range x.Args.List {
			n, ok := numericValue(a)
			if !ok || n < 0 || n > 255 {
				return 0, false
			}
			r = r<<8 | rune(n)
		}
		return r, true
	}
	return 0, false
}

// emptyCodePosition reports whether r is a position of the Basic
// Multilingual Plane no character is assigned to.
func emptyCodePosition(r rune) bool {
	if r > 0xFFFF {
		return false
	}
	return !unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S, unicode.Z, unicode.Cc, unicode.Cf, unicode.Co, unicode.Cs)
}
