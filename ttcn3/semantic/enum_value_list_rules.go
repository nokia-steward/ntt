// enum_value_list_rules.go checks the integer values and ranges assigned
// to the enumerated values of a type, in a V4 module (ETSI ES 201 873-1
// clause 6.2.4, A.1.6.1.1):
//
//   - each is statically bound and evaluates to an integer: no float, no
//     call of rnd or of a user-defined function;
//   - the values and ranges of all enumerated values of a type are
//     distinct: no range overlaps another or holds another's value (equal
//     single values are enum-duplicate-value's).
package semantic

import (
	"fmt"

	"github.com/nokia/ntt/ttcn3/syntax"
)

func (a *Analyzer) checkEnumValueListRules(mod *syntax.Module) []Diagnostic {
	if mod == nil || mod.Edition() != syntax.V4 {
		return nil
	}
	funcs := map[string]bool{}
	syntax.Inspect(mod, func(n syntax.Node) bool {
		if f, ok := n.(*syntax.FuncDecl); ok && f.Name != nil {
			funcs[f.Name.String()] = true
		}
		return true
	})
	var diags []Diagnostic
	add := func(n syntax.Node, code, msg string) {
		diags = append(diags, Diagnostic{Code: code, Severity: SeverityError, Message: msg, Node: n, Span: syntax.SpanOf(n)})
	}
	syntax.Inspect(mod, func(n syntax.Node) bool {
		ed, ok := n.(*syntax.EnumTypeDecl)
		if !ok || ed.Name == nil {
			return true
		}
		type owned struct {
			r       intRange
			isRange bool
			name    string
			node    syntax.Node
		}
		var seen []owned
		for _, e := range ed.Enums {
			ce, ok := e.(*syntax.CallExpr)
			if !ok || ce.Args == nil {
				continue
			}
			name := syntax.Name(ce.Fun)
			for _, arg := range ce.Args.List {
				if k := literalKind(unparen(arg)); k == "float" {
					add(arg, "enum-value-not-integer", fmt.Sprintf("%s of %s evaluates to no integer (ETSI 6.2.4)", sourceText(arg), name))
					continue
				}
				if call := nonStaticCall(arg, funcs); call != "" {
					add(arg, "enum-value-not-static", fmt.Sprintf("%s of %s calls %s: it is not statically bound (ETSI 6.2.4, A.1.6.1.1)", sourceText(arg), name, call))
					continue
				}
				r, isRange, ok := enumIntRange(arg)
				if !ok {
					continue
				}
				for _, o := range seen {
					if o.name != name && (isRange || o.isRange) && r.lo <= o.r.hi && o.r.lo <= r.hi {
						add(arg, "enum-values-overlap", fmt.Sprintf(
							"%s of %s overlaps %s of %s in %s (ETSI 6.2.4)", sourceText(arg), name, sourceText(o.node), o.name, ed.Name))
						break
					}
				}
				seen = append(seen, owned{r, isRange, name, arg})
			}
		}
		return true
	})
	return diags
}

// enumIntRange is the integers the literal e or literal range `lo ..
// hi` stands for.
func enumIntRange(e syntax.Expr) (intRange, bool, bool) {
	if b, ok := unparen(e).(*syntax.BinaryExpr); ok && b.Op != nil && b.Op.Kind() == syntax.RANGE {
		lo, lok := signedIntLiteral(b.X)
		hi, hok := signedIntLiteral(b.Y)
		return intRange{lo, hi}, true, lok && hok
	}
	v, ok := signedIntLiteral(unparen(e))
	return intRange{v, v}, false, ok
}

// nonStaticCall names a call in e of rnd or of a function of the module,
// or "".
func nonStaticCall(e syntax.Expr, funcs map[string]bool) string {
	found := ""
	syntax.Inspect(e, func(n syntax.Node) bool {
		if c, ok := n.(*syntax.CallExpr); ok && found == "" {
			if name := syntax.Name(c.Fun); name == "rnd" || funcs[name] {
				found = name
			}
		}
		return found == ""
	})
	return found
}
