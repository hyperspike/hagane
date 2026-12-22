package integration

import (
	"context"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// TestCodeGraphHotspots: complex functions in files the history shows
// changing are the report's hotspots (docs/decisions/code-complexity.md),
// ranked by complexity times file commits, at most three per file; test
// code, functions below the threshold and files without churn are left
// out; churn nodes stay out of searches unless asked for. graph_node says
// how often a node's file changed and whether it is a hotspot, and
// graph_affected lists the hotspots a change reaches.
func TestCodeGraphHotspots(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	ref := codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments")}
	cx := func(c, n int, extra ...any) map[string]any {
		a := map[string]any{codegraph.AttrComplexity: c, codegraph.AttrNesting: n}
		for i := 0; i+1 < len(extra); i += 2 {
			a[extra[i].(string)] = extra[i+1]
		}
		return a
	}
	fn := func(key string, attrs map[string]any) codegraph.Node {
		return codegraph.Node{Key: key, Kind: "function", Name: key[strings.LastIndex(key, ":")+1:], StartLine: 3, EndLine: 40, Attrs: attrs}
	}
	file := func(p string, nodes ...codegraph.Node) codegraph.File {
		return codegraph.File{Path: p, Language: "go", Nodes: append([]codegraph.Node{{Key: p, Kind: "file", Name: p}}, nodes...)}
	}
	churn := func(p string, commits int) codegraph.Node {
		return codegraph.Node{Key: codegraph.ChurnKey(p), Kind: codegraph.ChurnKind, Name: p,
			Attrs: map[string]any{"file": p, "commits": commits}}
	}
	files := []codegraph.File{
		file("hot.go", fn("hot::Parse", cx(20, 4)), fn("hot::Small", cx(5, 1))),
		// Four hot functions in one file: only three are listed.
		file("busy.go", fn("busy::Route", cx(12, 2)), fn("busy::B", cx(11, 1)), fn("busy::C", cx(10, 1)), fn("busy::D", cx(10, 1))),
		file("cold.go", fn("cold::Huge", cx(40, 6))), // no churn
		file("hot_test.go", fn("hot::TestParse", cx(50, 2, "test", true))),
		{Path: codegraph.HistoryPath, Nodes: []codegraph.Node{churn("busy.go", 64), churn("cold_unused.go", 8),
			churn("hot.go", 16), churn("hot_test.go", 16)}},
	}
	// busy::Route calls hot::Parse: a change to Parse reaches Route.
	files[1].Edges = []codegraph.Edge{{Src: "busy::Route", Dst: "hot::Parse", Kind: "calls", Provenance: codegraph.ProvenanceExtracted,
		Confidence: 100, Line: 5}}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: files})

	_, r, err := f.graphs.GraphReport(ctx, f.writer, ref)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, h := range r.Hotspots {
		got = append(got, h.Key)
	}
	if strings.Join(got, ",") != "busy::Route,busy::B,busy::C,hot::Parse" {
		t.Fatalf("hotspots %v: want busy.go's three highest (12, 11, 10 x 64) then hot::Parse (20 x 16)", got)
	}
	if h := r.Hotspots[3]; h.Complexity != 20 || h.Nesting != 4 || h.Commits != 16 || h.Score != 320 || h.File != "hot.go" ||
		h.Language != "go" || h.StartLine != 3 {
		t.Errorf("hot::Parse: %+v", h)
	}
	if md := r.Markdown(codegraph.Graph{Repo: "r", Ref: "main"}); !strings.Contains(md, "## Hotspots") ||
		!strings.Contains(md, "| `busy::Route` | `busy.go` | 12 | 2 | 64 | 768 |") {
		t.Errorf("markdown:\n%s", md)
	}

	// graph_node: the file's churn on every node, and whether it is a hotspot.
	for key, want := range map[string]struct {
		commits int
		hot     bool
	}{
		"hot::Parse":     {16, true},
		"hot::Small":     {16, false}, // below the threshold
		"cold::Huge":     {0, false},  // its file has no churn
		"hot::TestParse": {16, false}, // test code
		"hot.go":         {16, false},
	} {
		_, d, err := f.graphs.Node(ctx, f.writer, ref, key, 0)
		if err != nil || d.FileCommits != want.commits || d.Hotspot != want.hot {
			t.Errorf("graph_node %s: file_commits %d, hotspot %v, %v; want %d, %v", key, d.FileCommits, d.Hotspot, err, want.commits, want.hot)
		}
	}
	if _, d, err := f.graphs.Node(ctx, f.writer, ref, "hot::Parse", 0); err != nil || d.Node.Complexity != 20 || d.Node.Nesting != 4 {
		t.Errorf("graph_node: %+v, %v", d.Node, err)
	}

	// graph_affected: the hotspots among the node and what depends on it.
	_, im, err := f.graphs.Affected(ctx, f.writer, ref, "hot::Parse", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	for _, h := range im.Hotspots {
		got = append(got, h.Key)
	}
	if strings.Join(got, ",") != "busy::Route,hot::Parse" {
		t.Errorf("graph_affected hotspots %v: want busy::Route (a dependent) then hot::Parse itself", got)
	}
	if _, im, err := f.graphs.Affected(ctx, f.writer, ref, "cold::Huge", 0, 0); err != nil || im.Hotspots == nil || len(im.Hotspots) != 0 {
		t.Errorf("graph_affected cold::Huge hotspots %v, %v: want an empty list", im.Hotspots, err)
	}

	_, found, err := f.graphs.FindNodes(ctx, f.writer, ref, "hot.go", nil, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range found {
		if n.Kind == codegraph.ChurnKind {
			t.Errorf("graph_find returned a churn node unasked: %+v", n)
		}
	}
	if _, found, err = f.graphs.FindNodes(ctx, f.writer, ref, "hot.go", []string{codegraph.ChurnKind}, "", 0); err != nil || len(found) != 1 || found[0].Key != codegraph.ChurnKey("hot.go") {
		t.Errorf("graph_find kinds=churn: %+v, %v; want hot.go's", found, err)
	}
}
