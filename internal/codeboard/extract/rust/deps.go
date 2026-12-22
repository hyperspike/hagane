package rust

import (
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Paths into declared crates (docs/decisions/package-manifests.md): a
// `use` whose first segment is a crate the enclosing package's
// Cargo.toml declares imports that crate's dependency node from the
// file; a qualified path in code references it from the declaration
// holding it. Each path is also an external reference to the item it
// names (docs/decisions/reference-graphs.md): the path after the crate
// name, "value::Value", which the crate's own graph resolves through its
// qualified names and re-exports.

type depUse struct {
	file    string
	line    int
	crate   string // registry name
	imports bool
	call    bool
	symbol  string // the path after the crate, "" for the crate itself
}

// useDep records a path outside the corpus, when its first segment is a
// crate the file's package declares.
func (t *tree) useDep(file string, n *node, segs []string, line int, imports, call bool) {
	if n == nil || len(segs) == 0 {
		return
	}
	dir, ok := t.rootDir[n.root]
	if !ok {
		return
	}
	pkg, ok := t.deps[dir][segs[0]]
	if !ok {
		return
	}
	var symbol string
	if rest := segs[1:]; len(rest) > 0 && !slices.Contains(rest, "*") && !slices.Contains(rest, "_") && !slices.Contains(rest, "self") {
		symbol = strings.Join(rest, "::")
	}
	t.depUses = append(t.depUses, depUse{file: file, line: line, crate: pkg, imports: imports, call: call, symbol: symbol})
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
		src, crate, symbol, kind string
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
		if k := (id{src, u.crate, "", kind}); !seen[k] {
			seen[k] = true
			out = append(out, extract.Ref{Src: src, Kind: kind, Line: u.line, Dependency: extract.EcoCargo + ":" + u.crate})
		}
		if u.symbol == "" {
			continue
		}
		if u.call {
			kind = "calls"
		}
		if k := (id{src, u.crate, u.symbol, kind}); !seen[k] {
			seen[k] = true
			out = append(out, extract.Ref{Src: src, Kind: kind, Line: u.line, Dependency: extract.EcoCargo + ":" + u.crate, Symbol: u.symbol})
		}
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
