package rust

import (
	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract"
)

// Paths into declared crates (docs/decisions/package-manifests.md): a
// `use` whose first segment is a crate the enclosing package's
// Cargo.toml declares imports that crate's dependency node from the
// file; a qualified path in code references it from the declaration
// holding it.

type depUse struct {
	file    string
	line    int
	crate   string // registry name
	imports bool
}

// useDep records a path outside the corpus whose first segment is seg,
// when seg is a crate the file's package declares.
func (t *tree) useDep(file string, n *node, seg string, line int, imports bool) {
	if n == nil {
		return
	}
	dir, ok := t.rootDir[n.root]
	if !ok {
		return
	}
	if pkg, ok := t.deps[dir][seg]; ok {
		t.depUses = append(t.depUses, depUse{file: file, line: line, crate: pkg, imports: imports})
	}
}

// depRefs turns the recorded paths into refs, from the file for a use and
// from the innermost declaration spanning the line otherwise.
func (t *tree) depRefs(files []codegraph.File) []extract.Ref {
	if len(t.depUses) == 0 {
		return nil
	}
	byPath := map[string]*codegraph.File{}
	for i := range files {
		byPath[files[i].Path] = &files[i]
	}
	type id struct {
		src, crate string
		imports    bool
	}
	seen := map[id]bool{}
	var out []extract.Ref
	for _, u := range t.depUses {
		src, kind := u.file, "imports"
		if !u.imports {
			kind = "references"
			if f := byPath[u.file]; f != nil {
				src = innermost(f, u.line)
			}
		}
		k := id{src, u.crate, u.imports}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, extract.Ref{Src: src, Kind: kind, Line: u.line, Dependency: extract.EcoCargo + ":" + u.crate})
	}
	return out
}

// innermost is the narrowest declaration of f spanning line, else the
// file.
func innermost(f *codegraph.File, line int) string {
	best, span := f.Path, 0
	for _, n := range f.Nodes {
		if n.Kind == "file" || n.StartLine == 0 || line < n.StartLine || line > n.EndLine {
			continue
		}
		if s := n.EndLine - n.StartLine; best == f.Path || s < span {
			best, span = n.Key, s
		}
	}
	return best
}
