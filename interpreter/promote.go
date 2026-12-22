package interpreter

import (
	"sync"
	"sync/atomic"

	"github.com/nokia/ntt/runtime"
	"github.com/nokia/ntt/ttcn3/syntax"
)

// embeddingSeen records that a record or set type with an embedded
// field was declared: without one, no field reference is promoted.
var embeddingSeen atomic.Bool

// noteEmbedding sets embeddingSeen when st has an embedded field.
func noteEmbedding(st *syntax.StructTypeDecl) {
	for _, f := range st.Fields {
		if f != nil && f.EmbeddedName() != nil {
			embeddingSeen.Store(true)
			return
		}
	}
}

// promotedSelectors caches, per field reference, the reference through
// the embedded fields it stands for, or the reference itself.
var promotedSelectors sync.Map // map[*syntax.SelectorExpr]*syntax.SelectorExpr

// promoted is the reference e with each field reference to a promoted
// field written out through the embedded fields it is promoted from:
// `a.b` is `a.B.b` when the record type of a embeds B, which has a field
// b, and has no field b of its own (6.2.1.4). A name that two embedded
// fields at the same depth promote is not promoted.
func promoted(e syntax.Expr, env runtime.Scope) syntax.Expr {
	if !embeddingSeen.Load() {
		return e
	}
	switch x := e.(type) {
	case *syntax.ParenExpr:
		if len(x.List) == 1 {
			if p := promoted(x.List[0], env); p != x.List[0] {
				return p
			}
		}
	case *syntax.IndexExpr:
		if p := promoted(x.X, env); p != x.X {
			return &syntax.IndexExpr{X: p, LBrack: x.LBrack, Index: x.Index, RBrack: x.RBrack}
		}
	case *syntax.SelectorExpr:
		if c, ok := promotedSelectors.Load(x); ok {
			return c.(*syntax.SelectorExpr)
		}
		recv := promoted(x.X, env)
		td := lvalueTypeDesc(recv, env)
		out := x
		if recv != x.X {
			out = &syntax.SelectorExpr{X: recv, Dot: x.Dot, Sel: x.Sel}
		}
		if path, known := promotionPath(td, syntax.Name(x.Sel), env); len(path) > 0 {
			via := recv
			for _, name := range path {
				via = &syntax.SelectorExpr{X: via, Dot: x.Dot, Sel: &syntax.Ident{Tok: nameTok(name)}}
			}
			out = &syntax.SelectorExpr{X: via, Dot: x.Dot, Sel: x.Sel}
			promotedSelectors.Store(x, out)
		} else if known {
			promotedSelectors.Store(x, out)
		}
		return out
	}
	return e
}

// promotionPath is the embedded fields of the record or set type td, the
// first first, through which its field name is promoted, or nil when it
// is a field of td's own or no unique promoted one. known reports whether
// td's fields were looked at.
func promotionPath(td *runtime.TypeDesc, name string, env runtime.Scope) (path []string, known bool) {
	st := structDeclOf(td)
	if st == nil || name == "" {
		return nil, false
	}
	if hasOwnField(st, name) {
		return nil, true
	}
	type level struct {
		td   *runtime.TypeDesc
		path []string
	}
	queue := []level{{td, nil}}
	for depth := 0; depth < 8 && len(queue) > 0; depth++ {
		var next []level
		var found [][]string
		for _, l := range queue {
			st := structDeclOf(l.td)
			if st == nil {
				continue
			}
			for _, f := range st.Fields {
				id := f.EmbeddedName()
				if id == nil {
					continue
				}
				ftd := fieldTypeDesc(f, env)
				fst := structDeclOf(ftd)
				if fst == nil {
					continue
				}
				p := append(append([]string(nil), l.path...), id.String())
				if hasOwnField(fst, name) {
					found = append(found, p)
				}
				next = append(next, level{ftd, p})
			}
		}
		switch len(found) {
		case 0:
			queue = next
		case 1:
			return found[0], true
		default:
			return nil, true
		}
	}
	return nil, true
}

// hasOwnField reports whether the record or set st declares a field
// name, a named or an embedded one.
func hasOwnField(st *syntax.StructTypeDecl, name string) bool {
	for _, f := range st.Fields {
		if f == nil {
			continue
		}
		if f.Name != nil && f.Name.String() == name {
			return true
		}
		if id := f.EmbeddedName(); id != nil && id.String() == name {
			return true
		}
	}
	return false
}
