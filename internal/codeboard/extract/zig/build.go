package zig

import (
	"path"

	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Packages: `@import("name")` of a name, not a path, is a module the
// build declares. build.zig names modules three ways, all read here
// without running it:
//
//   - b.addModule("name", .{ .root_source_file = b.path("src/root.zig") })
//   - x.addImport("name", m), where m is a variable (or a field, by its
//     last name) holding b.createModule(...) or b.addModule(...), or one
//     of those calls in place
//   - .imports = &.{ .{ .name = "name", .module = m } }
//
// A module may also be a dependency's: dep.module("name") after `const
// dep = b.dependency("util", ...)`, which build.zig.zon's `.path`
// dependencies place in the corpus; the name is then that directory's
// build.zig module. An import resolves through the nearest build.zig at
// or above its file that names it, else through the nearest manifest
// whose path dependency has the name. Anything else is dropped.

// buildScript is what one build.zig declares.
type buildScript struct {
	rel, dir string
	// roots are the root source files it names, for references.
	roots []rootRef
	// vars are the variables holding modules; deps those holding
	// dependencies, by dependency name.
	vars  map[string]modRef
	deps  map[string]string
	named map[string]modRef
}

type rootRef struct {
	path string
	line int
}

// modRef is a module as an expression names it: a root file, a
// variable, or a dependency's module (by variable or by name).
type modRef struct {
	file, variable, depVar, depName, mod string
}

// manifest is a build.zig.zon's path dependencies.
type manifest struct {
	rel, dir string
	deps     []zonDep
}

type zonDep struct {
	name, dir string
	line      int
}

// member is a call's method name: b.path(...) is "path".
func member(call ts.Node) (string, ts.Node) {
	fn := call.ChildByField("function")
	if fn.Kind() != "field_expression" {
		return "", ts.Node{}
	}
	return identText(fn.ChildByField("member")), fn.ChildByField("object")
}

// callArgs are a call's arguments.
func callArgs(call ts.Node) []ts.Node {
	var out []ts.Node
	for _, c := range call.NamedChildren() {
		if c.Field() != "function" && c.Kind() != "comment" {
			out = append(out, c)
		}
	}
	return out
}

// fieldInits are the `.name = value` pairs of a struct literal.
func fieldInits(lit ts.Node) map[string]ts.Node {
	out := map[string]ts.Node{}
	for _, il := range lit.NamedChildren() {
		if il.Kind() != "initializer_list" {
			continue
		}
		for _, a := range il.NamedChildren() {
			if a.Kind() != "assignment_expression" {
				continue
			}
			if l := a.ChildByField("left"); l.Kind() == "field_expression" && l.ChildByField("object").IsNull() {
				out[identText(l.ChildByField("member"))] = a.ChildByField("right")
			}
		}
	}
	return out
}

func unwrap(n ts.Node) ts.Node {
	for {
		switch n.Kind() {
		case "unary_expression":
			n = n.ChildByField("argument")
		case "try_expression", "parenthesized_expression", "null_coercion_expression":
			n = firstNamed(n)
		default:
			return n
		}
	}
}

func parseBuild(rel string, root ts.Node) *buildScript {
	b := &buildScript{rel: rel, dir: path.Dir(rel), vars: map[string]modRef{}, deps: map[string]string{},
		named: map[string]modRef{}}
	root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "variable_declaration":
			name, v, ok := varParts(n)
			if !ok {
				return true
			}
			v = unwrap(v)
			if m, _ := member(v); m == "dependency" || m == "lazyDependency" {
				if args := callArgs(v); len(args) > 0 {
					if s, ok := stringLit(args[0]); ok {
						b.deps[name] = s
					}
				}
			} else if r, ok := b.modOf(v); ok {
				b.vars[name] = r
			}
		case "call_expression":
			m, _ := member(n)
			args := callArgs(n)
			switch m {
			case "addModule":
				if len(args) >= 2 {
					if s, ok := stringLit(args[0]); ok {
						if f := b.rootOf(args[1]); f != "" {
							b.named[s] = modRef{file: f}
						}
					}
				}
			case "addImport":
				if len(args) >= 2 {
					if s, ok := stringLit(args[0]); ok {
						if r, ok := b.modOf(args[1]); ok {
							b.named[s] = r
						}
					}
				}
			}
		case "anonymous_struct_initializer", "struct_initializer":
			fi := fieldInits(n)
			if nm, ok := fi["name"]; ok {
				if mv, ok := fi["module"]; ok {
					if s, ok := stringLit(nm); ok {
						if r, ok := b.modOf(mv); ok {
							b.named[s] = r
						}
					}
				}
			}
			if rs, ok := fi["root_source_file"]; ok {
				if f := b.pathOf(rs); f != "" {
					b.roots = append(b.roots, rootRef{path: f, line: rs.StartLine()})
				}
			}
		}
		return true
	})
	return b
}

