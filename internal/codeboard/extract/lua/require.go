package lua

import (
	"path"
	"slices"
	"strings"

	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Module names to files. `require("a.b")` loads a/b.lua or a/b/init.lua
// from package.path, which the repository does not state. The roots tried,
// nearest the requiring file first, are each enclosing directory's `lua/`
// (Neovim plugins) and `src/`, then the directory itself when it is the
// repository root or a LuaRocks root. A rockspec's build.modules (and
// build.install.lua) name files outright, which win; a rockspec is read,
// never run.

// rockModule is a module a rockspec maps to a file.
type rockModule struct {
	name, path string
	line       int
}

// parseRockspec reads build.modules and build.install.lua: module names
// mapped to .lua paths, as written (resolved in newRoots).
func parseRockspec(rel string, root ts.Node) []rockModule {
	var out []rockModule
	for _, st := range statements(root) {
		if st.Kind() != "assignment_statement" {
			continue
		}
		targets := st.ChildOfKind("variable_list").ChildrenByField("name")
		vals := exprs(st.ChildOfKind("expression_list"))
		for i, t := range targets {
			if t.Text() != "build" || i >= len(vals) || vals[i].Kind() != "table_constructor" {
				continue
			}
			build := vals[i]
			out = append(out, moduleMap(tableField(build, "modules"))...)
			if inst := tableField(build, "install"); inst.Kind() == "table_constructor" {
				out = append(out, moduleMap(tableField(inst, "lua"))...)
			}
		}
	}
	return out
}

// moduleMap reads a table of module names to Lua paths: `["a.b"] =
// "src/a/b.lua"` or `a = "a.lua"`. C modules (tables of sources) are not
// Lua.
func moduleMap(t ts.Node) []rockModule {
	if t.Kind() != "table_constructor" {
		return nil
	}
	var out []rockModule
	for _, fl := range t.NamedChildren() {
		if fl.Kind() != "field" {
			continue
		}
		var name string
		switch k := fl.ChildByField("name"); k.Kind() {
		case "identifier":
			name = k.Text()
		case "string":
			name, _ = stringLit(k)
		}
		p, ok := stringLit(fl.ChildByField("value"))
		if name == "" || !ok || !strings.HasSuffix(p, ".lua") {
			continue
		}
		out = append(out, rockModule{name: name, path: p, line: fl.StartLine()})
	}
	return out
}

// roots resolves module names to corpus files.
type roots struct {
	files   map[string]bool
	modules map[string]string // rockspec module name -> file
	dirs    map[string]bool   // LuaRocks roots: rockspec directories, and roots of the modules they map
	returns map[string]string // file -> the table it returns by name
}

func newRoots(files []*file) *roots {
	r := &roots{files: map[string]bool{}, modules: map[string]string{}, dirs: map[string]bool{}, returns: map[string]string{}}
	for _, f := range files {
		r.files[f.rel] = true
		if f.returns != "" {
			r.returns[f.rel] = f.returns
		}
	}
	// Rockspecs in path order: the first to map a module wins (old
	// releases' rockspecs repeat the current ones).
	for _, f := range files {
		if f.rockspec == nil {
			continue
		}
		dir := path.Dir(f.rel)
		r.dirs[clean(dir)] = true
		var kept []rockModule
		for _, m := range f.rockspec {
			p := ""
			for _, c := range []string{path.Join(dir, m.path), path.Clean(m.path)} {
				if r.files[c] {
					p = c
					break
				}
			}
			if p == "" {
				continue
			}
			if _, ok := r.modules[m.name]; !ok {
				r.modules[m.name] = p
			}
			if root, ok := moduleRoot(p, m.name); ok {
				r.dirs[root] = true
			}
			m.path = p
			kept = append(kept, m)
		}
		f.rockspec = kept
	}
	return r
}

func clean(dir string) string {
	if dir == "." {
		return ""
	}
	return dir
}

// moduleRoot is the directory a module's file sits under by its name:
// lua/pl/utils.lua for pl.utils is under lua.
func moduleRoot(file, name string) (string, bool) {
	rel := strings.ReplaceAll(name, ".", "/")
	for _, suf := range []string{rel + ".lua", rel + "/init.lua"} {
		if file == suf {
			return "", true
		}
		if strings.HasSuffix(file, "/"+suf) {
			return strings.TrimSuffix(file, "/"+suf), true
		}
	}
	return "", false
}

// resolve is the file module name loads from the file at from, or "".
func (r *roots) resolve(from, name string) string {
	if p, ok := r.modules[name]; ok {
		return p
	}
	rel := strings.TrimSuffix(name, ".lua")
	if strings.Contains(rel, "..") || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, ".") || rel == "" {
		return ""
	}
	rel = strings.ReplaceAll(rel, ".", "/")
	try := func(dir string) string {
		for _, c := range []string{path.Join(dir, rel+".lua"), path.Join(dir, rel, "init.lua")} {
			if r.files[c] {
				return c
			}
		}
		return ""
	}
	for d := clean(path.Dir(from)); ; d = clean(path.Dir(d)) {
		for _, sub := range []string{"lua", "src"} {
			if p := try(path.Join(d, sub)); p != "" {
				return p
			}
		}
		if d == "" || r.dirs[d] {
			if p := try(d); p != "" {
				return p
			}
		}
		if d == "" {
			break
		}
	}
	// Roots elsewhere in the corpus (another package's rockspec).
	dirs := make([]string, 0, len(r.dirs))
	for d := range r.dirs {
		dirs = append(dirs, d)
	}
	slices.Sort(dirs)
	for _, d := range dirs {
		if p := try(d); p != "" {
			return p
		}
	}
	return ""
}
