// definition_form_rules.go checks the form of module definitions (ETSI
// ES 201 873-1 clauses 6.2.5, 6.2.16, 8.1, 8.2, 16.1.3, 16.1.5, 27):
//
//   - a module gives at most one core language string, and at most one
//     string of each extension package (8.1 a, b);
//   - group identifiers are unique among the top-level groups and among
//     the subgroups of one group (8.2.2); groups are public only (8.2.2 b,
//     8.2.5), friend module declarations private only (8.2.4 a);
//   - an external function has no runs on, mtc or system clause
//     (16.1.3), a control function no mtc or system clause (16.1.5),
//     the module control function is public (16.1.5 f);
//   - a return clause names no open type `any` (6.2.16);
//   - a union type has at most one default alternative, and no other
//     alternative of the name of a field of the default alternative
//     (6.2.5.0 a);
//   - a data type, port type, signature or import has no optional
//     attribute, and a definition at most one optional and one display
//     attribute; the encode attributes of one definition all have the
//     override modifier or none do (27.2 b, 27.3 a, 27.7 a, b).
package semantic

import (
	"fmt"
	"strings"

	"github.com/nokia/ntt/ttcn3"
	"github.com/nokia/ntt/ttcn3/syntax"
)

func (a *Analyzer) checkDefinitionFormRules(tree *ttcn3.Tree, mod *syntax.Module) []Diagnostic {
	if tree == nil || mod == nil {
		return nil
	}
	m := typeModel{tree: tree, db: a.db()}
	var diags []Diagnostic
	add := func(n syntax.Node, code, msg string) {
		diags = append(diags, Diagnostic{Code: code, Severity: SeverityError, Message: msg, Node: n, Span: syntax.SpanOf(n)})
	}
	checkLanguages(mod, add)
	checkGroups(mod.Defs, add)
	syntax.Inspect(mod, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.ModuleDef:
			checkDefVisibility(x, add)
		case *syntax.FuncDecl:
			checkFunctionClauses(x, add)
		case *syntax.StructTypeDecl:
			if x.KindTok != nil && x.KindTok.Kind() == syntax.UNION {
				m.checkUnionDefaults(x, add)
			}
			checkAttributes(x.With, true, "type", add)
		case *syntax.SubTypeDecl:
			checkAttributes(x.With, true, "type", add)
		case *syntax.EnumTypeDecl:
			checkAttributes(x.With, true, "type", add)
		case *syntax.SignatureDecl:
			checkAttributes(x.With, true, "signature", add)
		case *syntax.ImportDecl:
			checkAttributes(x.With, true, "import", add)
		case *syntax.TemplateDecl:
			checkAttributes(x.With, false, "", add)
		case *syntax.ValueDecl:
			checkAttributes(x.With, false, "", add)
		}
		return true
	})
	return diags
}

// checkLanguages reports a module giving more than one core language
// string, or more than one string of an extension package (8.1 a, b).
func checkLanguages(mod *syntax.Module, add func(syntax.Node, string, string)) {
	if mod.Language == nil {
		return
	}
	seen := map[string]bool{}
	for _, t := range mod.Language.List {
		s, err := syntax.Unquote(t.String())
		if err != nil {
			continue
		}
		// "TTCN-3:2018 Object-Oriented": the package is what follows
		// the edition; the core language string has none.
		pkg := "core language"
		if i := strings.IndexByte(s, ' '); i >= 0 && strings.HasPrefix(s, "TTCN-3:") {
			pkg = strings.TrimSpace(s[i+1:])
		} else if !strings.HasPrefix(s, "TTCN-3:") {
			continue
		}
		if seen[pkg] {
			add(t, "module-language-twice", fmt.Sprintf("the module gives more than one language string of the %s (ETSI 8.1)", pkg))
		}
		seen[pkg] = true
	}
}

// checkGroups reports group identifiers that are not unique among the
// groups defs holds, recursively (8.2.2).
func checkGroups(defs []*syntax.ModuleDef, add func(syntax.Node, string, string)) {
	seen := map[string]bool{}
	for _, d := range defs {
		g, ok := d.Def.(*syntax.GroupDecl)
		if !ok || g.Name == nil {
			continue
		}
		if seen[g.Name.String()] {
			add(g.Name, "group-name-not-unique", fmt.Sprintf("the group identifier %s is not unique among its sibling groups (ETSI 8.2.2)", g.Name))
		}
		seen[g.Name.String()] = true
		checkGroups(g.Defs, add)
	}
}

