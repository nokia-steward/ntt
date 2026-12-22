// scope_visibility_rules.go reports a reference to a local definition from
// outside the scope unit that declares it (ETSI ES 201 873-1 clause 5.2):
// a variable, constant, template, timer or formal parameter of a function,
// altstep, test case or block is visible only there and in the scope units
// it contains, so a lower scope unit's definition is not visible in a
// higher one or a sibling (5.2.0), nor a variable of an if, select or for
// header outside the statement (19.2, 19.3).
//
// The field identifiers of a record, set or union are local to it (6.2.1,
// 6.2.5): a field name used on its own, outside a field reference, an
// assignment notation or a select union case, refers to nothing.
//
// A module's definitions are visible in another module only through an
// import statement, whether both are in the same file or not (8.2.3.1):
// one that names it, by kind, name or group, and does not except it. A
// private definition is visible in no other module (8.2.5), and what a
// module imports is not visible in the modules importing it, unless they
// import its import statements and these are not private (8.2.3.7).
//
// The rule fires only for an identifier that resolves to no definition and
// is the name of a local definition or of a field elsewhere in the module,
// or of a definition of a module of the suite that the module does not
// import at all: an unknown name may be predefined, an operation keyword
// or imported, and is left to other rules.
package semantic

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nokia/ntt/internal/imports"
	"github.com/nokia/ntt/ttcn3"
	"github.com/nokia/ntt/ttcn3/syntax"
)

// codeNotVisible is the code of a use of a definition no import makes
// visible.
const codeNotVisible = "definition-not-visible"

