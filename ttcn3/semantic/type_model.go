// type_model.go is the root-type model the type rules check against
// (ETSI ES 201 873-1 clause 6.3, type compatibility): the root type of an
// expression, found through the declarations its references resolve to.
// An answer of "unknown" is first class: a rule fires only when the root
// types it compares are both known.
package semantic

import (
	"github.com/nokia/ntt/ttcn3"
	"github.com/nokia/ntt/ttcn3/syntax"
	"github.com/nokia/ntt/ttcn3/types"
)

// rootType is the root type of a value: its kind ("integer", "float",
// "boolean", "verdicttype", "charstring", "universal charstring",
// "bitstring", "hexstring", "octetstring", or a structured kind) and, for
// a user-defined structured or enumerated type, the declaration's name;
// for a record, set or union type, the declaration itself and the tree it
// is in, which tell two types of the same name in different modules apart.
type rootType struct {
	kind, name string
	decl       *syntax.StructTypeDecl
	tree       *ttcn3.Tree
}

// primitive reports whether r is a basic or string root type, whose
// values of different root types are never compatible but for charstring
// and universal charstring (6.3.1).
func (r rootType) primitive() bool {
	switch r.kind {
	case "integer", "float", "boolean", "verdicttype", "charstring", "universal charstring",
		"bitstring", "hexstring", "octetstring":
		return true
	}
	return false
}

// assignable reports whether a value of root type v may be assigned to a
// target of root type t, as far as root kinds tell (6.3.1, 6.3.2): the
// same kind, or charstring and universal charstring. Values of
// structured or enumerated types of the same kind may be compatible
// whatever their names (6.3.2), which kinds do not tell.
func assignable(t, v rootType) bool {
	if t.kind == v.kind {
		return true
	}
	// charstring and universal charstring values are compatible both
	// ways, a universal charstring's characters permitting (6.3.1).
	return isCharKind(t.kind) && isCharKind(v.kind)
}

func isCharKind(k string) bool { return k == "charstring" || k == "universal charstring" }

// structured reports whether r is a known structured or enumerated root
// type, whose kind a value of another kind never matches (6.3.2).
func (r rootType) structured() bool {
	switch r.kind {
	case "record", "set", "union", "record of", "set of", "enumerated", "anytype":
		return true
	}
	return false
}

// sameFamily reports whether x and y are both basic or string root types,
// or both structured ones: the pairs the type rules compare.
func sameFamily(x, y rootType) bool {
	return x.primitive() && y.primitive() || x.structured() && y.structured()
}

// comparable reports whether values of root types x and y may be
// compared (7.1.3).
func comparable(x, y rootType) bool {
	return assignable(x, y) || assignable(y, x)
}

// typeModel resolves root types in a tree.
type typeModel struct {
	tree *ttcn3.Tree
	db   *ttcn3.DB
}

