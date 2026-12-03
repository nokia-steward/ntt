// procedure_operation_rules.go checks the procedure-based communication
// operations (ETSI ES 201 873-1 clauses 22.3.2 to 22.3.6, A.1.6.4.2):
//
//   - a timeout exception is caught in the response and exception
//     handling part of a call only, on no port of an array, with no
//     from clause and no redirect (22.3.6 d);
//   - catching any exception assigns no value (22.3.6 e);
//   - a caught exception is of a type of the signature's exception list,
//     and the signature is in the out or inout list of the port's type
//     (22.3.6 b); its value is redirected to a variable of a compatible
//     type (22.3.6);
//   - the parameters redirected by getcall and getreply are parameters of
//     the signature, of types compatible with the variables (22.3.2 c);
//     a value redirect of getreply refers to no parameter (A.1.6.4.2);
//   - a reply gives every parameter, a value when the signature has a
//     return type and none otherwise, one of the return type, a specific
//     value (22.3.3 b, f, g).
package semantic

import (
	"fmt"

	"github.com/nokia/ntt/ttcn3"
	"github.com/nokia/ntt/ttcn3/syntax"
)

func (a *Analyzer) checkProcedureOpRules(tree *ttcn3.Tree, mod *syntax.Module) []Diagnostic {
	if tree == nil || mod == nil {
		return nil
	}
	m := typeModel{tree: tree, db: a.db()}
	var diags []Diagnostic
	add := func(n syntax.Node, code, msg string) {
		diags = append(diags, Diagnostic{Code: code, Severity: SeverityError, Message: msg, Node: n, Span: syntax.SpanOf(n)})
	}
	// The catch operations of the response and exception handling
	// parts of calls.
	inCall := map[*syntax.CallExpr]bool{}
	syntax.Inspect(mod, func(n syntax.Node) bool {
		if cs, ok := n.(*syntax.CallStmt); ok && cs.Body != nil {
			syntax.Inspect(cs.Body, func(n syntax.Node) bool {
				if c, ok := n.(*syntax.CallExpr); ok {
					inCall[c] = true
				}
				return true
			})
		}
		return true
	})
	syntax.Inspect(mod, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.CallExpr:
			switch portOpName(x) {
			case "catch":
				if isTimeoutCatch(x) && !inCall[x] {
					add(x, "catch-timeout-outside-call", "a timeout exception is caught in the response and exception handling part of a call only (ETSI 22.3.6 d)")
				}
				m.checkCatch(x, nil, add)
			case "reply":
				m.checkReply(x, add)
			}
		case *syntax.FromExpr:
			if c, ok := x.X.(*syntax.CallExpr); ok && portOpName(c) == "catch" && isTimeoutCatch(c) {
				add(x, "catch-timeout-any-from", "a timeout exception of a call is not caught by any from on a port array (ETSI 22.3.6)")
			}
		case *syntax.BinaryExpr:
			if c, ok := x.X.(*syntax.CallExpr); ok && x.Op != nil && x.Op.Kind() == syntax.FROM && portOpName(c) == "catch" && isTimeoutCatch(c) {
				add(x, "catch-timeout-criteria", "catching a timeout exception takes no from clause (ETSI 22.3.6)")
			}
		case *syntax.RedirectExpr:
			switch c := x.X.(type) {
			case *syntax.CallExpr:
				switch portOpName(c) {
				case "catch":
					if isTimeoutCatch(c) {
						add(x, "catch-timeout-criteria", "catching a timeout exception takes no assignment part (ETSI 22.3.6)")
					} else {
						m.checkCatch(c, x, add)
					}
				case "getcall", "getreply":
					m.checkParamRedirect(c, x, add)
				}
			case *syntax.SelectorExpr:
				if syntax.Name(c.Sel) == "catch" && x.ValueTok != nil {
					add(x, "catch-any-value", "the value of any exception caught is not assigned to a variable (ETSI 22.3.6 e)")
				}
			}
		}
		return true
	})
	return diags
}

// portOpName is the name of the port operation c calls, `p.catch(...)`'s
// "catch", or "".
func portOpName(c *syntax.CallExpr) string {
	if sel, ok := c.Fun.(*syntax.SelectorExpr); ok {
		return syntax.Name(sel.Sel)
	}
	return ""
}

// isTimeoutCatch reports whether c is `p.catch(timeout)`.
func isTimeoutCatch(c *syntax.CallExpr) bool {
	return c.Args != nil && len(c.Args.List) == 1 && syntax.Name(c.Args.List[0]) == "timeout"
}

