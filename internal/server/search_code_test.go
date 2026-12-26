package server_test

import (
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

// newCodeSearchHarness is newHarness on a real code graph database, with
// graphs of widgets' main and feature/x and of site's main, and with
// indexed their text too, as builds index it. It skips without the graph
// database (make graph-db).
func newCodeSearchHarness(t *testing.T, indexed bool) *harness {
	t.Helper()
	cg, fs := servertest.GraphDB(t)
	s := servertest.NewWithGraph(t, func(git server.Git) server.Graph { return graphsvc.New(cg, fs, git) })
	lib := map[string]string{
		"lib/lib.go":  "package lib\n\nfunc Run() {\n\tClean()\n}\n\n\n\n\n\nfunc Helper() {}\n", // as GoFile places them
		"lib/util.go": "package lib\n\nfunc Clean() {}\n",
	}
	s.Git.Push(fixture.RepoWidgets, "main", "Add lib", lib)
	s.Git.Push(fixture.RepoWidgets, "feature/x", "Add lib", lib)
	s.Git.Push(fixture.RepoWidgets, "feature/x", "Add extra", map[string]string{
		"lib/extra.go": "package lib\n\nfunc Extra() { Run() }\n",
	})
	s.Git.Push(fixture.RepoSite, "main", "Add the page", map[string]string{
		"web/page.go": "package web\n\nfunc Render() {\n\tcleanCache()\n}\n",
	})
	files := []codegraph.File{
		servertest.GoFile("lib/lib.go", []string{"Run", "Helper"}, map[string]string{"Run": "lib/util.go::Clean"}),
		servertest.GoFile("lib/util.go", []string{"Clean"}, nil),
	}
	servertest.IngestGraph(t, cg, fixture.RepoWidgets, fixture.OrgAcme, "widgets", "main", s.Git.Tip(fixture.RepoWidgets, "main"), files)
	servertest.IngestGraph(t, cg, fixture.RepoWidgets, fixture.OrgAcme, "widgets", "feature/x", s.Git.Tip(fixture.RepoWidgets, "feature/x"),
		append(files, servertest.GoFile("lib/extra.go", []string{"Extra"}, map[string]string{"Extra": "lib/lib.go::Run"})))
	servertest.IngestGraph(t, cg, fixture.RepoSite, fixture.OrgAcme, "site", "main", s.Git.Tip(fixture.RepoSite, "main"),
		[]codegraph.File{servertest.GoFile("web/page.go", []string{"Render"}, nil)})
	if indexed {
		for _, b := range []struct{ repo, branch string }{{fixture.RepoWidgets, "main"}, {fixture.RepoWidgets, "feature/x"}, {fixture.RepoSite, "main"}} {
			servertest.IndexGraphText(t, cg, s.Git, b.repo, fixture.OrgAcme, b.branch, s.Git.Tip(b.repo, b.branch))
		}
	}
	ts := httptest.NewServer(newConformance(t).wrap(server.New(s.Server)))
	t.Cleanup(ts.Close)
	return &harness{t: t, srv: s, ts: ts}
}

// TestSearchCode: code search covers the repos whose code each caller
// can read: widgets (private, bob's) and site (public) have graphs,
// handbook (internal) has none. It answers the same whether it reads
// their indexed text in one query or greps each repo, as it does for a
// graph built before its text was indexed.
func TestSearchCode(t *testing.T) {
	t.Parallel()
	for _, indexed := range []bool{false, true} {
		t.Run(map[bool]string{false: "grep", true: "indexed"}[indexed], func(t *testing.T) { testSearchCode(t, indexed) })
	}
}

func testSearchCode(t *testing.T, indexed bool) {
	h := newCodeSearchHarness(t, indexed)

	type result struct {
		lines                          []string
		searched, withoutGraph, notYet int
		capped                         bool
	}
	search := func(c *client.ClientWithResponses, q string, limit int) result {
		t.Helper()
		p := &client.SearchCodeParams{Q: q}
		if limit > 0 {
			p.Limit = &limit
		}
		r, err := c.SearchCodeWithResponse(ctx, p)
		want(t, "code "+q, r, err, 200)
		out := result{lines: []string{}, searched: r.JSON200.Repositories.Searched, withoutGraph: r.JSON200.Repositories.WithoutGraph,
			notYet: r.JSON200.Repositories.NotSearched, capped: r.JSON200.Capped}
		for _, m := range r.JSON200.Items {
			out.lines = append(out.lines, fmt.Sprintf("%s/%s@%s %s:%d %s", m.Repository.Owner, m.Repository.Name, m.Ref, m.File, m.Line, val(m.Node)))
		}
		return out
	}
	check := func(what string, got result, lines []string, searched, withoutGraph int, capped bool) {
		t.Helper()
		if !slices.Equal(got.lines, lines) || got.searched != searched || got.withoutGraph != withoutGraph || got.notYet != 0 || got.capped != capped {
			t.Fatalf("%s: got %+v\nwant lines %q, searched %d, without a graph %d, capped %v", what, got, lines, searched, withoutGraph, capped)
		}
	}
	site := "acme/site@main web/page.go:4 web/page.go::Render"
	widgets := []string{"acme/widgets@main lib/lib.go:4 lib/lib.go::Run", "acme/widgets@main lib/util.go:3 lib/util.go::Clean"}

	// By repo, then path and line; handbook has no graph to search.
	check("bob", search(h.as(fixture.TokenBob), "clean", 0), append([]string{site}, widgets...), 2, 1, false)
	check("dave can't read widgets", search(h.as(fixture.TokenDave), "clean", 0), []string{site}, 1, 1, false)
	check("carol, of another enterprise", search(h.as(fixture.TokenCarol), "clean", 0), []string{site}, 1, 0, false)
	check("anonymous", search(h.as(""), "clean", 0), []string{site}, 1, 0, false)
	check("a repo:read token reads code", search(h.as(fixture.TokenBobReadOnly), "clean", 0), append([]string{site}, widgets...), 2, 1, false)

	// Qualifiers.
	check("one repo", search(h.as(fixture.TokenBob), "clean repo:acme/widgets", 0), widgets, 1, 0, false)
	check("an org", search(h.as(fixture.TokenBob), "clean org:nope", 0), []string{}, 0, 0, false)
	check("a regex under a path, by case", search(h.as(fixture.TokenBob), "/^func (Run|Helper)/ path:lib case:sensitive", 0),
		[]string{"acme/widgets@main lib/lib.go:3 lib/lib.go::Run", "acme/widgets@main lib/lib.go:11 lib/lib.go::Helper"}, 2, 1, false)
	check("case", search(h.as(fixture.TokenBob), "Clean case:sensitive", 0), widgets, 2, 1, false)
	check("a branch only widgets has a graph of", search(h.as(fixture.TokenBob), "Run branch:feature/x", 0),
		[]string{"acme/widgets@feature/x lib/extra.go:3 lib/extra.go::Extra", "acme/widgets@feature/x lib/lib.go:3 lib/lib.go::Run"}, 1, 2, false)
	check("the limit", search(h.as(fixture.TokenBob), "clean", 2), append([]string{site}, widgets[0]), 2, 1, true)

	for _, q := range []string{"x", "clean label:bug", "clean case:maybe"} {
		r, err := h.as(fixture.TokenBob).SearchCodeWithResponse(ctx, &client.SearchCodeParams{Q: q})
		want(t, q, r, err, 400)
	}

	// Semantic search needs an embedding model, which the harness has none of.
	s, err := h.as(fixture.TokenBob).SearchCodeSemanticWithResponse(ctx, &client.SearchCodeSemanticParams{Q: "cleans up"})
	want(t, "semantic", s, err, 503)
	if c := code(t, s.Body); c != "semantic_unavailable" {
		t.Fatalf("semantic: %s", s.Body)
	}
	s, err = h.as(fixture.TokenBob).SearchCodeSemanticWithResponse(ctx, &client.SearchCodeSemanticParams{Q: "kind:function"})
	want(t, "semantic, no words", s, err, 400)
}