// exprRoot is the root type of expression e, ok false when unknown.
func (m typeModel) exprRoot(e syntax.Expr) (rootType, bool) {
	switch x := e.(type) {
	case *syntax.ParenExpr:
		if len(x.List) == 1 {
			return m.exprRoot(x.List[0])
		}
	case *syntax.ValueLiteral:
		if t := types.TypeOf(x); t != nil {
			return rootType{kind: t.String()}, true
		}
	case *syntax.UnaryExpr:
		if x.Op == nil {
			break
		}
		switch x.Op.Kind() {
		case syntax.NOT:
			return rootType{kind: "boolean"}, true
		case syntax.ADD, syntax.SUB:
			if r, ok := m.exprRoot(x.X); ok && (r.kind == "integer" || r.kind == "float") {
				return r, true
			}
		}
	case *syntax.BinaryExpr:
		if x.Op == nil {
			break
		}
		switch x.Op.Kind() {
		case syntax.COLON:
			// An in-line template, `T: v`, is of type T.
			return m.typeRoot(m.tree, x.X, 0)
		case syntax.DECODE:
			// A decoded field reference, `f => T`, is of type T (7.3).
			return m.typeRoot(m.tree, x.Y, 0)
		case syntax.LT, syntax.GT, syntax.LE, syntax.GE, syntax.EQ, syntax.NE, syntax.AND, syntax.OR, syntax.XOR:
			return rootType{kind: "boolean"}, true
		case syntax.MOD, syntax.REM:
			return rootType{kind: "integer"}, true
		case syntax.ADD, syntax.SUB, syntax.MUL, syntax.DIV:
			l, lok := m.exprRoot(x.X)
			r, rok := m.exprRoot(x.Y)
			if lok && rok && l == r && (l.kind == "integer" || l.kind == "float") {
				return l, true
			}
		}
	case *syntax.Ident:
		return m.refRoot(x)
	case *syntax.CallExpr:
		return m.callRoot(x)
	case *syntax.RegexpExpr:
		// The root type of inpar (C.4.1).
		if args, ok := x.X.(*syntax.ParenExpr); ok && len(args.List) == 3 {
			return m.stringArgRoot(args.List[0])
		}
	case *syntax.SelectorExpr:
		return m.selectorRoot(x)
	case *syntax.IndexExpr:
		return m.arrayElemRoot(x)
	}
	return rootType{}, false
}

// arrayElemRoot is the root type of the element e selects, all
// dimensions of an array variable, constant or module parameter indexed.
func (m typeModel) arrayElemRoot(e *syntax.IndexExpr) (rootType, bool) {
	n := 0
	var x syntax.Expr = e
	for {
		ix, ok := x.(*syntax.IndexExpr)
		if !ok {
			break
		}
		n++
		x = ix.X
	}
	id, ok := x.(*syntax.Ident)
	if !ok {
		return rootType{}, false
	}
	vd, dc, def, ok := m.valueDeclOf(id)
	if !ok || vd.KindTok == nil || vd.Type == nil || len(dc.ArrayDef) != n {
		return rootType{}, false
	}
	switch vd.KindTok.Kind() {
	case syntax.VAR, syntax.CONST, syntax.MODULEPAR:
		return m.typeRoot(def.Tree, vd.Type, 0)
	}
	return rootType{}, false
}

// stringArgRoot is the root type of a string argument e of a predefined
// function, when it is a basic string kind.
func (m typeModel) stringArgRoot(e syntax.Expr) (rootType, bool) {
	r, ok := m.exprRoot(e)
	if !ok {
		return rootType{}, false
	}
	switch r.kind {
	case "bitstring", "hexstring", "octetstring", "charstring", "universal charstring":
		return r, true
	}
	return rootType{}, false
}

// predefinedResult is the root type of the value a predefined function
// returns, where it is one (annex C).
var predefinedResult = map[string]string{
	"int2float": "float", "float2int": "integer", "int2str": "charstring", "str2int": "integer",
	"int2char": "charstring", "char2int": "integer", "int2unichar": "universal charstring",
	"unichar2int": "integer", "lengthof": "integer", "sizeof": "integer", "str2float": "float",
	"float2str": "charstring", "bit2int": "integer", "hex2int": "integer", "oct2int": "integer",
	"int2bit": "bitstring", "int2hex": "hexstring", "int2oct": "octetstring",
	"bit2str": "charstring", "hex2str": "charstring", "oct2str": "charstring",
	"str2oct": "octetstring", "str2hex": "hexstring", "oct2char": "charstring",
	"char2oct": "octetstring", "unichar2char": "charstring", "testcasename": "charstring",
	"rnd": "float", "isvalue": "boolean", "isbound": "boolean", "ispresent": "boolean",
	"ischosen": "boolean", "match": "boolean", "enum2int": "integer",
}

