package server_test

import (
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

// newGraphHarness is newHarness on a real code graph database, with
// widgets' main branch in it: app/main.go's main calls lib.Run, which calls
// lib.Clean. It skips without the graph database (make test-graph).
func newGraphHarness(t *testing.T) *harness {
	t.Helper()
	cg, fs := servertest.GraphDB(t)
	s := servertest.NewWithGraph(t, func(git server.Git) server.Graph { return graphsvc.New(cg, fs, git) })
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
	// feature/x adds lib/extra.go, whose Extra calls Run.
	servertest.IngestGraph(t, cg, fixture.RepoWidgets, fixture.OrgAcme, "widgets", "feature/x", s.Git.Tip(fixture.RepoWidgets, "feature/x"),
		[]codegraph.File{
			servertest.GoFile("app/main.go", []string{"main"}, map[string]string{"main": "lib/lib.go::Run"}),
			servertest.GoFile("lib/lib.go", []string{"Run", "Helper"}, map[string]string{"Run": "lib/util.go::Clean"}),
			servertest.GoFile("lib/util.go", []string{"Clean"}, nil),
			servertest.GoFile("lib/extra.go", []string{"Extra"}, map[string]string{"Extra": "lib/lib.go::Run"}),
		})
	ts := httptest.NewServer(newConformance(t).wrap(server.New(s.Server)))
	t.Cleanup(ts.Close)
	return &harness{t: t, srv: s, ts: ts}
}

// TestGraphChangeReads: lookups, a comparison of two branches, a change's
// impact by branch, and the rules, against a real graph.
func TestGraphChangeReads(t *testing.T) {
	t.Parallel()
	h := newGraphHarness(t)
	bob := h.as(fixture.TokenBob)

	for op, want := range map[string]string{
		"def":     "lib/lib.go:1  function  Run  func Run()",
		"callers": "app/main.go:3  function  main",
		"callees": "lib/util.go:1  function  Clean",
	} {
		r, err := bob.LookupGraphWithResponse(ctx, "acme", "widgets", &client.LookupGraphParams{Op: client.LookupGraphParamsOp(op), Node: "Run"})
		if err != nil || r.StatusCode() != 200 || !strings.HasPrefix(r.JSON200.Text, "# untrusted data") || !strings.Contains(r.JSON200.Text, "\n"+want+"\n") {
			t.Errorf("lookup %s: %v %s", op, err, r.Body)
		}
	}
	r, err := bob.LookupGraphWithResponse(ctx, "acme", "widgets", &client.LookupGraphParams{Op: "chain", Node: "app/main.go::main", To: ptr("Clean")})
	if err != nil || r.StatusCode() != 200 || strings.Count(r.JSON200.Text, "via calls") != 2 {
		t.Errorf("lookup chain: %v %s", err, r.Body)
	}
	if r, _ := bob.LookupGraphWithResponse(ctx, "acme", "widgets", &client.LookupGraphParams{Op: "chain", Node: "Run"}); r.StatusCode() != 400 {
		t.Errorf("chain without to: %d %s", r.StatusCode(), r.Body)
	}

	cmp, err := bob.CompareGraphBranchesWithResponse(ctx, "acme", "widgets", &client.CompareGraphBranchesParams{Head: "feature/x"})
	if err != nil || cmp.StatusCode() != 200 || cmp.JSON200.BaseRef != "main" || cmp.JSON200.Nodes.Added != 2 || cmp.JSON200.Edges.Added == 0 {
		t.Fatalf("compare: %v %s", err, cmp.Body)
	}
	// A head with no graph is named as the branch without one.
	if r, _ := bob.CompareGraphBranchesWithResponse(ctx, "acme", "widgets", &client.CompareGraphBranchesParams{Head: "nope"}); r.StatusCode() != 404 ||
		code(t, r.Body) != "graph_not_built" || !strings.Contains(string(r.Body), "nope") {
		t.Fatalf("compare with no head graph: %d %s", r.StatusCode(), r.Body)
	}

	im, err := bob.GetGraphImpactWithResponse(ctx, "acme", "widgets", &client.GetGraphImpactParams{File: &[]string{"lib/util.go"}})
	if err != nil || im.StatusCode() != 200 || im.JSON200.Mode != "files" || im.JSON200.Changed == 0 || im.JSON200.Dependents == 0 {
		t.Fatalf("impact by files: %v %s", err, im.Body)
	}
	if im, err = bob.GetGraphImpactWithResponse(ctx, "acme", "widgets", &client.GetGraphImpactParams{Head: ptr("feature/x")}); err != nil ||
		im.StatusCode() != 200 || im.JSON200.Mode != "graph" || val(im.JSON200.HeadRef) != "feature/x" {
		t.Fatalf("impact by head: %v %s", err, im.Body)
	}
	if r, _ := bob.GetGraphImpactWithResponse(ctx, "acme", "widgets", nil); r.StatusCode() != 400 {
		t.Fatalf("impact of nothing: %d %s", r.StatusCode(), r.Body)
	}

	// widgets has no .codeboard/rules: nothing to check.
	rules, err := bob.CheckGraphRulesWithResponse(ctx, "acme", "widgets", &client.CheckGraphRulesParams{Baseline: ptr("feature/x")})
	if err != nil || rules.StatusCode() != 200 || rules.JSON200.Summary.Rules != 0 || val(rules.JSON200.BaselineRef) != "feature/x" {
		t.Fatalf("rules: %v %s", err, rules.Body)
	}
}

// TestGraphReadsOnTheGraphDatabase: every graph read against a real graph,
// its responses checked against the spec (conformance).
func TestGraphReadsOnTheGraphDatabase(t *testing.T) {
	t.Parallel()
	h := newGraphHarness(t)
	bob := h.as(fixture.TokenBob)
	tip := h.srv.Git.Tip(fixture.RepoWidgets, "main")
	const run, clean = "lib/lib.go::Run", "lib/util.go::Clean"

	br, err := bob.ListGraphBranchesWithResponse(ctx, "acme", "widgets", nil)
	if err != nil || br.StatusCode() != 200 || len(br.JSON200.Branches) != 2 || !slices.ContainsFunc(br.JSON200.Branches,
		func(b client.GraphBranch) bool { return b.Ref == "main" && b.CommitId == tip }) {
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
	if r, _ := bob.ListGraphHubsWithResponse(ctx, "acme", "widgets", &client.ListGraphHubsParams{Ref: ptr("dev")}); r.StatusCode() != 404 || code(t, r.Body) != "graph_not_built" {
		t.Fatalf("no graph: %d %s", r.StatusCode(), r.Body)
	}
	carol := h.as(fixture.TokenCarol)
	if r, _ := carol.ListGraphDependentsWithResponse(ctx, "acme", "widgets", clean, nil); r.StatusCode() != 404 || code(t, r.Body) != "not_found" {
		t.Fatalf("carol: %d %s", r.StatusCode(), r.Body)
	}
}

// TestGraphFindings: CI uploads a branch's SARIF; the repo's writers list
// it, each finding in its declaration; agents can't upload, and readers
// who can't write can't list.
func TestGraphFindings(t *testing.T) {
	t.Parallel()
	h := newGraphHarness(t)
	bob := h.as(fixture.TokenBob)
	tip := h.srv.Git.Tip(fixture.RepoWidgets, "main")
	sarif := map[string]any{"version": "2.1.0", "runs": []any{map[string]any{
		"tool": map[string]any{"driver": map[string]any{"name": "vet", "rules": []any{map[string]any{"id": "nilness"}}}},
		"results": []any{map[string]any{"ruleId": "nilness", "level": "error", "message": map[string]any{"text": "nil dereference"},
			"locations": []any{map[string]any{"physicalLocation": map[string]any{
				"artifactLocation": map[string]any{"uri": "lib/util.go"}, "region": map[string]any{"startLine": 3}}}}}},
	}}}
	up, err := bob.UploadGraphFindingsWithResponse(ctx, "acme", "widgets", client.GraphFindingsUpload{Ref: "main", CommitId: tip, Sarif: sarif})
	if err != nil || up.StatusCode() != 200 || len(up.JSON200.Tools) != 1 || up.JSON200.Tools[0].Stored != 1 || !up.JSON200.Tools[0].Baseline {
		t.Fatalf("upload: %v %s", err, up.Body)
	}
	if last := h.srv.Last(t); last.Event != "graph.findings.uploaded" || last.Actor != "bob" {
		t.Fatalf("audit: %+v", last)
	}
	l, err := bob.ListGraphFindingsWithResponse(ctx, "acme", "widgets", nil)
	if err != nil || l.StatusCode() != 200 || len(l.JSON200.Findings) != 1 || val(l.JSON200.Findings[0].Node) != "lib/util.go::Clean" {
		t.Fatalf("list: %v %s", err, l.Body)
	}
	// The node and report reads show them to the repo's writers, and to
	// no one else.
	n, err := bob.GetGraphNodeWithResponse(ctx, "acme", "widgets", "lib/util.go::Clean", nil)
	if err != nil || n.StatusCode() != 200 || n.JSON200.Findings == nil || n.JSON200.Findings.Total != 1 ||
		n.JSON200.Findings.Findings[0].RuleId != "nilness" {
		t.Fatalf("node findings: %v %s", err, n.Body)
	}
	rep, err := bob.GetGraphReportWithResponse(ctx, "acme", "widgets", &client.GetGraphReportParams{Markdown: new(true)})
	if err != nil || rep.StatusCode() != 200 || rep.JSON200.Findings == nil || rep.JSON200.Findings.Total != 1 ||
		!strings.Contains(val(rep.JSON200.Markdown), "nilness") {
		t.Fatalf("report findings: %v %s", err, rep.Body)
	}
	ro := h.as(fixture.TokenBobReadOnly)
	if n, err := ro.GetGraphNodeWithResponse(ctx, "acme", "widgets", "lib/util.go::Clean", nil); err != nil || n.StatusCode() != 200 || n.JSON200.Findings != nil {
		t.Fatalf("read-only node: %v %s", err, n.Body)
	}
	if r, err := ro.GetGraphReportWithResponse(ctx, "acme", "widgets", &client.GetGraphReportParams{Markdown: new(true)}); err != nil ||
		r.StatusCode() != 200 || r.JSON200.Findings != nil || strings.Contains(val(r.JSON200.Markdown), "nilness") {
		t.Fatalf("read-only report: %v %s", err, r.Body)
	}
	// The branch needs a graph; the SARIF must parse.
	if r, _ := bob.UploadGraphFindingsWithResponse(ctx, "acme", "widgets", client.GraphFindingsUpload{Ref: "dev", CommitId: tip, Sarif: sarif}); r.StatusCode() != 404 ||
		code(t, r.Body) != "graph_not_built" {
		t.Fatalf("no graph: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := bob.UploadGraphFindingsWithResponse(ctx, "acme", "widgets", client.GraphFindingsUpload{Ref: "main", CommitId: tip,
		Sarif: map[string]any{"runs": "no"}}); r.StatusCode() != 400 {
		t.Fatalf("bad SARIF: %d %s", r.StatusCode(), r.Body)
	}
	// Agents can't upload: findings are evidence reviews rely on.
	if r, _ := h.as(fixture.TokenAgentBob).UploadGraphFindingsWithResponse(ctx, "acme", "widgets", client.GraphFindingsUpload{Ref: "main", CommitId: tip, Sarif: sarif}); r.StatusCode() != 403 {
		t.Fatalf("agent upload: %d %s", r.StatusCode(), r.Body)
	}
	// Carol reads the public site, but findings are its writers'.
	if r, _ := h.as(fixture.TokenCarol).ListGraphFindingsWithResponse(ctx, "acme", "site", nil); r.StatusCode() != 403 && r.StatusCode() != 404 {
		t.Fatalf("carol's findings on site: %d %s", r.StatusCode(), r.Body)
	}

	// Style findings (a note) are dropped until an admin keeps them.
	style := map[string]any{"version": "2.1.0", "runs": []any{map[string]any{
		"tool": map[string]any{"driver": map[string]any{"name": "lint", "rules": []any{map[string]any{"id": "naming"}}}},
		"results": []any{map[string]any{"ruleId": "naming", "level": "note", "message": map[string]any{"text": "rename it"},
			"locations": []any{map[string]any{"physicalLocation": map[string]any{
				"artifactLocation": map[string]any{"uri": "lib/util.go"}, "region": map[string]any{"startLine": 3}}}}}},
	}}}
	styleCount := func(what string) int {
		t.Helper()
		l, err := bob.ListGraphFindingsWithResponse(ctx, "acme", "widgets", &client.ListGraphFindingsParams{Tool: ptr("lint")})
		if err != nil || l.StatusCode() != 200 {
			t.Fatalf("%s: %v %s", what, err, l.Body)
		}
		return len(l.JSON200.Findings)
	}
	upload := func() {
		t.Helper()
		if r, err := bob.UploadGraphFindingsWithResponse(ctx, "acme", "widgets", client.GraphFindingsUpload{Ref: "main", CommitId: tip, Sarif: style}); err != nil || r.StatusCode() != 200 {
			t.Fatalf("style upload: %v %s", err, r.Body)
		}
	}
	upload()
	if n := styleCount("style off"); n != 0 {
		t.Fatalf("a style finding was kept with style off: %d", n)
	}
	on, off := true, false
	if r, _ := bob.UpdateGraphSettingsWithResponse(ctx, "acme", "widgets", client.UpdateGraphSettings{StyleFindings: &on}); r.StatusCode() != 403 {
		t.Fatalf("a writer keeps style findings: %d %s", r.StatusCode(), r.Body)
	}
	alice := h.as(fixture.TokenAlice)
	st, err := alice.UpdateGraphSettingsWithResponse(ctx, "acme", "widgets", client.UpdateGraphSettings{StyleFindings: &on})
	if err != nil || st.StatusCode() != 200 || !st.JSON200.StyleFindings || st.JSON200.FetchDependencies {
		t.Fatalf("style on: %v %s", err, st.Body)
	}
	upload()
	if n := styleCount("style on"); n != 1 {
		t.Fatalf("style findings with style on: %d", n)
	}
	if g, err := bob.GetGraphSettingsWithResponse(ctx, "acme", "widgets"); err != nil || !g.JSON200.StyleFindings {
		t.Fatalf("settings: %v %s", err, g.Body)
	}
	if st, err = alice.UpdateGraphSettingsWithResponse(ctx, "acme", "widgets", client.UpdateGraphSettings{StyleFindings: &off}); err != nil || st.StatusCode() != 200 {
		t.Fatalf("style off: %v %s", err, st.Body)
	}
	if n := styleCount("style off again"); n != 0 {
		t.Fatalf("style findings kept after turning it off: %d", n)
	}
}

// TestGraphSearch: grep finds lines at the graph's commit, each in its
// declaration; semantic search, with no embedding model, is 503.
func TestGraphSearch(t *testing.T) {
	t.Parallel()
	h := newGraphHarness(t)
	bob := h.as(fixture.TokenBob)
	r, err := bob.SearchGraphCodeWithResponse(ctx, "acme", "widgets", &client.SearchGraphCodeParams{Pattern: "clean"})
	if err != nil || r.StatusCode() != 200 {
		t.Fatalf("grep: %v %s", err, r.Body)
	}
	got := []string{}
	for _, m := range r.JSON200.Matches {
		got = append(got, fmt.Sprintf("%s:%d %s %s", m.File, m.Line, val(m.Node), m.Text))
	}
	want := []string{"lib/lib.go:4 lib/lib.go::Run Clean()", "lib/util.go:3 lib/util.go::Clean func Clean() {}"}
	if !slices.Equal(got, want) || r.JSON200.Files != 2 || r.JSON200.Capped || r.JSON200.CommitId != h.srv.Git.Tip(fixture.RepoWidgets, "main") {
		t.Fatalf("grep: %q, want %q (%s)", got, want, r.Body)
	}
	// A regular expression, under a path, case-sensitively, capped.
	r, err = bob.SearchGraphCodeWithResponse(ctx, "acme", "widgets", &client.SearchGraphCodeParams{Pattern: "^func (Run|Helper)",
		Regex: ptr(true), CaseSensitive: ptr(true), PathPrefix: ptr("lib/"), Limit: ptr(1)})
	if err != nil || r.StatusCode() != 200 || len(r.JSON200.Matches) != 1 || !r.JSON200.Capped || val(r.JSON200.Matches[0].Node) != "lib/lib.go::Run" {
		t.Fatalf("grep regex: %v %s", err, r.Body)
	}
	if r, _ := bob.SearchGraphCodeWithResponse(ctx, "acme", "widgets", &client.SearchGraphCodeParams{Pattern: "Run", Ref: ptr("dev")}); r.StatusCode() != 404 ||
		code(t, r.Body) != "graph_not_built" {
		t.Fatalf("grep, no graph: %d %s", r.StatusCode(), r.Body)
	}
	s, err := bob.SearchGraphSemanticWithResponse(ctx, "acme", "widgets", &client.SearchGraphSemanticParams{Q: "cleans up"})
	if err != nil || s.StatusCode() != 503 || code(t, s.Body) != "semantic_unavailable" {
		t.Fatalf("semantic: %v %d %s", err, s.StatusCode(), s.Body)
	}
}

// TestGraphReportMarkdown: the report as GRAPH_REPORT.md has it, on asking.
func TestGraphReportMarkdown(t *testing.T) {
	t.Parallel()
	h := newGraphHarness(t)
	bob := h.as(fixture.TokenBob)
	r, err := bob.GetGraphReportWithResponse(ctx, "acme", "widgets", &client.GetGraphReportParams{Markdown: ptr(true)})
	if err != nil || r.StatusCode() != 200 || !strings.HasPrefix(val(r.JSON200.Markdown), "# Graph report: widgets@main") {
		t.Fatalf("markdown: %v %s", err, r.Body)
	}
	if r, _ = bob.GetGraphReportWithResponse(ctx, "acme", "widgets", nil); r.JSON200 == nil || r.JSON200.Markdown != nil {
		t.Fatalf("no markdown unasked: %s", r.Body)
	}
}
