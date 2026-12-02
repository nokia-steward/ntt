// assignment_notation_rules.go checks values and templates written in
// assignment and index notation against their declared type (ETSI ES
// 201 873-1 clauses 6.2, 6.2.5, 14, A.1.6.1.3):
//
//   - a field named in assignment notation is a field of the record or
//     set type, an alternative of the union type, a parameter of the
//     signature (6.2.1, 6.2.5, 15.2);
//   - an anytype value names a type, not anytype itself (6.2.6);
//   - a union value is written in assignment notation, not as a value
//     list (6.2.5);
//   - the index of index notation is an integer (6.2.3);
//   - a literal is a value of its field's or definition's basic type, in
//     field order in value list notation (6.2.1, 15.0 c);
//   - a character string value is no list (B.1.3.1, B.1.3.2).
//
// Values in fields and elements are followed through their field types.
// A record or set with embedded fields is not looked at.
package semantic

import (
	"fmt"

	"github.com/nokia/ntt/ttcn3"
	"github.com/nokia/ntt/ttcn3/syntax"
)

func (a *Analyzer) checkAssignmentNotationRules(tree *ttcn3.Tree, mod *syntax.Module) []Diagnostic {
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
		case *syntax.ValueDecl:
			if x.Type == nil {
				return true
			}
			for _, d := range x.Decls {
				// The literal a value is initialised with is
				// type-incompatible-value's.
				if d == nil {
					continue
				}
				if _, ok := d.Value.(*syntax.CompositeLiteral); ok && len(d.ArrayDef) == 0 {
					m.checkNotation(tree, x.Type, d.Value, 0, add)
				}
			}
		case *syntax.TemplateDecl:
			if x.Type != nil && x.Value != nil && x.Base == nil {
				m.checkNotation(tree, x.Type, x.Value, 0, add)
			}
		}
		return true
	})
	return diags
}

// checkNotation checks the value v of the type t, of the tree tree.
func (m typeModel) checkNotation(tree *ttcn3.Tree, t, v syntax.Expr, depth int, add func(syntax.Node, string, string)) {
	if depth > 8 || tree == nil || t == nil {
		return
	}
	cl, ok := v.(*syntax.CompositeLiteral)
	if !ok {
		m.checkLiteralFits(tree, t, v, add)
		return
	}
	if sig := m.signatureNamed(tree, t); sig != nil {
		for _, e := range cl.List {
			if name, id, ok := assignedName(e); ok && !hasParam(sig, name) {
				add(id, "notation-unknown-parameter", fmt.Sprintf(
					"%s is not a parameter of the signature %s (ETSI 15.2, A.1.6.1.3)", name, sig.Name))
			}
		}
		return
	}
	root, known := m.typeRoot(tree, t, 0)
	if !known {
		return
	}
	switch root.kind {
	case "charstring", "universal charstring":
		add(cl, "notation-list-for-string", fmt.Sprintf(
			"a %s value is no list: AnyElement and AnyElementsOrNone go into the string itself (ETSI B.1.3.1, B.1.3.2)", root.kind))
	case "record", "set", "union":
		st := root.decl
		if st == nil || hasEmbedded(st) {
			return
		}
		if root.kind == "union" && len(cl.List) > 0 && !isAssignNotation(cl.List[0]) {
			add(cl, "notation-union-value-list", fmt.Sprintf(
				"a value of the union type %s is written in assignment notation, not as a value list (ETSI 6.2.5)", root.name))
			return
		}
		positional := root.kind == "record" && len(cl.List) > 0 && !isAssignNotation(cl.List[0])
		var fields []*syntax.Field
		for _, f := range st.Fields {
			if f != nil && f.Name != nil {
				fields = append(fields, f)
			}
		}
		for i, e := range cl.List {
			if positional && i < len(fields) && len(fields[i].ArrayDef) == 0 {
				if ft := typeSpecExpr(fields[i].Type); ft != nil {
					m.checkNotation(root.tree, ft, e, depth+1, add)
				}
				continue
			}
			name, id, ok := assignedName(e)
			if !ok {
				continue
			}
			f := fieldNamed(st.Fields, name)
			if f == nil {
				what := "a field of the " + root.kind + " type"
				if root.kind == "union" {
					what = "an alternative of the union type"
				}
				add(id, "notation-unknown-field", fmt.Sprintf("%s is not %s %s (ETSI 6.2, A.1.6.1.3)", name, what, root.name))
				continue
			}
			if len(f.ArrayDef) == 0 {
				if ft := typeSpecExpr(f.Type); ft != nil {
					m.checkNotation(root.tree, ft, e.(*syntax.BinaryExpr).Y, depth+1, add)
				}
			}
		}
	case "anytype":
		for _, e := range cl.List {
			if name, id, ok := assignedName(e); ok && name == "anytype" {
				add(id, "notation-anytype-field", "anytype is not a field of anytype (ETSI 6.2.6, A.1.6.1.3)")
			}
		}
	case "record of", "set of":
		for _, e := range cl.List {
			b, ok := e.(*syntax.BinaryExpr)
			if !ok || b.Op == nil || b.Op.Kind() != syntax.ASSIGN {
				continue
			}
			if idx, ok := b.X.(*syntax.IndexExpr); ok && idx.Index != nil {
				if k := literalKind(unparen(idx.Index)); k != "" && k != "integer" {
					add(idx.Index, "notation-index-not-integer", fmt.Sprintf(
						"the index %s of index notation is no integer (ETSI 6.2.3, A.1.6.1.3)", sourceText(idx.Index)))
				}
			}
		}
	}
}

