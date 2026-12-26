package server_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/graphsvc"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

// TestGraphHistory: the builder reads the branch's history, as the client
// read a checkout's, so two files that change together, with nothing in
// the code linking them, are a change pair in the graph.
func TestGraphHistory(t *testing.T) {
	t.Parallel()
	cg, fs, _ := servertest.GraphTestDB(t)
	var svc *graphsvc.Service
	s := servertest.NewWithGraph(t, func(git server.Git) server.Graph { svc = graphsvc.New(cg, fs, git); return svc })
	ts := httptest.NewServer(newConformance(t).wrap(server.New(s.Server)))
	t.Cleanup(ts.Close)
	h := &harness{t: t, srv: s, ts: ts}
	buildAll(t, h, svc)
	ctx := context.Background()
	// 110 commits: each changes notes.txt, and six of them change the two
	// packages' files together too.
	for i := range 110 {
		files := map[string]string{"notes.txt": fmt.Sprintf("note %d\n", i)}
		if i%18 == 0 {
			files["alpha/alpha.go"] = fmt.Sprintf("package alpha\n\n// V is %d.\nconst V = %d\n", i, i)
			files["beta/beta.go"] = fmt.Sprintf("package beta\n\n// V is %d.\nconst V = %d\n", i, i)
		}
		h.srv.Git.Push(fixture.RepoWidgets, "main", fmt.Sprintf("change %d", i), files)
	}
	buildAll(t, h, svc)
	bob := h.as(fixture.TokenBob)
	f, err := bob.FindGraphNodesWithResponse(ctx, "acme", "widgets", &client.FindGraphNodesParams{Q: "alpha", Kind: &[]string{"change_pair"}})
	want(t, "change pairs", f, err, 200)
	if !slices.ContainsFunc(f.JSON200.Nodes, func(n client.GraphNode) bool { return n.Kind == "change_pair" }) {
		t.Fatalf("no change pair for alpha: %+v", f.JSON200.Nodes)
	}
}

