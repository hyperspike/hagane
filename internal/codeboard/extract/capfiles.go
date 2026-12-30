package extract

import (
	"fmt"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// GeneratedCapWarning starts the warning for a generated file that was cut
// to the per-file limits: expected of a large generated client, unlike a
// hand-written file that size.
const GeneratedCapWarning = "generated file over the per-file limits"

// capFiles cuts every file over codegraph's per-file limits to them, so one
// oversize file (a large generated API client, say) is graphed in part
// rather than failing the whole ingest. A file keeps its file node and its
// first nodes up to MaxNodesPerFile; edges to the nodes it drops go from
// every file, and its edges and external references are cut to
// MaxEdgesPerFile together. It says which files it cut.
func capFiles(files []codegraph.File) []string {
	var warnings []string
	dropped := map[string]bool{}
	for i := range files {
		f := &files[i]
		if len(f.Nodes) <= codegraph.MaxNodesPerFile && len(f.Edges)+len(f.ExternalRefs) <= codegraph.MaxEdgesPerFile {
			continue
		}
		nodes, edges := len(f.Nodes), len(f.Edges)+len(f.ExternalRefs)
		if len(f.Nodes) > codegraph.MaxNodesPerFile {
			kept := make([]codegraph.Node, 0, codegraph.MaxNodesPerFile)
			for _, n := range f.Nodes { // the file node first, wherever it is
				if n.Key == f.Path {
					kept = append(kept, n)
				}
			}
			for _, n := range f.Nodes {
				switch {
				case n.Key == f.Path:
				case len(kept) < codegraph.MaxNodesPerFile:
					kept = append(kept, n)
				default:
					dropped[n.Key] = true
				}
			}
			f.Nodes = kept
		}
		what := fmt.Sprintf("%s: %d nodes and %d edges and external references, more than %d and %d; the rest dropped",
			f.Path, nodes, edges, codegraph.MaxNodesPerFile, codegraph.MaxEdgesPerFile)
		if generated(f) {
			what = f.Path + ": " + GeneratedCapWarning + " (" + what[len(f.Path)+2:] + ")"
		}
		warnings = append(warnings, what)
	}
	for i := range files {
		f := &files[i]
		if len(dropped) > 0 {
			edges := f.Edges[:0]
			for _, e := range f.Edges {
				if !dropped[e.Src] && !dropped[e.Dst] {
					edges = append(edges, e)
				}
			}
			f.Edges = edges
			refs := f.ExternalRefs[:0]
			for _, r := range f.ExternalRefs {
				if !dropped[r.Src] {
					refs = append(refs, r)
				}
			}
			f.ExternalRefs = refs
		}
		if over := len(f.Edges) + len(f.ExternalRefs) - codegraph.MaxEdgesPerFile; over > 0 {
			cut := min(over, len(f.ExternalRefs))
			f.ExternalRefs = f.ExternalRefs[:len(f.ExternalRefs)-cut]
			f.Edges = f.Edges[:len(f.Edges)-(over-cut)]
		}
	}
	return warnings
}

// generated says the file node marks the file generated, as the
// extractors do ("// Code generated ... DO NOT EDIT.").
func generated(f *codegraph.File) bool {
	for _, n := range f.Nodes {
		if n.Key == f.Path {
			g, _ := n.Attrs["generated"].(bool)
			return g
		}
	}
	return false
}
