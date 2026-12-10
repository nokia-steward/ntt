package interpreter

import (
	"github.com/nokia/ntt/builtins"
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3/syntax"
)

// subtypeError is the error of v, stored in a definition of the type
// typeName, not being a value of it: one its list, range or pattern
// subtyping does not match, or whose length its length restriction does
// not allow (6.1.2, 6.2.13), the restrictions of the types it is a
// subtype of included. Of a template only the length is looked at, and
// of a value still being built element by element (partial) only the
// upper bound of the length. nil when v is a value of the type, is not
// completely initialised, or the type cannot be told.
func subtypeError(typeName string, v runtime.Object, template, partial bool, env runtime.Scope) runtime.Object {
	if typeName == "" || v == nil || v == runtime.Undefined {
		return nil
	}
	td := lookupTypeDesc(typeName, env)
	if !restricted(td, env) || (!template && !partial && !completelyInitialised(v, td, env)) {
		return nil
	}
	for depth := 0; td != nil && depth < 8; depth++ {
		home := td.Home
		if home == nil {
			home = env
		}
		for _, l := range []*syntax.LengthExpr{td.Length, listSpecLength(td.Spec)} {
			if l == nil {
				continue
			}
			lo, hi, ok := evalLengthBounds(l.Size, home)
			if !ok {
				continue
			}
			k, ok := lengthOfStored(v)
			if !ok {
				continue
			}
			if (k < lo && !partial) || (hi >= 0 && k > hi) {
				return runtime.Errorf("%s has %d elements or characters, which the length restriction of type %s does not allow (ETSI 6.1.2.4, 6.2.13.1)", v.Inspect(), k, td.Name)
			}
		}
		if c := td.Constraint; c != nil && !template && !partial {
			if in, known := inValueList(v, c, home); known && !in {
				return runtime.Errorf("%s is not a value of type %s (ETSI 6.1.2, 6.2.13.2)", v.Inspect(), td.Name)
			}
		}
		if td.Underlying == "" || td.Underlying == td.Name {
			break
		}
		td = underlyingTypeDesc(td, home)
	}
	return nil
}

// restricted reports whether td, or a type it is a subtype of, has a
// list, range, pattern or length subtyping.
func restricted(td *runtime.TypeDesc, env runtime.Scope) bool {
	for depth := 0; td != nil && depth < 8; depth++ {
		if td.Constraint != nil || td.Length != nil || listSpecLength(td.Spec) != nil {
			return true
		}
		if td.Underlying == "" || td.Underlying == td.Name {
			return false
		}
		home := td.Home
		if home == nil {
			home = env
		}
		td = underlyingTypeDesc(td, home)
	}
	return false
}

// inValueList reports whether v is matched by an entry of the list,
// range or pattern subtyping c: a value, range or pattern; a type,
// whose values all are (6.1.2.2); or a record or set value in
// assignment notation, which restricts the fields it names only
// (6.2.13.2). known is false when an entry cannot be evaluated.
func inValueList(v runtime.Object, c *syntax.ParenExpr, env runtime.Scope) (in, known bool) {
	// A map value written in the list is not evaluated as one here.
	if _, ok := v.(*runtime.Map); ok {
		return false, false
	}
	for _, e := range c.List {
		if td := lookupTypeDesc(typeRefName(e), env); td != nil {
			if subtypeError(td.Name, v, false, false, env) == nil {
				return true, true
			}
			continue
		}
		if cl, ok := e.(*syntax.CompositeLiteral); ok && namedFields(cl) {
			if fieldsMatch(v, cl, env) {
				return true, true
			}
			continue
		}
		tmpl := eval(e, env)
		if runtime.IsError(tmpl) {
			return false, false
		}
		if b, ok := builtins.Match(v, tmpl).(runtime.Bool); ok && b.Bool() {
			return true, true
		}
	}
	return false, true
}

// typeRefName is the name e refers to when it is a reference, or "".
func typeRefName(e syntax.Expr) string {
	switch e.(type) {
	case *syntax.Ident, *syntax.SelectorExpr:
		return syntax.Name(e)
	}
	return ""
}