// callRoot is the root type of the value call returns: a predefined
// function's, or a function of the module's declared result.
func (m typeModel) callRoot(call *syntax.CallExpr) (rootType, bool) {
	id, ok := call.Fun.(*syntax.Ident)
	if !ok {
		return rootType{}, false
	}
	defs := m.tree.LookupWithDB(id, m.db)
	if len(defs) == 0 {
		if k, ok := predefinedResult[id.String()]; ok {
			return rootType{kind: k}, true
		}
		switch id.String() {
		case "substr", "replace":
			// Of the root type of inpar (C.4.2, C.4.3).
			if call.Args != nil && len(call.Args.List) > 0 {
				return m.stringArgRoot(call.Args.List[0])
			}
		}
		return rootType{}, false
	}
	if len(defs) != 1 {
		return rootType{}, false
	}
	fd, ok := defs[0].Node.(*syntax.FuncDecl)
	if !ok || fd.Return == nil || fd.Return.Type == nil || fd.Return.Restriction != nil || len(fd.Return.ArrayDef) > 0 {
		return rootType{}, false
	}
	return m.typeRoot(defs[0].Tree, fd.Return.Type, 0)
}

// selectorRoot is the root type of `t.read` for a timer t (23.4), and of
// a field of a record or set value.
func (m typeModel) selectorRoot(x *syntax.SelectorExpr) (rootType, bool) {
	sel := syntax.Name(x.Sel)
	if id, ok := x.X.(*syntax.Ident); ok && sel == "read" {
		if defs := m.tree.LookupWithDB(id, m.db); len(defs) == 1 {
			if vd, ok := defs[0].Node.(*syntax.ValueDecl); ok && (vd.KindTok != nil && vd.KindTok.Kind() == syntax.TIMER || isTimerType(vd.Type)) {
				return rootType{kind: "float"}, true
			}
		}
	}
	parent, ok := m.exprRoot(x.X)
	if !ok || parent.kind != "record" && parent.kind != "set" || parent.decl == nil {
		return rootType{}, false
	}
	for _, f := range parent.decl.Fields {
		if f != nil && f.Name != nil && f.Name.String() == sel && len(f.ArrayDef) == 0 {
			if e := typeSpecExpr(f.Type); e != nil {
				return m.typeRoot(parent.tree, e, 0)
			}
		}
	}
	return rootType{}, false
}

func isTimerType(t syntax.Expr) bool {
	id, ok := t.(*syntax.Ident)
	return ok && id.Tok != nil && id.Tok.Kind() == syntax.TIMER
}

// refRoot is the root type of the value the identifier id refers to: a
// variable, constant, module parameter, template or formal parameter.
func (m typeModel) refRoot(id *syntax.Ident) (rootType, bool) {
	defs := m.tree.LookupWithDB(id, m.db)
	if len(defs) != 1 {
		return rootType{}, false
	}
	def := defs[0]
	var typ syntax.Expr
	switch d := def.Node.(type) {
	case *syntax.ValueDecl:
		if d.KindTok == nil {
			return rootType{}, false
		}
		switch d.KindTok.Kind() {
		case syntax.VAR, syntax.CONST, syntax.MODULEPAR:
		default:
			return rootType{}, false
		}
		var decl *syntax.Declarator
		for _, x := range d.Decls {
			if x != nil && x.Name != nil && x.Name.String() == id.String() {
				decl = x
			}
		}
		if decl == nil || len(decl.ArrayDef) > 0 {
			return rootType{}, false
		}
		if d.Type == nil {
			// Automatic type: the initial value's (6.5).
			if decl.Value != nil {
				return m.exprRoot(decl.Value)
			}
			return rootType{}, false
		}
		typ = d.Type
	case *syntax.Declarator:
		vd, ok := def.ParentOf(d).(*syntax.ValueDecl)
		if !ok || vd.KindTok == nil || len(d.ArrayDef) > 0 {
			return rootType{}, false
		}
		switch vd.KindTok.Kind() {
		case syntax.VAR, syntax.CONST, syntax.MODULEPAR:
		default:
			return rootType{}, false
		}
		typ = vd.Type
	case *syntax.FormalPar:
		if len(d.ArrayDef) > 0 {
			return rootType{}, false
		}
		typ = d.Type
	default:
		return rootType{}, false
	}
	if typ == nil {
		return rootType{}, false
	}
	return m.typeRoot(def.Tree, typ, 0)
}

