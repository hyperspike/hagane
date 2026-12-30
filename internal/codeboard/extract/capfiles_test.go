package extract

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// TestCapFiles: a file over the per-file limits keeps its file node and its
// first nodes; edges to what it drops go from every file; a generated file's
// warning says so; files within the limits are untouched.
func TestCapFiles(t *testing.T) {
	t.Parallel()
	big := codegraph.File{Path: "client.gen.go", Language: "go"}
	for i := range codegraph.MaxNodesPerFile + 10 {
		big.Nodes = append(big.Nodes, codegraph.Node{Key: fmt.Sprintf("client.gen.go::N%d", i), Kind: "function", Name: "N"})
	}
	// The file node last, to check it's kept wherever it is.
	big.Nodes = append(big.Nodes, codegraph.Node{Key: "client.gen.go", Kind: "file", Name: "client.gen.go",
		Attrs: map[string]any{"generated": true}})
	last := fmt.Sprintf("client.gen.go::N%d", codegraph.MaxNodesPerFile+5)
	big.Edges = []codegraph.Edge{{Src: "client.gen.go", Dst: "client.gen.go::N0", Kind: "contains"},
		{Src: "client.gen.go", Dst: last, Kind: "contains"}}
	big.ExternalRefs = []codegraph.ExternalRef{{Src: last}}
	small := codegraph.File{Path: "main.go", Language: "go",
		Nodes: []codegraph.Node{{Key: "main.go", Kind: "file", Name: "main.go"}},
		Edges: []codegraph.Edge{{Src: "main.go", Dst: last, Kind: "calls"}, {Src: "main.go", Dst: "client.gen.go::N1", Kind: "calls"}}}
	files := []codegraph.File{big, small}

	w := capFiles(files)
	if len(w) != 1 || !strings.Contains(w[0], GeneratedCapWarning) || !strings.HasPrefix(w[0], "client.gen.go: ") {
		t.Fatalf("warnings %q", w)
	}
	b := files[0]
	if len(b.Nodes) != codegraph.MaxNodesPerFile || b.Nodes[0].Key != "client.gen.go" {
		t.Fatalf("kept %d nodes, first %q", len(b.Nodes), b.Nodes[0].Key)
	}
	if len(b.Edges) != 1 || b.Edges[0].Dst != "client.gen.go::N0" || len(b.ExternalRefs) != 0 {
		t.Fatalf("big file's edges %+v, refs %+v", b.Edges, b.ExternalRefs)
	}
	if s := files[1]; len(s.Edges) != 1 || s.Edges[0].Dst != "client.gen.go::N1" {
		t.Fatalf("other file's edges %+v", s.Edges)
	}

	// Too many edges alone: cut to the limit, external references first.
	many := codegraph.File{Path: "x.go", Nodes: []codegraph.Node{{Key: "x.go", Kind: "file"}}}
	for range codegraph.MaxEdgesPerFile {
		many.Edges = append(many.Edges, codegraph.Edge{Src: "x.go", Dst: "y.go", Kind: "imports"})
	}
	many.ExternalRefs = make([]codegraph.ExternalRef, 3)
	files = []codegraph.File{many}
	if w := capFiles(files); len(w) != 1 || strings.Contains(w[0], GeneratedCapWarning) {
		t.Fatalf("warnings %q", w)
	}
	if n := len(files[0].Edges) + len(files[0].ExternalRefs); n != codegraph.MaxEdgesPerFile || len(files[0].ExternalRefs) != 0 {
		t.Fatalf("%d edges and refs, %d refs", n, len(files[0].ExternalRefs))
	}
	if w := capFiles([]codegraph.File{small}); len(w) != 0 {
		t.Fatalf("a small file: %q", w)
	}
}
