package typescript

import (
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
)

// Packages outside the corpus (docs/decisions/reference-graphs.md): an
// import of a bare specifier ("lodash", "lodash/fp", "@scope/pkg/sub")
// imports the package's dependency node from the file, when the nearest
// package.json declares it, and each name it binds is an external
// reference: "<subpath>::<name>", the subpath "." for the package itself
// (".::debounce", "fp::map", ".::default"). Uses of the bound names in code
// (debounce(), _.debounce(), React.useState()) are references or calls
// from the declaration holding them, by the same path with the members
// after it (".::Router.use").
//
// For the package's own graph, each file lists what it re-exports in
// attrs.reexports, as [alias, target] pairs of "file:<path>::<name>"
// ("file:index.d.ts::*" for "file:lib/x.d.ts::*"), which the reference
// worker resolves those paths through.

type extBinding struct {
	pkg, sub string
	names    []string
}

type localImport struct {
	target string
	names  []string
}

// splitSpec is a bare specifier's package and subpath ("." for none), or
// ok false for relative, absolute, URL and node: specifiers.
func splitSpec(spec string) (pkg, sub string, ok bool) {
	if spec == "" || strings.HasPrefix(spec, ".") || strings.HasPrefix(spec, "/") || strings.Contains(spec, ":") ||
		strings.ContainsAny(spec, "?#\\ ") {
		return "", "", false
	}
	parts := strings.SplitN(spec, "/", 3)
	switch {
	case strings.HasPrefix(spec, "@"):
		if len(parts) < 2 || parts[1] == "" {
			return "", "", false
		}
		pkg = parts[0] + "/" + parts[1]
		if len(parts) == 3 {
			sub = parts[2]
		}
	default:
		pkg = parts[0]
		if len(parts) > 1 {
			sub = strings.Join(parts[1:], "/")
		}
	}
	if sub == "" {
		sub = "."
	}
	return pkg, sub, extract.DependencyName(pkg)
}

// extern binds local (none for a side-effect import) to names in the
// package spec names, and records the import.
func (f *file) extern(line int, local, spec string, names ...string) {
	pkg, sub, ok := splitSpec(spec)
	if !ok {
		return
	}
	dep := extract.EcoNPM + ":" + pkg
	f.refs = append(f.refs, extract.Ref{Src: f.rel, Kind: "imports", Line: line, Dependency: dep})
	if len(names) > 0 {
		f.refs = append(f.refs, extract.Ref{Src: f.rel, Kind: "imports", Line: line, Dependency: dep,
			Symbol: sub + "::" + strings.Join(names, ".")})
	}
	if local != "" {
		if f.ext == nil {
			f.ext = map[string]extBinding{}
		}
		f.ext[local] = extBinding{pkg, sub, names}
	}
}

// externalUses records the uses of names bound to packages.
func (f *file) externalUses() {
	if len(f.ext) == 0 {
		return
	}
	use := func(src string, u resolve.Use) {
		if u.From != "" || len(u.Path) == 0 {
			return
		}
		b, ok := f.ext[u.Path[0]]
		if !ok {
			return
		}
		path := append(append([]string{}, b.names...), u.Path[1:]...)
		if len(path) == 0 {
			return
		}
		kind := "references"
		if u.Call {
			kind = "calls"
		}
		f.refs = append(f.refs, extract.Ref{Src: src, Kind: kind, Line: u.Line, Dependency: extract.EcoNPM + ":" + b.pkg,
			Symbol: b.sub + "::" + strings.Join(path, ".")})
	}
	for _, d := range f.mod.Defs {
		for _, u := range d.Uses {
			use(d.Key, u)
		}
	}
	for _, u := range f.mod.Uses {
		use(f.rel, u)
	}
}

// reexport records that the file exports alias as name of the corpus
// file target ("*" for both: everything target exports).
func (f *file) reexport(alias, target, name string) {
	if target == "" || name == "" || alias == "" {
		return
	}
	a, t := "file:"+f.rel+"::"+alias, "file:"+target+"::"+name
	if a != t {
		f.reexports = append(f.reexports, [2]string{a, t})
	}
}

// markReexports sets attrs.reexports on the files' nodes.
func markReexports(files []codegraph.File, byFile map[string][][2]string) {
	for i := range files {
		pairs := byFile[files[i].Path]
		if len(pairs) == 0 {
			continue
		}
		for j := range files[i].Nodes {
			n := &files[i].Nodes[j]
			if n.Kind != "file" || n.Key != files[i].Path {
				continue
			}
			attrs := map[string]any{}
			for k, v := range n.Attrs {
				attrs[k] = v
			}
			list := make([]any, 0, len(pairs))
			for _, p := range pairs {
				list = append(list, []any{p[0], p[1]})
			}
			attrs["reexports"] = list
			n.Attrs = attrs
		}
	}
}
