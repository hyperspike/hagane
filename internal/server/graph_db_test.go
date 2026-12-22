package server_test

import (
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

// newGraphHarness is newHarness on a real code graph database, with
// widgets' main branch in it: app/main.go's main calls lib.Run, which calls
// lib.Clean. It skips without the graph database (make test-graph).
func newGraphHarness(t *testing.T) *harness {
	t.Helper()
	cg := servertest.GraphDB(t)
	s := servertest.NewWithGraph(t, func(git server.Git) server.Graph { return graphsvc.New(cg, git) })
	s.Git.Push(fixture.RepoWidgets, "main", "Add lib", map[string]string{
		"app/main.go": "package main\n\nimport \"widgets/lib\"\n\nfunc main() { lib.Run() }\n",
		"lib/lib.go":  "package lib\n\nfunc Run() {\n\tClean()\n}\n\n\n\n\n\nfunc Helper() {}\n",
		"lib/util.go": "package lib\n\nfunc Clean() {}\n",
	})
	servertest.IngestGraph(t, cg, fixture.RepoWidgets, fixture.OrgAcme, "widgets", "main", s.Git.Tip(fixture.RepoWidgets, "main"),
		[]codegraph.File{
			servertest.GoFile("app/main.go", []string{"main"}, map[string]string{"main": "lib/lib.go::Run"}),
			servertest.GoFile("lib/lib.go", []string{"Run", "Helper"}, map[string]string{"Run": "lib/util.go::Clean"}),
			servertest.GoFile("lib/util.go", []string{"Clean"}, nil),
		})
	ts := httptest.NewServer(newConformance(t).wrap(server.New(s.Server)))
	t.Cleanup(ts.Close)
	return &harness{t: t, srv: s, ts: ts}
}

// TestGraphReadsOnTheGraphDatabase: every graph read against a real graph,
// its responses checked against the spec (conformance).
func TestGraphReadsOnTheGraphDatabase(t *testing.T) {
	h := newGraphHarness(t)
	bob := h.as(fixture.TokenBob)
	tip := h.srv.Git.Tip(fixture.RepoWidgets, "main")
	const run, clean = "lib/lib.go::Run", "lib/util.go::Clean"

	br, err := bob.ListGraphBranchesWithResponse(ctx, "acme", "widgets", nil)
	if err != nil || br.StatusCode() != 200 || len(br.JSON200.Branches) != 1 || br.JSON200.Branches[0].CommitId != tip {
		t.Fatalf("branches: %v %s", err, br.Body)
	}

	rep, err := bob.GetGraphReportWithResponse(ctx, "acme", "widgets", nil)
	if err != nil || rep.StatusCode() != 200 || rep.JSON200.Stats.Files != 3 || rep.JSON200.CommitId != tip {
		t.Fatalf("report: %v %s", err, rep.Body)
	}

	find, err := bob.FindGraphNodesWithResponse(ctx, "acme", "widgets", &client.FindGraphNodesParams{Q: "Run"})
	if err != nil || find.StatusCode() != 200 || len(find.JSON200.Nodes) == 0 || find.JSON200.Nodes[0].Key != run || find.JSON200.Approximate {
		t.Fatalf("find: %v %s", err, find.Body)
	}
	// A typo finds approximate matches, marked so.
	if f, _ := bob.FindGraphNodesWithResponse(ctx, "acme", "widgets", &client.FindGraphNodesParams{Q: "Cleen"}); f.StatusCode() != 200 ||
		(len(f.JSON200.Nodes) > 0 && !f.JSON200.Approximate) {
		t.Fatalf("find a typo: %s", f.Body)
	}

	node, err := bob.GetGraphNodeWithResponse(ctx, "acme", "widgets", run, nil)
	if err != nil || node.StatusCode() != 200 || len(node.JSON200.Neighbors) != 3 {
		t.Fatalf("node: %v %s", err, node.Body)
	}

	nb, err := bob.ListGraphNeighborsWithResponse(ctx, "acme", "widgets", run, &client.ListGraphNeighborsParams{
		Direction: ptr(client.ListGraphNeighborsParamsDirection("in")), EdgeKind: &[]string{"calls"}})
	if err != nil || nb.StatusCode() != 200 || len(nb.JSON200.Neighbors) != 1 || nb.JSON200.Neighbors[0].Node.Key != "app/main.go::main" {
		t.Fatalf("neighbours: %v %s", err, nb.Body)
	}

	tr, err := bob.TraverseGraphWithResponse(ctx, "acme", "widgets", "app/main.go::main", &client.TraverseGraphParams{
		Direction: ptr(client.TraverseGraphParamsDirection("out")), EdgeKind: &[]string{"calls"}, Depth: ptr(3),
		Diagram: ptr(client.TraverseGraphParamsDiagram("mermaid"))})
	if err != nil || tr.StatusCode() != 200 || len(tr.JSON200.Nodes) < 3 || !strings.Contains(val(tr.JSON200.Mermaid), "flowchart") {
		t.Fatalf("traverse: %v %s", err, tr.Body)
	}

	path, err := bob.FindGraphPathWithResponse(ctx, "acme", "widgets", &client.FindGraphPathParams{From: "app/main.go::main", To: clean})
	if err != nil || path.StatusCode() != 200 || !path.JSON200.Found || val(path.JSON200.Direction) != "forward" || len(path.JSON200.Steps) != 3 {
		t.Fatalf("path: %v %s", err, path.Body)
	}

	dep, err := bob.ListGraphDependentsWithResponse(ctx, "acme", "widgets", clean, nil)
	if err != nil || dep.StatusCode() != 200 {
		t.Fatalf("dependents: %v %s", err, dep.Body)
	}
	var keys []string
	for _, n := range dep.JSON200.Dependents {
		keys = append(keys, n.Key)
	}
	if !slices.Contains(keys, run) || !slices.Contains(keys, "app/main.go::main") {
		t.Fatalf("dependents of Clean: %v", keys)
	}

	if r, err := bob.ListGraphHubsWithResponse(ctx, "acme", "widgets", nil); err != nil || r.StatusCode() != 200 {
		t.Fatalf("hubs: %v %s", err, r.Body)
	}
	if r, err := bob.ListGraphCommunitiesWithResponse(ctx, "acme", "widgets", nil); err != nil || r.StatusCode() != 200 {
		t.Fatalf("communities: %v %s", err, r.Body)
	}
	// Communities are found by the graph worker, which hasn't run.
	if r, err := bob.GetGraphCommunityWithResponse(ctx, "acme", "widgets", 0, nil); err != nil || r.StatusCode() != 404 {
		t.Fatalf("community 0: %v %d %s", err, r.StatusCode(), r.Body)
	}
	if r, err := bob.ListGraphCyclesWithResponse(ctx, "acme", "widgets", nil); err != nil || r.StatusCode() != 200 || r.JSON200.Total != 0 {
		t.Fatalf("cycles: %v %s", err, r.Body)
	}

	q, err := bob.QueryGraphWithResponse(ctx, "acme", "widgets", &client.QueryGraphParams{Q: "how does Run clean up", Snippets: ptr(true)})
	if err != nil || q.StatusCode() != 200 || !strings.Contains(q.JSON200.Text, "Run") {
		t.Fatalf("query: %v %s", err, q.Body)
	}

	// Source comes from git at the graph's commit.
	src, err := bob.GetGraphSourceWithResponse(ctx, "acme", "widgets", run, nil)
	if err != nil || src.StatusCode() != 200 || !strings.HasPrefix(src.JSON200.Text, "package lib\n\nfunc Run() {") || src.JSON200.CommitId != tip {
		t.Fatalf("source: %v %s", err, src.Body)
	}

	// ETags revalidate.
	again, err := bob.FindGraphPathWithResponse(ctx, "acme", "widgets", &client.FindGraphPathParams{From: "app/main.go::main", To: clean,
		IfNoneMatch: ptr(path.HTTPResponse.Header.Get("ETag"))})
	if err != nil || again.StatusCode() != 304 {
		t.Fatalf("path revalidated: %v %d", err, again.StatusCode())
	}

	// What isn't there: a key the graph lacks, a branch with no graph, and
	// a repo carol can't read, all 404.
	if r, _ := bob.ListGraphDependentsWithResponse(ctx, "acme", "widgets", "lib/gone.go::Gone", nil); r.StatusCode() != 404 || code(t, r.Body) != "not_found" {
		t.Fatalf("no such node: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := bob.ListGraphHubsWithResponse(ctx, "acme", "widgets", &client.ListGraphHubsParams{Ref: ptr("feature/x")}); r.StatusCode() != 404 || code(t, r.Body) != "graph_not_built" {
		t.Fatalf("no graph: %d %s", r.StatusCode(), r.Body)
	}
	carol := h.as(fixture.TokenCarol)
	if r, _ := carol.ListGraphDependentsWithResponse(ctx, "acme", "widgets", clean, nil); r.StatusCode() != 404 || code(t, r.Body) != "not_found" {
		t.Fatalf("carol: %d %s", r.StatusCode(), r.Body)
	}
}
