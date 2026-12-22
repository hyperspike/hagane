package integration

import (
	"context"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// TestCodeGraphResolution: what extraction could not resolve reaches the
// report, per language, and the nodes it concerns, so "no callers" on
// them comes with a note.
func TestCodeGraphResolution(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	ref := codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments")}
	py := codegraph.File{Path: "cart.py", Language: "python", Nodes: []codegraph.Node{
		{Key: "cart.py", Kind: "file", Name: "cart.py", Attrs: map[string]any{codegraph.AttrUnresolvedCalls: 3}},
		{Key: "cart.py::Cart.add", Kind: "method", Name: "add", Attrs: map[string]any{codegraph.AttrUnlinkedCalls: 3}},
		{Key: "cart.py::total", Kind: "function", Name: "total"},
	}, Edges: []codegraph.Edge{{Src: "cart.py::total", Dst: "cart.py::Cart.add", Kind: "calls", Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: 4}}}
	goFile := codegraph.File{Path: "main.go", Language: "go", Nodes: []codegraph.Node{
		{Key: "main.go", Kind: "file", Name: "main.go", Attrs: map[string]any{codegraph.AttrUnresolvedCalls: 2}},
	}}
	clean := codegraph.File{Path: "util.ts", Language: "typescript", Nodes: []codegraph.Node{{Key: "util.ts", Kind: "file", Name: "util.ts"}}}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: []codegraph.File{py, goFile, clean}})

	_, r, err := f.graphs.GraphReport(ctx, f.writer, ref)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Resolution) != 2 {
		t.Fatalf("resolution %+v: want python and go, not typescript", r.Resolution)
	}
	if x := r.Resolution[0]; x.Language != "python" || x.UnresolvedCalls != 3 || x.UnlinkedDeclarations != 1 || x.Calls != 1 || x.Files != 1 {
		t.Errorf("python: %+v", x)
	}
	if x := r.Resolution[1]; x.Language != "go" || x.UnresolvedCalls != 2 || x.UnlinkedDeclarations != 0 {
		t.Errorf("go: %+v", x)
	}
	if md := r.Markdown(codegraph.Graph{Repo: "r", Ref: "main"}); !strings.Contains(md, "## What the graph cannot see") ||
		!strings.Contains(md, "| python | 1 | 1 | 3 | 1 |") {
		t.Errorf("markdown:\n%s", md)
	}

	_, d, err := f.graphs.Node(ctx, f.writer, ref, "cart.py::Cart.add", 0)
	if err != nil {
		t.Fatal(err)
	}
	if d.Node.UnlinkedCalls != 3 || !strings.Contains(codegraph.CallersNote(d.Node), "3 calls name cart.py::Cart.add") {
		t.Errorf("node %+v, note %q", d.Node, codegraph.CallersNote(d.Node))
	}
	_, d, err = f.graphs.Node(ctx, f.writer, ref, "cart.py", 0)
	if err != nil || d.Node.UnresolvedCalls != 3 || codegraph.CallersNote(d.Node) != "" {
		t.Errorf("file node %+v, %v", d.Node, err)
	}
	if _, root, _, err := f.graphs.Neighbors(ctx, f.writer, ref, "cart.py::total", "in", nil, 0); err != nil || root.UnlinkedCalls != 0 {
		t.Errorf("total: %+v, %v", root, err)
	}
}