// opSignature is the signature a procedure operation's first argument,
// `S` or `S:{...}`, names, and that argument's template, or nil.
func (m typeModel) opSignature(e syntax.Expr) (*syntax.SignatureDecl, syntax.Expr) {
	if ve, ok := e.(*syntax.ValueExpr); ok {
		e = ve.X
	}
	var body syntax.Expr
	if b, ok := e.(*syntax.BinaryExpr); ok && b.Op != nil && b.Op.Kind() == syntax.COLON {
		e, body = b.X, b.Y
	}
	return m.signatureNamed(m.tree, e), body
}

// checkCatch checks `p.catch(S, T:t)` and its redirect r.
func (m typeModel) checkCatch(c *syntax.CallExpr, r *syntax.RedirectExpr, add func(syntax.Node, string, string)) {
	if c.Args == nil || len(c.Args.List) != 2 {
		return
	}
	sig, _ := m.opSignature(c.Args.List[0])
	if sig == nil {
		return
	}
	if pt := m.procedurePortTypeOf(c); pt != nil && !portLists(pt, sig, syntax.OUT, syntax.INOUT) {
		add(c, "catch-signature-not-out", fmt.Sprintf(
			"%s is in no out or inout list of the port type %s (ETSI 22.3.6 b)", sig.Name, pt.Name))
	}
	if r != nil && r.ValueTok != nil {
		for _, v := range redirectList(r.Value) {
			b, ok := v.(*syntax.BinaryExpr)
			if !ok || b.Op == nil || b.Op.Kind() != syntax.ASSIGN {
				continue
			}
			de, ok := b.Y.(*syntax.DecodedExpr)
			if !ok {
				continue
			}
			if dm := fieldTemplate(c.Args.List[1], syntax.Name(de.X)); dm != nil {
				m.checkDecodedTarget(b.X, dm, add)
			}
		}
	}
	exc, ok := m.exceptionRoot(c.Args.List[1])
	if !ok || !exc.primitive() || sig.Exception == nil {
		return
	}
	listed := false
	for _, t := range sig.Exception.List {
		if r, ok := m.typeRoot(m.tree, t, 0); !ok || assignable(r, exc) {
			listed = true
		}
	}
	if !listed {
		add(c.Args.List[1], "catch-exception-type", fmt.Sprintf(
			"%s is no exception type of the signature %s (ETSI 22.3.6)", exc.kind, sig.Name))
		return
	}
	if r != nil && r.ValueTok != nil && len(r.Value) == 1 {
		if id, ok := r.Value[0].(*syntax.Ident); ok {
			if v, ok := m.varRoot(id); ok && v.primitive() && !assignable(v, exc) {
				add(id, "catch-value-redirect-type", fmt.Sprintf(
					"an exception of %s is redirected to %s, a variable of %s (ETSI 22.3.6)", exc.kind, id, v.kind))
			}
		}
	}
}

// exceptionRoot is the root type of the exception template e of a catch:
// `T:t`, or a literal.
func (m typeModel) exceptionRoot(e syntax.Expr) (rootType, bool) {
	if b, ok := e.(*syntax.BinaryExpr); ok && b.Op != nil && b.Op.Kind() == syntax.COLON {
		return m.typeRoot(m.tree, b.X, 0)
	}
	if k := literalKind(e); k != "" && k != "verdict" {
		return rootType{kind: k}, true
	}
	return rootType{}, false
}

// varRoot is the root type of the variable id declares.
func (m typeModel) varRoot(id *syntax.Ident) (rootType, bool) {
	t, tree := m.declType(id)
	if t == nil {
		return rootType{}, false
	}
	return m.typeRoot(tree, t, 0)
}