// typeRoot is the root type of the type the expression t names, through
// synonyms and subtypes.
func (m typeModel) typeRoot(tree *ttcn3.Tree, t syntax.Expr, depth int) (rootType, bool) {
	if depth > 16 || t == nil {
		return rootType{}, false
	}
	switch x := t.(type) {
	case *syntax.ListSpec:
		if x.KindTok != nil && x.KindTok.String() == "set" {
			return rootType{kind: "set of"}, true
		}
		return rootType{kind: "record of"}, true
	case *syntax.StructSpec:
		if x.KindTok != nil {
			return rootType{kind: x.KindTok.String()}, true
		}
		return rootType{}, false
	}
	if name := syntax.Name(t); name != "" {
		if p, ok := types.Predefined[name]; ok {
			switch name {
			case "any", "default", "timer":
				return rootType{}, false
			case "anytype":
				// anytype is compatible with anytype only (6.3.2.5).
				return rootType{kind: "anytype"}, true
			}
			return rootType{kind: p.String()}, true
		}
	}
	defs := tree.LookupWithDB(t, m.db)
	if len(defs) != 1 {
		return rootType{}, false
	}
	def := defs[0]
	switch d := def.Node.(type) {
	case *syntax.SubTypeDecl:
		if d.Field != nil && len(d.Field.ArrayDef) == 0 {
			if e := typeSpecExpr(d.Field.Type); e != nil {
				return m.typeRoot(def.Tree, e, depth+1)
			}
		}
	case *syntax.Field:
		if len(d.ArrayDef) == 0 {
			if e := typeSpecExpr(d.Type); e != nil {
				return m.typeRoot(def.Tree, e, depth+1)
			}
		}
	case *syntax.EnumTypeDecl:
		if d.Name != nil {
			return rootType{kind: "enumerated", name: d.Name.String()}, true
		}
	case *syntax.StructTypeDecl:
		if d.Name != nil && d.KindTok != nil {
			return rootType{kind: d.KindTok.String(), name: d.Name.String(), decl: d, tree: def.Tree}, true
		}
	}
	return rootType{}, false
}

// compatible reports whether a value of root type v may be assigned to a
// target of root type t: assignable kinds; for two different record or
// two different set types, fields of the same number and optional
// aspect, in order, of compatible types (6.3.2.2); for two different
// union types, an alternative of v the name of which t has, of a
// compatible type (6.3.2.4: the one selected is not known statically).
// What the model cannot tell is taken for compatible.
func (m typeModel) compatible(t, v rootType, depth int) bool {
	if !assignable(t, v) {
		return false
	}
	if depth > 8 || t.kind != v.kind || t.decl == nil || v.decl == nil || t.decl == v.decl {
		return true
	}
	if t.kind == "union" {
		return m.unionCompatible(t, v, depth)
	}
	if t.kind != "record" && t.kind != "set" {
		return true
	}
	tf, vf := t.decl.Fields, v.decl.Fields
	if len(tf) != len(vf) {
		return false
	}
	for i := range tf {
		a, b := tf[i], vf[i]
		if a == nil || b == nil || len(a.ArrayDef) > 0 || len(b.ArrayDef) > 0 {
			continue
		}
		if (a.Optional != nil) != (b.Optional != nil) {
			return false
		}
		ae, be := typeSpecExpr(a.Type), typeSpecExpr(b.Type)
		if ae == nil || be == nil {
			continue
		}
		at, aok := m.typeRoot(t.tree, ae, 0)
		bt, bok := m.typeRoot(v.tree, be, 0)
		if aok && bok && sameFamily(at, bt) && !m.compatible(at, bt, depth+1) {
			return false
		}
	}
	return true
}