// checkLiteralFits reports the literal v when it is no value of the basic
// type t.
func (m typeModel) checkLiteralFits(tree *ttcn3.Tree, t, v syntax.Expr, add func(syntax.Node, string, string)) {
	lit := literalKind(unparen(v))
	if lit == "" || lit == "verdict" {
		return
	}
	root, ok := m.typeRoot(tree, t, 0)
	if !ok || !root.primitive() || literalOfKind(lit, root.kind) {
		return
	}
	add(v, "literal-type-mismatch", fmt.Sprintf("%s is no value of %s (ETSI 6.2.1, 15.0 c)", sourceText(v), root.kind))
}

// assignedName is the name e assigns to in assignment notation,
// `name := value`, and the identifier.
func assignedName(e syntax.Expr) (string, *syntax.Ident, bool) {
	b, ok := e.(*syntax.BinaryExpr)
	if !ok || b.Op == nil || b.Op.Kind() != syntax.ASSIGN {
		return "", nil, false
	}
	id, ok := b.X.(*syntax.Ident)
	if !ok || id == nil || id.Tok == nil {
		return "", nil, false
	}
	return id.String(), id, true
}

// hasEmbedded reports whether st has an embedded field.
func hasEmbedded(st *syntax.StructTypeDecl) bool {
	for _, f := range st.Fields {
		if f != nil && f.EmbeddedName() != nil {
			return true
		}
	}
	return false
}

// signatureNamed is the signature t names, or nil.
func (m typeModel) signatureNamed(tree *ttcn3.Tree, t syntax.Expr) *syntax.SignatureDecl {
	if _, ok := t.(*syntax.Ident); !ok {
		return nil
	}
	defs := tree.LookupWithDB(t, m.db)
	if len(defs) != 1 {
		return nil
	}
	sig, _ := defs[0].Node.(*syntax.SignatureDecl)
	return sig
}

// hasParam reports whether the signature sig has a parameter name.
func hasParam(sig *syntax.SignatureDecl, name string) bool {
	if sig.Params == nil {
		return false
	}
	for _, p := range sig.Params.List {
		if p != nil && p.Name != nil && p.Name.String() == name {
			return true
		}
	}
	return false
}
