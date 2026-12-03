package interpreter

import (
	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3/syntax"
)

// unionDefaultField is the @default alternative of the union type td, or
// nil.
func unionDefaultField(td *runtime.TypeDesc) *syntax.Field {
	st := structDeclOf(td)
	if st == nil || st.KindTok == nil || st.KindTok.Kind() != syntax.UNION {
		return nil
	}
	for _, f := range st.Fields {
		if f != nil && f.DefaultTok != nil && f.Name != nil {
			return f
		}
	}
	return nil
}

// chosenAlternative is the name of the one field rec, a union value,
// holds, or "".
func chosenAlternative(rec *runtime.Record) string {
	name := ""
	for n, v := range rec.Fields {
		if v == nil || v == runtime.Undefined {
			continue
		}
		if name != "" {
			return ""
		}
		name = n
	}
	return name
}

// unionHasAlternative reports whether td is a union type with an
// alternative of the name and the type of the alternative alt (6.3.2.4,
// rule 1).
func unionHasAlternative(td *runtime.TypeDesc, alt *syntax.Field) bool {
	st := structDeclOf(td)
	if st == nil || st.KindTok == nil || st.KindTok.Kind() != syntax.UNION {
		return false
	}
	for _, f := range st.Fields {
		if f != nil && fieldName(f) == fieldName(alt) && fieldTypeName(f) == fieldTypeName(alt) {
			return true
		}
	}
	return false
}

// unionDefaultValue is val, a value of the type of rhs, as the value of
// the variable of the type dstName, dst its descriptor, it is assigned to
// (6.3.2.4): a union value whose @default alternative is chosen, which
// the target union has no alternative of the name of, is the value of
// that alternative, along the default alternatives (rules 1, 2); a value
// assigned to a union with a default alternative is that alternative's.
func unionDefaultValue(val runtime.Object, rhs syntax.Expr, dstName string, dst *runtime.TypeDesc, env runtime.Scope) runtime.Object {
	if dstName == "" {
		return val
	}
	src := lvalueTypeDesc(rhs, env)
	for depth := 0; depth < 8; depth++ {
		df := unionDefaultField(src)
		rec, ok := val.(*runtime.Record)
		if df == nil || !ok || dst == src {
			break
		}
		alt := chosenAlternative(rec)
		if alt != fieldName(df) || unionHasAlternative(dst, df) {
			break
		}
		val = rec.Fields[alt]
		src = fieldTypeDesc(df, env)
	}
	if unionDefaultField(dst) != nil {
		val = coerceToUnionDefault(val, dst, env)
	}
	return val
}