func (a *Analyzer) checkScopeVisibilityRules(tree *ttcn3.Tree, mod *syntax.Module) []Diagnostic {
	if tree == nil || mod == nil {
		return nil
	}
	m := typeModel{tree: tree, db: a.db()}

	// The names of the module's local definitions.
	locals := map[string]bool{}
	syntax.Inspect(mod, func(n syntax.Node) bool {
		fn, ok := n.(*syntax.FuncDecl)
		if !ok {
			return true
		}
		if fn.Params != nil {
			for _, p := range fn.Params.List {
				if p != nil && p.Name != nil {
					locals[p.Name.String()] = true
				}
			}
		}
		if fn.Body == nil {
			return false
		}
		syntax.Inspect(fn.Body, func(n syntax.Node) bool {
			switch x := n.(type) {
			case *syntax.Declarator:
				if x.Name != nil {
					locals[x.Name.String()] = true
				}
			case *syntax.TemplateDecl:
				if x.Name != nil {
					locals[x.Name.String()] = true
				}
			}
			return true
		})
		return false
	})
	// The field names of the module's records, sets and unions, but for
	// those that are also enumerated values in the file, which resolve by
	// the type they are compared with.
	fields := map[string]bool{}
	labels := map[string]bool{}
	syntax.Inspect(tree.Root, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.EnumTypeDecl:
			for _, e := range x.Enums {
				labels[enumLabelName(e)] = true
			}
		case *syntax.EnumSpec:
			for _, e := range x.Enums {
				labels[enumLabelName(e)] = true
			}
		}
		return true
	})
	syntax.Inspect(mod, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.SubTypeDecl:
			// Its field is the name of the type.
			if x.Field != nil {
				syntax.Inspect(x.Field.Type, func(n syntax.Node) bool {
					if f, ok := n.(*syntax.Field); ok && f.Name != nil {
						fields[f.Name.String()] = true
					}
					return true
				})
			}
			return false
		case *syntax.Field:
			if x.Name != nil {
				fields[x.Name.String()] = true
			}
		}
		return true
	})
	for l := range labels {
		delete(fields, l)
	}
	// The definitions of the suite's other modules, by name, that the
	// module imports nothing from, directly or through the imports of a
	// module it imports (8.2.3.7). The modules of the file are found in
	// the tree, those of other files in the database.
	modules := map[string]*syntax.Module{}
	for _, mn := range tree.Modules() {
		if m, ok := mn.Node.(*syntax.Module); ok {
			modules[syntax.Name(m.Name)] = m
		}
	}
	suite := a.db()
	moduleNamed := func(name string) *syntax.Module {
		if m, ok := modules[name]; ok {
			return m
		}
		var found *syntax.Module
		for file := range suite.Modules[name] {
			if isASN1Source(file) {
				// Not TTCN-3: its definitions are imported as such.
				continue
			}
			for _, mn := range ttcn3.ParseFile(file).Modules() {
				if m, ok := mn.Node.(*syntax.Module); ok && syntax.Name(m.Name) == name {
					found = m
				}
			}
		}
		modules[name] = found
		return found
	}
	imported := map[string]bool{}
	// A module imported but not found may define any name.
	unknownImport := false
	infos := map[string]*imports.Module{}
	infoOf := func(name string) *imports.Module {
		info, known := infos[name]
		if !known {
			if m := moduleNamed(name); m != nil {
				info = imports.New(m)
			}
			infos[name] = info
		}
		return info
	}
	own := imports.New(mod)
	imported[own.Name] = true
	follow := make([]*imports.Spec, 0, len(own.Imports))
	for i := range own.Imports {
		follow = append(follow, &own.Imports[i])
	}
	reexported := map[string]bool{}
	for ; len(follow) > 0; follow = follow[1:] {
		spec := follow[0]
		imported[spec.Module] = true
		from := infoOf(spec.Module)
		unknownImport = unknownImport || from == nil
		if from != nil && spec.Reexport && !reexported[spec.Module] {
			reexported[spec.Module] = true
			follow = append(follow, from.Exported(own.Name)...)
		}
	}
	// hidden returns the module among those imported from that defines name
	// at module level when no import makes it visible, or "". A name that is
	// an enumerated value too is left alone: the value comes with its type.
	hiddenIn := map[string]string{}
	enumerated := map[string]bool{}
	for name := range imported {
		info := infoOf(name)
		if info == nil || name == own.Name {
			continue
		}
		for _, label := range enumLabels(moduleNamed(name)) {
			enumerated[label] = true
		}
		for def := range info.Defs {
			if !own.Visible(def, name, infoOf) && (hiddenIn[def] == "" || name < hiddenIn[def]) {
				hiddenIn[def] = name
			}
		}
	}
	hidden := func(name string) string {
		if unknownImport || labels[name] || enumerated[name] {
			return ""
		}
		return hiddenIn[name]
	}
	whyHidden := func(name, from string) string {
		switch vis := infoOf(from).Defs[name].Vis; {
		case vis == syntax.PRIVATE:
			return fmt.Sprintf("%s is a private definition of module %s, which no other module can import (ETSI 8.2.5)", name, from)
		case vis == syntax.FRIEND && !infoOf(from).Befriends(own.Name):
			return fmt.Sprintf("%s is a friend definition of module %s, which does not declare %s its friend (ETSI 8.2.5)", name, from, own.Name)
		}
		return fmt.Sprintf("%s is a definition of module %s that no import of %s makes visible (ETSI 8.2.3.1)", name, from, own.Name)
	}
	foreign := map[string]string{}
	for _, mn := range tree.Modules() {
		other, ok := mn.Node.(*syntax.Module)
		if !ok || imported[syntax.Name(other.Name)] {
			continue
		}
		for _, def := range moduleLevelNames(other.Defs) {
			if !labels[def] {
				foreign[def] = syntax.Name(other.Name)
			}
		}
	}
	// foreignElsewhere returns the module of another file that defines
	// name at module level and that the module does not import, or "".
	elsewhere := map[string]string{}
	foreignElsewhere := func(name string) string {
		if unknownImport {
			return ""
		}
		if from, ok := elsewhere[name]; ok {
			return from
		}
		from := ""
		for file := range suite.Names[name] {
			if file == tree.Filename() || isASN1Source(file) {
				continue
			}
			for _, mn := range ttcn3.ParseFile(file).Modules() {
				other, ok := mn.Node.(*syntax.Module)
				if !ok || imported[syntax.Name(other.Name)] {
					continue
				}
				if slices.Contains(moduleLevelNames(other.Defs), name) && (from == "" || syntax.Name(other.Name) < from) {
					from = syntax.Name(other.Name)
				}
			}
		}
		elsewhere[name] = from
		return from
	}
	// Module-level names hide nothing here: a name also declared at
	// module level resolves to that definition.
	var diags []Diagnostic
	skip := map[*syntax.Ident]bool{}
	// Identifiers naming the fields of the received value or the
	// parameters of a signature in a redirect, `-> value (v := f)`.
	redirected := map[*syntax.Ident]bool{}
	syntax.Inspect(mod, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.RedirectExpr:
			var list []syntax.Expr
			for _, e := range append(append([]syntax.Expr(nil), x.Value...), x.Param...) {
				if p, ok := e.(*syntax.ParenExpr); ok {
					list = append(list, p.List...)
				} else {
					list = append(list, e)
				}
			}
			for _, e := range list {
				if be, ok := e.(*syntax.BinaryExpr); ok && be.Op != nil && be.Op.Kind() == syntax.ASSIGN {
					syntax.Inspect(be.Y, func(n syntax.Node) bool {
						if id, ok := n.(*syntax.Ident); ok {
							redirected[id] = true
						}
						return true
					})
				}
			}
		case *syntax.ImportDecl:
			// Importing an invisible definition is an error (8.2.3.2).
			from := infoOf(syntax.Name(x.Module))
			for _, kind := range x.List {
				if from == nil || kind == nil {
					continue
				}
				for _, e := range kind.List {
					named, ok := e.(*syntax.Ident)
					if !ok {
						continue
					}
					if def, ok := from.Defs[named.String()]; ok && !from.Exports(def.Vis, own.Name) {
						diags = append(diags, Diagnostic{
							Code:     codeNotVisible,
							Severity: SeverityError,
							Message:  whyHidden(named.String(), from.Name),
							Node:     named,
							Span:     syntax.SpanOf(named),
						})
					}
				}
			}
			return false
		case *syntax.FriendDecl:
			return false
		case *syntax.BranchStmt:
			// A label.
			return false
		case *syntax.SelectorExpr:
			// A field, alternative or member name.
			if id, ok := x.Sel.(*syntax.Ident); ok {
				skip[id] = true
				if from := prefixModule(x, own.Name, infoOf, m); from != "" && !unknownImport && !own.Visible(id.String(), from, infoOf) {
					diags = append(diags, Diagnostic{
						Code:     codeNotVisible,
						Severity: SeverityError,
						Message:  whyHidden(id.String(), from),
						Node:     x,
						Span:     syntax.SpanOf(x),
					})
					return false
				}
			}
		case *syntax.BinaryExpr:
			// A field or named parameter of an assignment notation, and a
			// port or a component of a configuration operation's c:p.
			if x.Op != nil && (x.Op.Kind() == syntax.ASSIGN || x.Op.Kind() == syntax.COLON) {
				if id, ok := x.X.(*syntax.Ident); ok && x.Op.Kind() == syntax.ASSIGN {
					if _, isAssign := tree.ParentOf(x).(*syntax.ExprStmt); !isAssign {
						skip[id] = true
					}
				}
				if id, ok := x.Y.(*syntax.Ident); ok && x.Op.Kind() == syntax.COLON {
					skip[id] = true
				}
			}
		case *syntax.SelectStmt:
			// The alternatives of a select union's cases.
			if x.Union != nil {
				for _, c := range x.Body {
					if c.Case == nil {
						continue
					}
					for _, e := range c.Case.List {
						if id, ok := e.(*syntax.Ident); ok {
							skip[id] = true
						}
					}
				}
			}
		case *syntax.Declarator:
			if x.Name != nil {
				skip[x.Name] = true
			}
		case *syntax.FormalPar:
			if x.Name != nil {
				skip[x.Name] = true
			}
		case *syntax.Field:
			if x.Name != nil {
				skip[x.Name] = true
			}
		case *syntax.WithSpec:
			// Attribute qualifiers name fields.
			return false
		case *syntax.EnumTypeDecl, *syntax.EnumSpec:
			return false
		case *syntax.Ident:
			name := x.String()
			if skip[x] {
				return true
			}
			if from := hidden(name); from != "" && !redirected[x] {
				defs := m.tree.LookupWithDB(x, m.db)
				if len(defs) > 0 && !slices.ContainsFunc(defs, func(d *ttcn3.Node) bool { return !definedAtModuleLevel(d, own.Name) }) ||
					len(defs) == 0 && !locals[name] && !fields[name] {
					diags = append(diags, Diagnostic{
						Code:     codeNotVisible,
						Severity: SeverityError,
						Message:  whyHidden(name, from),
						Node:     x,
						Span:     syntax.SpanOf(x),
					})
					return true
				}
			}
			if !locals[name] && !fields[name] && foreign[name] == "" {
				// A name of no definition of the file: is it one of a
				// module in another file that the module does not import?
				if labels[name] || imported[name] {
					return true
				}
				if foreign[name] = foreignElsewhere(name); foreign[name] == "" {
					return true
				}
			}
			if len(m.tree.LookupWithDB(x, m.db)) > 0 {
				return true
			}
			if from := foreign[name]; from != "" && !locals[name] {
				diags = append(diags, Diagnostic{
					Code:     "definition-not-imported",
					Severity: SeverityError,
					Message:  fmt.Sprintf("%s is a definition of module %s, which %s does not import (ETSI 8.2.3.1)", name, from, syntax.Name(mod.Name)),
					Node:     x,
					Span:     syntax.SpanOf(x),
				})
				return true
			}
			if !locals[name] {
				if redirected[x] {
					return true
				}
				diags = append(diags, Diagnostic{
					Code:     "field-name-outside-type",
					Severity: SeverityError,
					Message:  fmt.Sprintf("%s is a field name, local to the type that declares it, and refers to nothing here (ETSI 6.2.1)", name),
					Node:     x,
					Span:     syntax.SpanOf(x),
				})
				return true
			}
			diags = append(diags, Diagnostic{
				Code:     "local-definition-not-visible",
				Severity: SeverityError,
				Message:  fmt.Sprintf("%s is declared in another scope unit and is not visible here (ETSI 5.2)", name),
				Node:     x,
				Span:     syntax.SpanOf(x),
			})
		}
		return true
	})
	return diags
}