// checkParamRedirect checks the param redirect of getcall or getreply c.
func (m typeModel) checkParamRedirect(c *syntax.CallExpr, r *syntax.RedirectExpr, add func(syntax.Node, string, string)) {
	if c.Args == nil || len(c.Args.List) == 0 {
		return
	}
	sig, _ := m.opSignature(c.Args.List[0])
	if sig == nil || sig.Params == nil {
		return
	}
	op := portOpName(c)
	if op == "getreply" && r.ValueTok != nil {
		for _, v := range redirectList(r.Value) {
			if b, ok := v.(*syntax.BinaryExpr); ok && b.Op != nil && b.Op.Kind() == syntax.ASSIGN {
				if id, ok := b.Y.(*syntax.Ident); ok && hasParam(sig, id.String()) {
					add(id, "getreply-value-redirect-param", fmt.Sprintf(
						"%s is a parameter of %s, not a field of its return value (ETSI A.1.6.4.2)", id, sig.Name))
				}
			}
		}
	}
	if r.ParamTok == nil {
		return
	}
	// The parameters getcall redirects are the in and inout ones,
	// getreply's the out and inout ones (22.3.2, 22.3.4).
	var pars []*syntax.FormalPar
	for _, p := range sig.Params.List {
		if p == nil {
			continue
		}
		dir := syntax.IN
		if p.Direction != nil {
			dir = p.Direction.Kind()
		}
		if dir == syntax.INOUT || op == "getcall" && dir == syntax.IN || op == "getreply" && dir == syntax.OUT {
			pars = append(pars, p)
		}
	}
	params := redirectList(r.Param)
	positional := 0
	for _, e := range params {
		if b, ok := e.(*syntax.BinaryExpr); ok && b.Op != nil && b.Op.Kind() == syntax.ASSIGN {
			name := syntax.Name(b.Y)
			if de, ok := b.Y.(*syntax.DecodedExpr); ok {
				name = syntax.Name(de.X)
				if dm := paramTemplate(sig, c.Args.List[0], name); dm != nil {
					m.checkDecodedTarget(b.X, dm, add)
				}
			}
			if name != "" && !hasParam(sig, name) {
				add(b.Y, "param-redirect-unknown", fmt.Sprintf("%s is not a parameter of the signature %s (ETSI 22.3.2 c)", name, sig.Name))
			}
			continue
		}
		positional++
	}
	if positional != len(params) || positional != len(pars) {
		return
	}
	for i, e := range params {
		id, ok := e.(*syntax.Ident)
		if !ok {
			continue
		}
		v, ok := m.varRoot(id)
		if !ok || !v.primitive() {
			continue
		}
		if p, ok := m.typeRoot(m.tree, pars[i].Type, 0); ok && p.primitive() && !assignable(v, p) {
			add(id, "param-redirect-type", fmt.Sprintf(
				"the parameter %s of %s, of %s, is redirected to %s, a variable of %s (ETSI 22.3.2)", pars[i].Name, sig.Name, p.kind, id, v.kind))
		}
	}
}

// paramTemplate is the decmatch template the template arg of the
// signature sig gives its parameter name, or nil.
func paramTemplate(sig *syntax.SignatureDecl, arg syntax.Expr, name string) *syntax.DecmatchExpr {
	if ve, ok := arg.(*syntax.ValueExpr); ok {
		arg = ve.X
	}
	b, ok := arg.(*syntax.BinaryExpr)
	if !ok || b.Op == nil || b.Op.Kind() != syntax.COLON {
		return nil
	}
	cl, ok := b.Y.(*syntax.CompositeLiteral)
	if !ok || sig.Params == nil {
		return nil
	}
	for i, p := range sig.Params.List {
		if p == nil || p.Name == nil || p.Name.String() != name {
			continue
		}
		if len(cl.List) > 0 && isAssignNotation(cl.List[0]) {
			return fieldTemplate(b, name)
		}
		if i < len(cl.List) {
			dm, _ := cl.List[i].(*syntax.DecmatchExpr)
			return dm
		}
	}
	return nil
}

// fieldTemplate is the decmatch template the template `T:{...}` gives its
// field name in assignment notation, or nil.
func fieldTemplate(e syntax.Expr, name string) *syntax.DecmatchExpr {
	if b, ok := e.(*syntax.BinaryExpr); ok && b.Op != nil && b.Op.Kind() == syntax.COLON {
		e = b.Y
	}
	cl, ok := e.(*syntax.CompositeLiteral)
	if !ok {
		return nil
	}
	for _, x := range cl.List {
		b, ok := x.(*syntax.BinaryExpr)
		if ok && b.Op != nil && b.Op.Kind() == syntax.ASSIGN && syntax.Name(b.X) == name {
			dm, _ := b.Y.(*syntax.DecmatchExpr)
			return dm
		}
	}
	return nil
}

// checkDecodedTarget reports the variable v an implicitly decoded value
// is stored into when its type is not compatible with that of the
// decmatch template dm (22.3.2 m, 22.3.6 n).
func (m typeModel) checkDecodedTarget(v syntax.Expr, dm *syntax.DecmatchExpr, add func(syntax.Node, string, string)) {
	id, ok := v.(*syntax.Ident)
	if !ok {
		return
	}
	vr, ok := m.varRoot(id)
	if !ok {
		return
	}
	var dr rootType
	switch x := dm.X.(type) {
	case *syntax.BinaryExpr:
		if x.Op == nil || x.Op.Kind() != syntax.COLON {
			return
		}
		if dr, ok = m.typeRoot(m.tree, x.X, 0); !ok {
			return
		}
	case *syntax.Ident:
		defs := m.tree.LookupWithDB(x, m.db)
		if len(defs) != 1 {
			return
		}
		td, ok := defs[0].Node.(*syntax.TemplateDecl)
		if !ok || td.Type == nil {
			return
		}
		if dr, ok = m.typeRoot(defs[0].Tree, td.Type, 0); !ok {
			return
		}
	default:
		return
	}
	if !m.compatible(vr, dr, 0) {
		add(v, "decoded-target-type", fmt.Sprintf(
			"%s, of %s, stores what decmatch decodes into %s: the types are not compatible (ETSI 22.3.2 m, 22.3.6 n)", id, vr.kind, dr.kind))
	}
}