// unionCompatible reports whether some alternative of union v has an
// alternative of the same name and a compatible type in union t.
func (m typeModel) unionCompatible(t, v rootType, depth int) bool {
	alts := map[string]*syntax.Field{}
	for _, f := range t.decl.Fields {
		if f == nil || f.Name == nil {
			return true
		}
		alts[f.Name.String()] = f
	}
	for _, b := range v.decl.Fields {
		if b == nil || b.Name == nil {
			return true
		}
		a := alts[b.Name.String()]
		if a == nil {
			continue
		}
		if len(a.ArrayDef) > 0 || len(b.ArrayDef) > 0 {
			return true
		}
		ae, be := typeSpecExpr(a.Type), typeSpecExpr(b.Type)
		if ae == nil || be == nil {
			return true
		}
		at, aok := m.typeRoot(t.tree, ae, 0)
		bt, bok := m.typeRoot(v.tree, be, 0)
		if !aok || !bok || !sameFamily(at, bt) || m.compatible(at, bt, depth+1) {
			return true
		}
	}
	return false
}

// typeSpecExpr is the type expression a type specification holds: a
// reference's, or the nested type definition itself.
func typeSpecExpr(ts syntax.TypeSpec) syntax.Expr {
	switch x := ts.(type) {
	case nil:
		return nil
	case *syntax.RefSpec:
		return x.X
	case syntax.Expr:
		return x
	}
	return nil
}

// isTemplateRef reports whether e refers to a template: a template
// definition, a template variable or a template formal parameter.
func (m typeModel) isTemplateRef(e syntax.Expr) bool {
	id, ok := unparen(e).(*syntax.Ident)
	if !ok {
		return false
	}
	defs := m.tree.LookupWithDB(id, m.db)
	if len(defs) != 1 {
		return false
	}
	switch d := defs[0].Node.(type) {
	case *syntax.TemplateDecl:
		return true
	case *syntax.ValueDecl:
		return d.TemplateRestriction != nil
	case *syntax.FormalPar:
		return d.TemplateRestriction != nil
	}
	return false
}

// templateRestriction is the restriction of the template e refers to,
// "" when it has none or is not known.
func (m typeModel) templateRestriction(e syntax.Expr) string {
	id, ok := unparen(e).(*syntax.Ident)
	if !ok {
		return ""
	}
	defs := m.tree.LookupWithDB(id, m.db)
	if len(defs) != 1 {
		return ""
	}
	switch d := defs[0].Node.(type) {
	case *syntax.TemplateDecl:
		return restrictionTag(d.RestrictionSpec)
	case *syntax.ValueDecl:
		return restrictionTag(d.TemplateRestriction)
	case *syntax.FormalPar:
		return restrictionTag(d.TemplateRestriction)
	}
	return ""
}

// isValueVarRef reports whether e refers to a variable or constant that
// holds a value, not a template, or to a field or element of one.
func (m typeModel) isValueVarRef(e syntax.Expr) bool {
	id, ok := rootRef(e).(*syntax.Ident)
	if !ok {
		return false
	}
	defs := m.tree.LookupWithDB(id, m.db)
	if len(defs) != 1 {
		return false
	}
	vd, ok := defs[0].Node.(*syntax.ValueDecl)
	if !ok || vd.KindTok == nil || vd.TemplateRestriction != nil {
		return false
	}
	k := vd.KindTok.Kind()
	return k == syntax.VAR || k == syntax.CONST
}

// isWildcardTemplate reports whether e is ? or *, alone or as an in-line
// template `T: ?`.
func isWildcardTemplate(e syntax.Expr) bool {
	if b, ok := e.(*syntax.BinaryExpr); ok && b.Op != nil && b.Op.Kind() == syntax.COLON {
		e = b.Y
	}
	v, ok := e.(*syntax.ValueLiteral)
	return ok && v.Tok != nil && (v.Tok.Kind() == syntax.ANY || v.Tok.Kind() == syntax.MUL)
}