// checkDefVisibility reports a group not public and a friend module
// declaration not private (8.2.2 b, 8.2.4 a, 8.2.5).
func checkDefVisibility(d *syntax.ModuleDef, add func(syntax.Node, string, string)) {
	if d.Visibility == nil {
		return
	}
	v := d.Visibility.Kind()
	switch x := d.Def.(type) {
	case *syntax.GroupDecl:
		if v != syntax.PUBLIC {
			add(d.Visibility, "group-visibility", fmt.Sprintf("group %s is %s; groups are public only (ETSI 8.2.2, 8.2.5)", x.Name, d.Visibility))
		}
	case *syntax.FriendDecl:
		if v != syntax.PRIVATE {
			add(d.Visibility, "friend-module-visibility", fmt.Sprintf("a friend module declaration is %s; it is private only (ETSI 8.2.4, 8.2.5)", d.Visibility))
		}
	case *syntax.FuncDecl:
		// The function control is the module's execution entry point;
		// another control function may be private when control calls it.
		if v != syntax.PUBLIC && isControlFunction(x) && syntax.Name(x.Name) == "control" {
			add(d.Visibility, "control-function-visibility", fmt.Sprintf("the module control function is %s; as an execution entry point it is public (ETSI 16.1.5 f)", d.Visibility))
		}
	}
}

// checkFunctionClauses reports the clauses an external or a control
// function has not, and a return clause naming the open type any.
func checkFunctionClauses(f *syntax.FuncDecl, add func(syntax.Node, string, string)) {
	if f.Name == nil {
		return
	}
	var clauses []syntax.Node
	if f.RunsOn != nil {
		clauses = append(clauses, f.RunsOn)
	}
	if f.Mtc != nil {
		clauses = append(clauses, f.Mtc)
	}
	if f.System != nil {
		clauses = append(clauses, f.System)
	}
	if f.External != nil {
		for _, c := range clauses {
			add(c, "external-function-clause", fmt.Sprintf("external function %s has no runs on, mtc or system clause (ETSI 16.1.3)", f.Name))
		}
	}
	if f.Modif != nil && f.Modif.String() == "@control" {
		if f.Mtc != nil {
			add(f.Mtc, "control-function-clause", fmt.Sprintf("control function %s has no mtc clause (ETSI 16.1.5)", f.Name))
		}
		if f.System != nil {
			add(f.System, "control-function-clause", fmt.Sprintf("control function %s has no system clause (ETSI 16.1.5)", f.Name))
		}
	}
	if f.Return != nil && f.Return.Type != nil && syntax.Name(f.Return.Type) == "any" {
		add(f.Return.Type, "return-open-type", fmt.Sprintf("the return clause of %s names the open type any (ETSI 6.2.16)", f.Name))
	}
}

// checkUnionDefaults reports a second default alternative, and an
// alternative of the name of a field of the default alternative's type
// (6.2.5.0 a).
func (m typeModel) checkUnionDefaults(u *syntax.StructTypeDecl, add func(syntax.Node, string, string)) {
	var def *syntax.Field
	for _, f := range u.Fields {
		if f == nil || f.DefaultTok == nil {
			continue
		}
		if def != nil {
			add(f, "union-default-twice", fmt.Sprintf("union %s has more than one default alternative (ETSI 6.2.5.0)", u.Name))
			continue
		}
		def = f
	}
	if def == nil {
		return
	}
	root, ok := m.typeRoot(m.tree, typeSpecExpr(def.Type), 0)
	if !ok || root.decl == nil || root.kind == "union" {
		return
	}
	for _, f := range u.Fields {
		if f == nil || f == def || f.Name == nil {
			continue
		}
		if fieldNamed(root.decl.Fields, f.Name.String()) != nil {
			add(f.Name, "union-effective-field-twice", fmt.Sprintf(
				"%s is already an effective field of union %s, a field of its default alternative %s (ETSI 6.2.5.0 a)", f.Name, u.Name, def.Name))
		}
	}
}

// checkAttributes reports, of the with clause w of a definition, an
// optional attribute where forbidden is set (of a kind of definition
// that has none), a second optional or display attribute of the
// definition, and encode attributes with and without override (27.2 b,
// 27.3 a, 27.7 a, b).
func checkAttributes(w *syntax.WithSpec, forbidden bool, kind string, add func(syntax.Node, string, string)) {
	if w == nil {
		return
	}
	count := map[syntax.Kind]int{}
	var encodes []*syntax.WithStmt
	for _, s := range w.List {
		if s == nil || s.KindTok == nil || len(s.List) > 0 {
			// One with field references applies to the fields.
			continue
		}
		k := s.KindTok.Kind()
		switch k {
		case syntax.OPTIONAL:
			if forbidden {
				add(s, "optional-attribute-forbidden", fmt.Sprintf("a %s has no optional attribute (ETSI 27.7 a)", kind))
				continue
			}
			if count[k]++; count[k] > 1 {
				add(s, "optional-attribute-twice", "a definition has at most one optional attribute (ETSI 27.7 b)")
			}
		case syntax.DISPLAY:
			if count[k]++; count[k] > 1 {
				add(s, "display-attribute-twice", "a definition has at most one display attribute (ETSI 27.3 a)")
			}
		case syntax.ENCODE:
			encodes = append(encodes, s)
		}
	}
	for _, s := range encodes[min(1, len(encodes)):] {
		if (s.Override == nil) != (encodes[0].Override == nil) {
			add(s, "encode-modifier-differs", "the encode attributes of a definition all have the same modifier (ETSI 27.2 b)")
		}
	}
}
