// Package imports decides which definitions of a module its importers see
// (ETSI ES 201 873-1 8.2.3, 8.2.5): those an import statement names, by
// kind, name or group, less what it excepts; never a private one, and a
// friend one only in a module the exporting module declares its friend.
package imports

import (
	"slices"
	"strings"

	"github.com/nokia/ntt/ttcn3/syntax"
)

// Def is a definition of a module: its visibility (PUBLIC, PRIVATE, FRIEND,
// or 0: public), its kind (TYPE, CONST, ...) and the groups it sits in,
// outermost first.
type Def struct {
	Vis    syntax.Kind
	kind   syntax.Kind
	groups []string
}

// Module is what an importer needs to know of a module.
type Module struct {
	Name    string
	Defs    map[string]Def
	Imports []Spec
	friends map[string]bool // the modules the module declares its friends
}

// New indexes the definitions and imports of mod, groups looked into.
func New(mod *syntax.Module) *Module {
	info := &Module{Name: syntax.Name(mod.Name), Defs: map[string]Def{}, Imports: nil, friends: map[string]bool{}}
	for _, def := range mod.Defs {
		if def == nil {
			continue
		}
		if friend, ok := def.Def.(*syntax.FriendDecl); ok {
			for _, m := range friend.Modules {
				info.friends[syntax.Name(m)] = true
			}
		}
	}
	info.index(mod.Defs, nil)
	return info
}

// Exports reports whether a definition or import statement of visibility vis
// can be imported by module importer (8.2.5, tables 9 and 10).
func (info *Module) Exports(vis syntax.Kind, importer string) bool {
	return vis != syntax.PRIVATE && (vis != syntax.FRIEND || info.friends[importer])
}

// Befriends reports whether the module declares module name its friend.
func (info *Module) Befriends(name string) bool {
	return info.friends[name]
}

// Exported returns the import statements of the module that importer takes
// over with `import all`.
func (info *Module) Exported(importer string) []*Spec {
	var specs []*Spec
	for i := range info.Imports {
		if spec := &info.Imports[i]; info.Exports(spec.vis, importer) {
			specs = append(specs, spec)
		}
	}
	return specs
}

// Visible reports whether the imports of the module make the definition name
// of module from visible in it, directly or by the imports it takes over.
// The function module returns a module by its name, or nil.
func (info *Module) Visible(name, from string, module func(string) *Module) bool {
	seen := map[string]bool{}
	var visible func(specs []*Spec) bool
	visible = func(specs []*Spec) bool {
		for _, spec := range specs {
			source := module(spec.Module)
			if source == nil {
				continue
			}
			if _, defines := source.Defs[name]; defines && spec.Module == from && spec.Takes(name, source, info.Name) {
				return true
			}
			if spec.Reexport && !seen[spec.Module] {
				seen[spec.Module] = true
				if visible(source.Exported(info.Name)) {
					return true
				}
			}
		}
		return false
	}
	specs := make([]*Spec, 0, len(info.Imports))
	for i := range info.Imports {
		specs = append(specs, &info.Imports[i])
	}
	return visible(specs)
}

func (info *Module) index(defs []*syntax.ModuleDef, groups []string) {
	for _, def := range defs {
		if def == nil {
			continue
		}
		var vis syntax.Kind
		if def.Visibility != nil {
			vis = def.Visibility.Kind()
		}
		switch node := def.Def.(type) {
		case *syntax.GroupDecl:
			info.index(node.Defs, append(append([]string{}, groups...), syntax.Name(node.Name)))
		case *syntax.ImportDecl:
			if node.Module != nil {
				// Unlike definitions, import statements are private
				// by default (8.2.3.1).
				if def.Visibility == nil {
					vis = syntax.PRIVATE
				}
				info.Imports = append(info.Imports, newSpec(node, vis))
			}
		default:
			for name, kind := range defKinds(node) {
				if _, seen := info.Defs[name]; name != "" && !seen {
					info.Defs[name] = Def{Vis: vis, kind: kind, groups: groups}
				}
			}
		}
	}
}