// modOf is the module expression e names.
func (b *buildScript) modOf(e ts.Node) (modRef, bool) {
	e = unwrap(e)
	switch e.Kind() {
	case "identifier":
		return modRef{variable: identText(e)}, true
	case "field_expression":
		// options.stdx_module: by its last name.
		if e.ChildByField("object").IsNull() {
			return modRef{}, false
		}
		return modRef{variable: identText(e.ChildByField("member"))}, true
	case "call_expression":
		m, obj := member(e)
		args := callArgs(e)
		switch m {
		case "createModule", "addModule":
			if len(args) > 0 {
				if f := b.rootOf(args[len(args)-1]); f != "" {
					return modRef{file: f}, true
				}
			}
		case "module":
			if len(args) == 0 {
				break
			}
			s, ok := stringLit(args[0])
			if !ok {
				break
			}
			obj = unwrap(obj)
			if obj.Kind() == "identifier" {
				return modRef{depVar: identText(obj), mod: s}, true
			}
			if dm, _ := member(obj); dm == "dependency" || dm == "lazyDependency" {
				if da := callArgs(obj); len(da) > 0 {
					if d, ok := stringLit(da[0]); ok {
						return modRef{depName: d, mod: s}, true
					}
				}
			}
		}
	}
	return modRef{}, false
}

// rootOf is the root source file of module options .{ ... }.
func (b *buildScript) rootOf(opts ts.Node) string {
	if rs, ok := fieldInits(unwrap(opts))["root_source_file"]; ok {
		return b.pathOf(rs)
	}
	return ""
}

// pathOf is the file a LazyPath names: b.path("x"), .{ .path = "x" },
// or "x".
func (b *buildScript) pathOf(e ts.Node) string {
	e = unwrap(e)
	var s string
	var ok bool
	switch e.Kind() {
	case "string":
		s, ok = stringLit(e)
	case "call_expression":
		if m, _ := member(e); m == "path" {
			if args := callArgs(e); len(args) > 0 {
				s, ok = stringLit(args[0])
			}
		}
	case "anonymous_struct_initializer":
		if p, found := fieldInits(e)["path"]; found {
			s, ok = stringLit(p)
		}
	}
	if !ok || s == "" {
		return ""
	}
	return relPath(b.dir, s)
}

func parseManifest(rel string, root ts.Node) *manifest {
	z := &manifest{rel: rel, dir: path.Dir(rel)}
	var top ts.Node
	root.Walk(func(n ts.Node) bool {
		if top.IsNull() && n.Kind() == "anonymous_struct_initializer" {
			top = n
			return false
		}
		return top.IsNull()
	})
	if top.IsNull() {
		return z
	}
	deps, ok := fieldInits(top)["dependencies"]
	if !ok {
		return z
	}
	for _, il := range deps.NamedChildren() {
		if il.Kind() != "initializer_list" {
			continue
		}
		for _, a := range il.NamedChildren() {
			l := a.ChildByField("left")
			if a.Kind() != "assignment_expression" || l.Kind() != "field_expression" {
				continue
			}
			p, ok := fieldInits(a.ChildByField("right"))["path"]
			if !ok {
				continue
			}
			if s, ok := stringLit(p); ok {
				if dir := relPath(z.dir, s); dir != "" {
					z.deps = append(z.deps, zonDep{name: identText(l.ChildByField("member")), dir: dir, line: a.StartLine()})
				}
			}
		}
	}
	return z
}

// packages are the corpus's build scripts and manifests, by directory.
type packages struct {
	byDir map[string]*buildScript
	zons  map[string]*manifest
}

func newPackages(files []*file) *packages {
	pk := &packages{byDir: map[string]*buildScript{}, zons: map[string]*manifest{}}
	for _, f := range files {
		if f.build != nil {
			pk.byDir[f.build.dir] = f.build
		}
		if f.zon != nil {
			pk.zons[f.zon.dir] = f.zon
		}
	}
	return pk
}

// maxModDepth bounds chains of variables and dependencies.
const maxModDepth = 8

// resolve is the root file of the module name imports from file rel,
// or "".
func (pk *packages) resolve(rel, name string) string {
	if len(pk.byDir) == 0 && len(pk.zons) == 0 {
		return ""
	}
	for dir := path.Dir(rel); ; dir = path.Dir(dir) {
		if b := pk.byDir[dir]; b != nil {
			if r, ok := b.named[name]; ok {
				if f := pk.eval(b, r, 0); f != "" {
					return f
				}
			}
		}
		if z := pk.zons[dir]; z != nil {
			for _, d := range z.deps {
				if d.name != name {
					continue
				}
				if b := pk.byDir[d.dir]; b != nil {
					if f := pk.module(b, name, 0); f != "" {
						return f
					}
					// A dependency's only module.
					if len(b.named) == 1 {
						for _, r := range b.named {
							return pk.eval(b, r, 0)
						}
					}
				}
			}
		}
		if dir == "." || dir == "/" {
			return ""
		}
	}
}

func (pk *packages) module(b *buildScript, name string, depth int) string {
	if r, ok := b.named[name]; ok {
		return pk.eval(b, r, depth)
	}
	return ""
}

// eval is the root file of module r in b's build.
func (pk *packages) eval(b *buildScript, r modRef, depth int) string {
	for ; depth <= maxModDepth; depth++ {
		switch {
		case r.file != "":
			return r.file
		case r.variable != "":
			v, ok := b.vars[r.variable]
			if !ok {
				return ""
			}
			r = v
		case r.depVar != "" || r.depName != "":
			dn := r.depName
			if dn == "" {
				dn = b.deps[r.depVar]
			}
			z := pk.zons[b.dir]
			if z == nil {
				return ""
			}
			for _, d := range z.deps {
				if d.name == dn {
					if db := pk.byDir[d.dir]; db != nil && db != b {
						return pk.module(db, r.mod, depth+1)
					}
				}
			}
			return ""
		default:
			return ""
		}
	}
	return ""
}