// prefixModule returns the module of the suite, other than module own, that
// the prefix of sel names and that defines the name after it, or "".
func prefixModule(sel *syntax.SelectorExpr, own string, infoOf func(string) *imports.Module, model typeModel) string {
	prefix, ok := sel.X.(*syntax.Ident)
	if !ok || prefix.String() == own {
		return ""
	}
	info := infoOf(prefix.String())
	if info == nil {
		return ""
	}
	if _, defines := info.Defs[syntax.Name(sel.Sel)]; !defines {
		return ""
	}
	for _, d := range model.tree.LookupWithDB(prefix, model.db) {
		switch d.Node.(type) {
		case *syntax.Module, *syntax.ImportDecl:
		default:
			return "" // a variable, a component, ... of the module's name
		}
	}
	return info.Name
}

// definedAtModuleLevel reports whether d is a definition of another module
// than own, not a member of a component type or a local definition.
func definedAtModuleLevel(d *ttcn3.Node, own string) bool {
	if mod := d.ModuleOf(d.Node); mod == nil || syntax.Name(mod.Name) == own {
		return false
	}
	for n := d.ParentOf(d.Node); n != nil; n = d.ParentOf(n) {
		switch n.(type) {
		case *syntax.ModuleDef:
			return true
		case *syntax.ValueDecl, *syntax.ModuleParameterGroup:
			// The declaration of d's declarator.
		default:
			return false
		}
	}
	return false
}

// enumLabels returns the enumerated values of the types mod declares.
func enumLabels(mod *syntax.Module) []string {
	var names []string
	syntax.Inspect(mod, func(n syntax.Node) bool {
		switch decl := n.(type) {
		case *syntax.EnumTypeDecl:
			for _, e := range decl.Enums {
				names = append(names, enumLabelName(e))
			}
		case *syntax.EnumSpec:
			for _, e := range decl.Enums {
				names = append(names, enumLabelName(e))
			}
		}
		return true
	})
	return names
}

// isASN1Source reports whether path is an ASN.1 file, which the database
// indexes next to the TTCN-3 files.
func isASN1Source(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".asn" || ext == ".asn1"
}

// moduleLevelNames returns the names of the module-level definitions defs
// declare, in groups too.
func moduleLevelNames(defs []*syntax.ModuleDef) []string {
	var names []string
	for _, d := range defs {
		if d == nil || d.Def == nil {
			continue
		}
		switch x := d.Def.(type) {
		case *syntax.GroupDecl:
			names = append(names, moduleLevelNames(x.Defs)...)
		case *syntax.ImportDecl, *syntax.FriendDecl, *syntax.ControlPart:
		default:
			names = append(names, moduleDefNames(x)...)
		}
	}
	return names
}