// TestGraphDrawing: once the analytics have run, the layout and the
// communities' links draw the whole graph; agents read the graph through
// the other reads, so the layout is refused them.
func TestGraphDrawing(t *testing.T) {
	t.Parallel()
	cg, fs, d := servertest.GraphTestDB(t)
	var svc *graphsvc.Service
	s := servertest.NewWithGraph(t, func(git server.Git) server.Graph { svc = graphsvc.New(cg, fs, git); return svc })
	ts := httptest.NewServer(newConformance(t).wrap(server.New(s.Server)))
	t.Cleanup(ts.Close)
	h := &harness{t: t, srv: s, ts: ts}
	buildAll(t, h, svc)
	ctx := context.Background()
	h.srv.Git.Push(fixture.RepoWidgets, "main", "code", map[string]string{
		"app/main.go": "package main\n\nimport \"widgets/lib\"\n\nfunc main() { lib.Run() }\n",
		"lib/lib.go":  "package lib\n\nfunc Run() { Clean() }\n",
		"lib/util.go": "package lib\n\nfunc Clean() {}\n",
	})
	buildAll(t, h, svc)
	bob := h.as(fixture.TokenBob)
	// include_source: the declarations' text, read from git, in the
	// listing; a budget too small for more than one leaves the rest out.
	yes := true
	f, err := bob.FindGraphNodesWithResponse(ctx, "acme", "widgets", &client.FindGraphNodesParams{Q: "Run", IncludeSource: &yes})
	want(t, "find with source", f, err, 200)
	i := slices.IndexFunc(f.JSON200.Nodes, func(n client.GraphNode) bool { return n.Name == "Run" })
	if i < 0 || f.JSON200.Nodes[i].Source == nil || !strings.Contains(f.JSON200.Nodes[i].Source.Text, "func Run() { Clean() }") {
		t.Fatalf("find with source: %+v", f.JSON200.Nodes)
	}
	n, err := bob.GetGraphNodeWithResponse(ctx, "acme", "widgets", f.JSON200.Nodes[i].Key, &client.GetGraphNodeParams{IncludeSource: &yes})
	want(t, "node with source", n, err, 200)
	if n.JSON200.Node.Source == nil || !strings.Contains(n.JSON200.Node.Source.Text, "func Run()") {
		t.Fatalf("node with source: %+v", n.JSON200.Node)
	}
	if n, err = bob.GetGraphNodeWithResponse(ctx, "acme", "widgets", f.JSON200.Nodes[i].Key, nil); err != nil || n.JSON200.Node.Source != nil {
		t.Fatalf("node without source: %v %+v", err, n.JSON200.Node)
	}
	l, err := bob.GetGraphLayoutWithResponse(ctx, "acme", "widgets", nil)
	want(t, "layout before analytics", l, err, 200)
	if !l.JSON200.AnalyticsPending || len(l.JSON200.Nodes) != 0 {
		t.Fatalf("layout before analytics: %+v", l.JSON200)
	}
	if _, err := codegraph.NewMaintainer(d.Graph).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	l, err = bob.GetGraphLayoutWithResponse(ctx, "acme", "widgets", nil)
	want(t, "layout", l, err, 200)
	b := l.JSON200
	if b.AnalyticsPending || len(b.Nodes) == 0 || b.Total != int64(len(b.Nodes)) || len(b.Edges) == 0 {
		t.Fatalf("layout: %+v", b)
	}
	for _, e := range b.Edges {
		if e.S >= len(b.Nodes) || e.T >= len(b.Nodes) || e.K >= len(b.Kinds) {
			t.Fatalf("edge %+v out of range", e)
		}
	}
	if !slices.ContainsFunc(b.Nodes, func(n client.GraphLayoutNode) bool { return n.Name == "Run" }) {
		t.Errorf("no Run in %+v", b.Nodes)
	}
	cl, err := bob.GetGraphCommunityLinksWithResponse(ctx, "acme", "widgets", nil)
	want(t, "community links", cl, err, 200)
	if cl.JSON200.AnalyticsPending || len(cl.JSON200.Communities) == 0 || cl.JSON200.Total == 0 {
		t.Fatalf("community links: %+v", cl.JSON200)
	}
	for _, l := range cl.JSON200.Links {
		if l.Src < 0 || l.Dst < 0 || l.Src >= len(cl.JSON200.Communities) || l.Dst >= len(cl.JSON200.Communities) || l.Src == l.Dst || l.Edges < 1 {
			t.Fatalf("link %+v doesn't index communities %+v", l, cl.JSON200.Communities)
		}
	}
	r, err := h.as(fixture.TokenAgentBob).GetGraphLayoutWithResponse(ctx, "acme", "widgets", nil)
	want(t, "an agent's layout", r, err, 403)

	// Export: each format a download, never rendered on the forge's origin.
	for format, inBody := range map[client.ExportGraphParamsFormat]string{"graphml": "<graphml", "json": `"Run"`, "svg": "<svg",
		"cypher": "CREATE", "obsidian": "PK"} {
		e, err := bob.ExportGraphWithResponse(ctx, "acme", "widgets", &client.ExportGraphParams{Format: format})
		if err != nil || e.StatusCode() != 200 {
			t.Fatalf("export %s: %v %d %s", format, err, e.StatusCode(), e.Body)
		}
		hd := e.HTTPResponse.Header
		if hd.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(hd.Get("Content-Disposition"), "attachment; filename=widgets-main.") ||
			hd.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(hd.Get("Content-Security-Policy"), "sandbox") {
			t.Errorf("export %s headers %v", format, hd)
		}
		if !strings.Contains(string(e.Body), inBody) {
			t.Errorf("export %s: %.200s", format, e.Body)
		}
		if e.HTTPResponse.Trailer.Get("X-Hagane-Truncated") != "false" {
			t.Errorf("export %s trailer %v", format, e.HTTPResponse.Trailer)
		}
	}
	e, err := bob.ExportGraphWithResponse(ctx, "acme", "widgets", &client.ExportGraphParams{Format: "json", Ref: new(client.GraphBranchParam("dev"))})
	if err != nil || e.StatusCode() != 404 || code(t, e.Body) != "graph_not_built" {
		t.Fatalf("export of a branch with no graph: %v %d %s", err, e.StatusCode(), e.Body)
	}
	e, err = h.as(fixture.TokenAgentBob).ExportGraphWithResponse(ctx, "acme", "widgets", &client.ExportGraphParams{Format: "json"})
	if err != nil || e.StatusCode() != 403 {
		t.Fatalf("an agent's export: %v %d", err, e.StatusCode())
	}
}
