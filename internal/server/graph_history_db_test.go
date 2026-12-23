package server_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"slices"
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
	r, err := h.as(fixture.TokenAgentBob).GetGraphLayoutWithResponse(ctx, "acme", "widgets", nil)
	want(t, "an agent's layout", r, err, 403)
}