// redirectList is the entries of a value or param redirect list, the
// parenthesised ones unwrapped.
func redirectList(list []syntax.Expr) []syntax.Expr {
	if len(list) == 1 {
		if p, ok := list[0].(*syntax.ParenExpr); ok {
			return p.List
		}
	}
	return list
}

// checkReply checks `p.reply(S:{...} value v)`.
func (m typeModel) checkReply(c *syntax.CallExpr, add func(syntax.Node, string, string)) {
	if c.Args == nil || len(c.Args.List) == 0 {
		return
	}
	arg := c.Args.List[0]
	var value syntax.Expr
	if ve, ok := arg.(*syntax.ValueExpr); ok {
		value = ve.Y
	}
	sig, body := m.opSignature(arg)
	if sig == nil {
		return
	}
	switch {
	case sig.Return == nil && value != nil:
		add(value, "reply-value-without-return", fmt.Sprintf("the signature %s has no return type: its reply gives no value (ETSI 22.3.3 f)", sig.Name))
	case sig.Return != nil && value == nil:
		add(arg, "reply-without-value", fmt.Sprintf("the return value of %s is given in its reply with the value keyword (ETSI 22.3.3)", sig.Name))
	case value != nil && sig.Return.Type != nil:
		if r, ok := m.typeRoot(m.tree, sig.Return.Type, 0); ok && r.primitive() {
			v := unparen(value)
			if lit := literalKind(v); lit != "" && lit != "verdict" && !literalOfKind(lit, r.kind) {
				add(value, "reply-value-type", fmt.Sprintf("the return value %s of %s is no value of %s (ETSI 22.3.3 g)", sourceText(value), sig.Name, r.kind))
			} else if isMatchingMechanism(v) {
				add(value, "reply-value-not-specific", fmt.Sprintf("the return value %s of %s is a specific value (ETSI 22.3.3 g)", sourceText(value), sig.Name))
			}
		}
	}
	if cl, ok := body.(*syntax.CompositeLiteral); ok && sig.Params != nil && len(cl.List) > 0 && !isAssignNotation(cl.List[0]) && len(cl.List) < len(sig.Params.List) {
		add(cl, "reply-missing-parameters", fmt.Sprintf("the reply of %s gives %d of its %d parameters (ETSI 22.3.3 b)", sig.Name, len(cl.List), len(sig.Params.List)))
	}
}

// isMatchingMechanism reports whether e is ?, * or a pattern.
func isMatchingMechanism(e syntax.Expr) bool {
	switch x := e.(type) {
	case *syntax.ValueLiteral:
		return x.Tok != nil && (x.Tok.Kind() == syntax.ANY || x.Tok.Kind() == syntax.MUL)
	case *syntax.PatternExpr:
		return true
	}
	return false
}

// procedurePortTypeOf is the procedure-based port type of the port c operates on,
// `p.catch(...)`'s p: the type of the one port instance of that name the
// module's component types declare, or nil.
func (m typeModel) procedurePortTypeOf(c *syntax.CallExpr) *syntax.PortTypeDecl {
	sel, ok := c.Fun.(*syntax.SelectorExpr)
	if !ok {
		return nil
	}
	id, ok := sel.X.(*syntax.Ident)
	if !ok {
		return nil
	}
	var types []syntax.Expr
	syntax.Inspect(m.tree.Root, func(n syntax.Node) bool {
		vd, ok := n.(*syntax.ValueDecl)
		if !ok || vd.KindTok == nil || vd.KindTok.Kind() != syntax.PORT {
			return true
		}
		for _, d := range vd.Decls {
			if d != nil && d.Name != nil && d.Name.String() == id.String() {
				types = append(types, vd.Type)
			}
		}
		return true
	})
	if len(types) != 1 {
		return nil
	}
	defs := m.tree.LookupWithDB(types[0], m.db)
	if len(defs) != 1 {
		return nil
	}
	pt, _ := defs[0].Node.(*syntax.PortTypeDecl)
	if pt == nil || pt.KindTok == nil || pt.KindTok.Kind() != syntax.PROCEDURE {
		return nil
	}
	return pt
}

// portLists reports whether the port type pt lists sig in a list of one
// of the kinds.
func portLists(pt *syntax.PortTypeDecl, sig *syntax.SignatureDecl, kinds ...syntax.Kind) bool {
	for _, at := range pt.Attrs {
		a, ok := at.(*syntax.PortAttribute)
		if !ok || a.KindTok == nil {
			continue
		}
		for _, k := range kinds {
			if a.KindTok.Kind() != k {
				continue
			}
			for _, t := range a.Types {
				if syntax.Name(t) == sig.Name.String() {
					return true
				}
			}
		}
	}
	return false
}