// defKinds returns the names a module definition declares, with their kind.
func defKinds(node syntax.Node) map[string]syntax.Kind {
	kinds := map[string]syntax.Kind{}
	switch node := node.(type) {
	case *syntax.TemplateDecl:
		kinds[syntax.Name(node.Name)] = syntax.TEMPLATE
	case *syntax.ValueDecl:
		if node.KindTok != nil {
			for _, dec := range node.Decls {
				if dec != nil {
					kinds[syntax.Name(dec.Name)] = node.KindTok.Kind()
				}
			}
		}
	case *syntax.ModuleParameterGroup:
		for _, vd := range node.Decls {
			for _, dec := range vd.Decls {
				if dec != nil {
					kinds[syntax.Name(dec.Name)] = syntax.MODULEPAR
				}
			}
		}
	case *syntax.FuncDecl:
		if node.KindTok != nil {
			kinds[syntax.Name(node.Name)] = node.KindTok.Kind()
		}
	case *syntax.SignatureDecl:
		kinds[syntax.Name(node.Name)] = syntax.SIGNATURE
	case *syntax.StructTypeDecl, *syntax.SubTypeDecl, *syntax.EnumTypeDecl,
		*syntax.ComponentTypeDecl, *syntax.PortTypeDecl, *syntax.MapTypeDecl,
		*syntax.ClassTypeDecl, *syntax.BehaviourTypeDecl:
		kinds[syntax.Name(node)] = syntax.TYPE
	}
	return kinds
}

// Spec is what one import statement takes from its module.
type Spec struct {
	Module   string
	Reexport bool // takes the module's own imports too (8.2.3.7)
	vis      syntax.Kind
	items    []item
}

// item is one element of an import statement's list, as `const all except
// c_a`. What it excepts another item may still import (8.2.3.3, 8.2.3.4).
type item struct {
	takes  selection
	except []selection
}

// selection names definitions: all, or all of a kind, or one of a kind by
// its name, a group by its path.
type selection struct {
	kind syntax.Kind // 0: of any kind
	name string      // "": all
}

func newSpec(imp *syntax.ImportDecl, vis syntax.Kind) Spec {
	spec := Spec{Module: syntax.Name(imp.Module), Reexport: false, vis: vis, items: nil}
	for _, list := range imp.List {
		if list == nil {
			continue
		}
		if kindOf(list) == syntax.IMPORT {
			spec.Reexport = true
			continue
		}
		for _, expr := range list.List {
			target, except := expr, []selection(nil)
			if ex, ok := expr.(*syntax.ExceptExpr); ok {
				target = ex.X
				for _, excepted := range ex.List {
					if of, ok := excepted.(*syntax.DefKindExpr); ok {
						for _, e := range of.List {
							except = append(except, selected(kindOf(of), e))
						}
					} else {
						except = append(except, selected(kindOf(list), excepted))
					}
				}
			}
			spec.items = append(spec.items, item{takes: selected(kindOf(list), target), except: except})
		}
	}
	return spec
}

func kindOf(list *syntax.DefKindExpr) syntax.Kind {
	if list.KindTok == nil {
		return 0
	}
	return list.KindTok.Kind()
}

func selected(kind syntax.Kind, expr syntax.Expr) selection {
	if id, ok := expr.(*syntax.Ident); ok && id != nil && id.Tok.Kind() == syntax.ALL {
		return selection{kind: kind, name: ""}
	}
	return selection{kind: kind, name: syntax.Name(expr)}
}

// has reports whether the selection names def, a definition called name.
func (s selection) has(name string, def Def) bool {
	if s.kind != syntax.GROUP {
		return (s.kind == 0 || s.kind == def.kind) && (s.name == "" || s.name == name)
	}
	if s.name == "" {
		return len(def.groups) > 0
	}
	// A group by its name, or a sub-group by its path from any group.
	path := strings.Split(s.name, ".")
	for i := 0; i+len(path) <= len(def.groups); i++ {
		if slices.Equal(def.groups[i:i+len(path)], path) {
			return true
		}
	}
	return false
}

// Takes reports whether the import makes name, a symbol of module from,
// visible in module importer. A symbol that is no definition of the module,
// as an enumerated value, comes with any import of it.
func (s *Spec) Takes(name string, from *Module, importer string) bool {
	def, isDef := from.Defs[name]
	if !isDef {
		return true
	}
	if !from.Exports(def.Vis, importer) {
		return false
	}
	return slices.ContainsFunc(s.items, func(it item) bool {
		return it.takes.has(name, def) &&
			!slices.ContainsFunc(it.except, func(ex selection) bool { return ex.has(name, def) })
	})
}