// namedFields reports whether cl is written in assignment notation.
func namedFields(cl *syntax.CompositeLiteral) bool {
	for _, e := range cl.List {
		if b, ok := e.(*syntax.BinaryExpr); !ok || b.Op == nil || b.Op.Kind() != syntax.ASSIGN {
			return false
		}
	}
	return len(cl.List) > 0
}

// fieldsMatch reports whether each field cl names of the record or set
// v is matched by the template cl gives it.
func fieldsMatch(v runtime.Object, cl *syntax.CompositeLiteral, env runtime.Scope) bool {
	rec, ok := v.(*runtime.Record)
	if !ok {
		return false
	}
	for _, e := range cl.List {
		b := e.(*syntax.BinaryExpr)
		fv, ok := rec.Get(syntax.Name(b.X))
		if !ok {
			return false
		}
		tmpl := eval(b.Y, env)
		if runtime.IsError(tmpl) {
			return false
		}
		if m, ok := builtins.Match(fv, tmpl).(runtime.Bool); !ok || !m.Bool() {
			return false
		}
	}
	return true
}

// lengthOfStored is the number of elements or characters of v, a value
// or a template list.
func lengthOfStored(v runtime.Object) (int, bool) {
	if l, ok := v.(*runtime.List); ok {
		return len(l.Elements), true
	}
	n, ok := builtins.Lengthof(v).(runtime.Int)
	if !ok {
		return 0, false
	}
	return int(n.Int64()), true
}

// listSpecLength is the length restriction of a `record length(...) of`
// or `set length(...) of` type specification, or nil.
func listSpecLength(spec syntax.TypeSpec) *syntax.LengthExpr {
	if l, ok := spec.(*syntax.ListSpec); ok {
		return l.Length
	}
	return nil
}

// assignedSubtypeError is subtypeError for the definition an assignment
// to lhs stores into, looked at whole once assigned; an element of it
// assigned is part of a value being built (partial).
func assignedSubtypeError(lhs syntax.Expr, env runtime.Scope) runtime.Object {
	root, partial := lhs, false
	for {
		switch x := root.(type) {
		case *syntax.SelectorExpr:
			root = x.X
			continue
		case *syntax.IndexExpr:
			root, partial = x.X, true
			continue
		}
		break
	}
	id, ok := root.(*syntax.Ident)
	if !ok {
		return nil
	}
	v, ok := env.Get(id.String())
	if !ok {
		return nil
	}
	return subtypeError(declaredTypeName(env, id.String()), v, declaredTemplate(root, env), partial, env)
}

// underlyingTypeDesc is the type td is a subtype of: a type by its name,
// or the type of a field of a record, set or union type, `type T.f S`,
// whose subtyping S keeps (6.2.1.1, 6.2.2, 6.2.5.1). nil when there is
// none.
func underlyingTypeDesc(td *runtime.TypeDesc, env runtime.Scope) *runtime.TypeDesc {
	if u := lookupTypeDesc(td.Underlying, env); u != nil {
		return u
	}
	ref, ok := td.Spec.(*syntax.RefSpec)
	if !ok {
		return nil
	}
	return fieldRefTypeDesc(ref.X, env, 0)
}

// fieldRefTypeDesc is the type e names, a type or a field of one, `T.f`
// or `T.f.g`: of a field, its type with the field's own subtyping.
func fieldRefTypeDesc(e syntax.Expr, env runtime.Scope, depth int) *runtime.TypeDesc {
	sel, ok := e.(*syntax.SelectorExpr)
	if !ok || depth > 8 {
		return lookupTypeDesc(syntax.Name(e), env)
	}
	base := fieldRefTypeDesc(sel.X, env, depth+1)
	st := structTypeDecl(base, env)
	if st == nil {
		return nil
	}
	name := syntax.Name(sel.Sel)
	for _, f := range st.Fields {
		if f == nil || fieldName(f) != name {
			continue
		}
		home := base.Home
		if home == nil {
			home = env
		}
		return &runtime.TypeDesc{
			Name:       syntax.Name(e),
			Underlying: fieldTypeName(f),
			Constraint: f.ValueConstraint,
			Length:     f.LengthConstraint,
			Spec:       f.Type,
			Home:       home,
		}
	}
	return nil
}
