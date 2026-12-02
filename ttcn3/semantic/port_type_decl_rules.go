// port_type_decl_rules.go checks port type definitions (ETSI ES 201
// 873-1 clauses 6.2.9 and 14):
//
//   - a port type binds at most one address type, and has at most one map and one
//     unmap parameter list (6.2.9 a-c), whose parameters are value
//     parameters (6.2.9);
//   - a procedure-based port lists signatures, not types (14); in a module
//     without imports, a name it lists is a signature defined in the
//     module (14).
package semantic

import (
	"fmt"

	"github.com/nokia/ntt/ttcn3"
	"github.com/nokia/ntt/ttcn3/syntax"
)

func (a *Analyzer) checkPortTypeDeclRules(tree *ttcn3.Tree, mod *syntax.Module) []Diagnostic {
	if tree == nil || mod == nil {
		return nil
	}
	m := typeModel{tree: tree, db: a.db()}
	imports := moduleImports(mod)
	var diags []Diagnostic
	add := func(n syntax.Node, code, msg string) {
		diags = append(diags, Diagnostic{Code: code, Severity: SeverityError, Message: msg, Node: n, Span: syntax.SpanOf(n)})
	}
	syntax.Inspect(mod, func(n syntax.Node) bool {
		d, ok := n.(*syntax.PortTypeDecl)
		if !ok || d.Name == nil {
			return true
		}
		// A port type without its kind is a message port, as in V5
		// (TR 104 081 6.5.4).
		kind := syntax.MESSAGE
		if d.KindTok != nil {
			kind = d.KindTok.Kind()
		}
		count := map[string]int{}
		for _, at := range d.Attrs {
			switch x := at.(type) {
			case *syntax.PortAttribute:
				if x.KindTok == nil {
					continue
				}
				if x.KindTok.Kind() == syntax.ADDRESS {
					if count["address"]++; count["address"] > 1 {
						add(x, "port-type-address-twice", fmt.Sprintf("port type %s binds more than one address type (ETSI 6.2.9 a)", d.Name))
					}
					continue
				}
				if kind != syntax.PROCEDURE {
					continue
				}
				for _, t := range x.Types {
					m.checkProcedurePortEntry(d, t, imports, add)
				}
			case *syntax.PortMapAttribute:
				if x.MapTok == nil {
					continue
				}
				what := x.MapTok.String()
				if count[what]++; count[what] > 1 {
					add(x, "port-type-param-list-twice", fmt.Sprintf("port type %s has more than one %s parameter list (ETSI 6.2.9)", d.Name, what))
				}
				if x.Params != nil {
					for _, p := range x.Params.List {
						if p != nil && p.TemplateRestriction != nil {
							add(p, "port-type-param-not-value", fmt.Sprintf(
								"the %s parameter %s of port type %s is a template parameter; they are value parameters (ETSI 6.2.9)", what, p.Name, d.Name))
						}
					}
				}
			}
		}
		return true
	})
	return diags
}

// checkProcedurePortEntry reports an entry t of the in, out or inout list
// of the procedure-based port type d that is no signature.
func (m typeModel) checkProcedurePortEntry(d *syntax.PortTypeDecl, t syntax.Expr, imports bool, add func(syntax.Node, string, string)) {
	if _, ok := m.typeRoot(m.tree, t, 0); ok {
		add(t, "procedure-port-lists-type", fmt.Sprintf(
			"the procedure-based port type %s lists the type %s; it lists signatures (ETSI 14)", d.Name, sourceText(t)))
		return
	}
	id, ok := t.(*syntax.Ident)
	if !ok || imports {
		return
	}
	if len(m.tree.LookupWithDB(id, m.db)) == 0 {
		add(t, "procedure-port-unknown-signature", fmt.Sprintf(
			"%s, listed by the procedure-based port type %s, is no signature defined (ETSI 14)", id, d.Name))
	}
}

// moduleImports reports whether mod imports from another module.
func moduleImports(mod *syntax.Module) bool {
	found := false
	syntax.Inspect(mod, func(n syntax.Node) bool {
		if _, ok := n.(*syntax.ImportDecl); ok {
			found = true
		}
		return !found
	})
	return found
}