// inlineMatching is the matching mechanism the in-line template e,
// `T: ...`, is made of, or "" when it is a value or not an in-line
// template (15.4).
func inlineMatching(e syntax.Expr) string {
	b, ok := e.(*syntax.BinaryExpr)
	if !ok || b.Op == nil || b.Op.Kind() != syntax.COLON {
		return ""
	}
	switch mech := deepMatchingMechanism(b.Y, nil); mech {
	case "-", "omit":
		return ""
	default:
		return mech
	}
}

// declType is the declared type expression of the value id refers to, a
// variable, constant, module parameter or formal parameter, and the tree
// it is declared in; nil for an array, whose elements are of that type.
func (m typeModel) declType(id *syntax.Ident) (syntax.Expr, *ttcn3.Tree) {
	defs := m.tree.LookupWithDB(id, m.db)
	if len(defs) != 1 {
		return nil, nil
	}
	switch d := defs[0].Node.(type) {
	case *syntax.ValueDecl:
		for _, x := range d.Decls {
			if x != nil && x.Name != nil && x.Name.String() == id.String() && len(x.ArrayDef) > 0 {
				return nil, nil
			}
		}
		return d.Type, defs[0].Tree
	case *syntax.Declarator:
		if len(d.ArrayDef) > 0 {
			return nil, nil
		}
		if vd, ok := defs[0].ParentOf(d).(*syntax.ValueDecl); ok {
			return vd.Type, defs[0].Tree
		}
	case *syntax.FormalPar:
		if len(d.ArrayDef) > 0 {
			return nil, nil
		}
		return d.Type, defs[0].Tree
	}
	return nil, nil
}

// listElemRoot is the root type of the elements of the record of or set
// of value e refers to.
func (m typeModel) listElemRoot(e syntax.Expr) (rootType, bool) {
	id, ok := e.(*syntax.Ident)
	if !ok {
		return rootType{}, false
	}
	t, tree := m.declType(id)
	return m.elemRootOfType(tree, t)
}

// elemRootOfType is the root type of the elements of the record of or set
// of type t, declared in tree.
func (m typeModel) elemRootOfType(tree *ttcn3.Tree, t syntax.Expr) (rootType, bool) {
	for depth := 0; t != nil && depth < 8; depth++ {
		if ls, ok := t.(*syntax.ListSpec); ok {
			if el := typeSpecExpr(ls.ElemType); el != nil {
				return m.typeRoot(tree, el, 0)
			}
			return rootType{}, false
		}
		defs := tree.LookupWithDB(t, m.db)
		if len(defs) != 1 {
			return rootType{}, false
		}
		// A subtype's name resolves to it or to its field.
		var f *syntax.Field
		switch d := defs[0].Node.(type) {
		case *syntax.SubTypeDecl:
			f = d.Field
		case *syntax.Field:
			f = d
		}
		if f == nil || len(f.ArrayDef) > 0 {
			return rootType{}, false
		}
		t, tree = typeSpecExpr(f.Type), defs[0].Tree
	}
	return rootType{}, false
}

// templateBody is the body of the template definition e refers to, one
// without parameters, or nil.
func (m typeModel) templateBody(e syntax.Expr) syntax.Expr {
	id, ok := e.(*syntax.Ident)
	if !ok {
		return nil
	}
	defs := m.tree.LookupWithDB(id, m.db)
	if len(defs) != 1 {
		return nil
	}
	if t, ok := defs[0].Node.(*syntax.TemplateDecl); ok && t.Params == nil && t.Base == nil {
		return t.Value
	}
	return nil
}

// rootRef is the identifier a reference, through fields and elements,
// starts at.
func rootRef(e syntax.Expr) syntax.Expr {
	for {
		switch x := e.(type) {
		case *syntax.SelectorExpr:
			e = x.X
			continue
		case *syntax.IndexExpr:
			e = x.X
			continue
		case *syntax.ParenExpr:
			if len(x.List) == 1 {
				e = x.List[0]
				continue
			}
		}
		return e
	}
}
