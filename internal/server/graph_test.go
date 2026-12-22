package server_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// The Graph tab's report: read like the code pages, 404 for a branch with
// no graph yet, revalidated by a digest of the report.
func TestGraphReport(t *testing.T) {
	h := newHarness(t)
	bob := h.as(fixture.TokenBob)

	// Graphs are built after a push: until then the branch has none.
	r, err := bob.GetGraphReportWithResponse(ctx, "acme", "widgets", nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.StatusCode() != 404 || code(t, r.Body) != "graph_not_built" || !strings.Contains(string(r.Body), "main") {
		t.Fatalf("no graph: %d %s", r.StatusCode(), r.Body)
	}

	tip := h.srv.Git.Tip(fixture.RepoWidgets, "main")
	h.srv.Graph.Put(fixture.RepoWidgets, "main", server.SampleGraph("main", tip, fixture.Now))

	// No ref is the default branch; refs/heads/ is allowed.
	for _, ref := range []string{"", "main", "refs/heads/main"} {
		r, err = bob.GetGraphReportWithResponse(ctx, "acme", "widgets", &client.GetGraphReportParams{Ref: ptr(ref)})
		if err != nil {
			t.Fatal(err)
		}
		if r.StatusCode() != 200 {
			t.Fatalf("ref %q: %d %s", ref, r.StatusCode(), r.Body)
		}
		v := r.JSON200
		if v.Ref != "main" || v.CommitId != tip || len(v.Hubs) != 6 || len(v.Communities) != 4 || v.ImportCycles != 1 || v.Stats.Nodes != 618 {
			t.Fatalf("ref %q: report = %+v", ref, v)
		}
		// Community 0 is a community, not an absent one.
		if c := v.Hubs[0].Community; c == nil || *c != 0 {
			t.Fatalf("hub community = %v", c)
		}
	}

	etag := r.HTTPResponse.Header.Get("ETag")
	if !strings.HasPrefix(etag, `"r.`) || r.HTTPResponse.Header.Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("ETag %q, Cache-Control %q", etag, r.HTTPResponse.Header.Get("Cache-Control"))
	}
	again, _ := bob.GetGraphReportWithResponse(ctx, "acme", "widgets", &client.GetGraphReportParams{IfNoneMatch: &etag})
	if again.StatusCode() != http.StatusNotModified {
		t.Fatalf("revalidate: %d", again.StatusCode())
	}
	// A new build is a new report.
	g := server.SampleGraph("main", tip, fixture.Now)
	g.Report.AnalyticsPending = true
	h.srv.Graph.Put(fixture.RepoWidgets, "main", g)
	again, _ = bob.GetGraphReportWithResponse(ctx, "acme", "widgets", &client.GetGraphReportParams{IfNoneMatch: &etag})
	if again.StatusCode() != 200 || !again.JSON200.AnalyticsPending || again.HTTPResponse.Header.Get("ETag") == etag {
		t.Fatalf("after a build: %d %s", again.StatusCode(), again.Body)
	}

	// Other branches have their own graphs.
	if r, _ := bob.GetGraphReportWithResponse(ctx, "acme", "widgets", &client.GetGraphReportParams{Ref: ptr("dev")}); r.StatusCode() != 404 || code(t, r.Body) != "graph_not_built" {
		t.Fatalf("dev: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := bob.GetGraphReportWithResponse(ctx, "acme", "widgets", &client.GetGraphReportParams{Ref: ptr("a..b")}); r.StatusCode() != 400 {
		t.Fatalf("bad ref: %d %s", r.StatusCode(), r.Body)
	}

	// Read like the code: an agent may; who can't read the repo sees no repo.
	if r, _ := h.as(fixture.TokenAgentBob).GetGraphReportWithResponse(ctx, "acme", "widgets", nil); r.StatusCode() != 200 {
		t.Fatalf("agent: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := h.as(fixture.TokenCarol).GetGraphReportWithResponse(ctx, "acme", "widgets", nil); r.StatusCode() != 404 || code(t, r.Body) != "not_found" {
		t.Fatalf("carol: %d %s", r.StatusCode(), r.Body)
	}
}

// A symbol page: the node, its neighbours both ways up to the limit, and
// the same 404s as the report, plus one for a key the graph lacks.
func TestGraphNode(t *testing.T) {
	h := newHarness(t)
	bob := h.as(fixture.TokenBob)
	g := server.SampleGraph("main", h.srv.Git.Tip(fixture.RepoWidgets, "main"), fixture.Now)
	var open, validate string
	for _, n := range g.Nodes {
		switch n.Name {
		case "Open":
			open = n.Key
		case "Validate":
			validate = n.Key
		}
	}

	if r, _ := bob.GetGraphNodeWithResponse(ctx, "acme", "widgets", open, nil); r.StatusCode() != 404 || code(t, r.Body) != "graph_not_built" {
		t.Fatalf("no graph: %d %s", r.StatusCode(), r.Body)
	}
	h.srv.Graph.Put(fixture.RepoWidgets, "main", g)

	r, err := bob.GetGraphNodeWithResponse(ctx, "acme", "widgets", open, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.StatusCode() != 200 {
		t.Fatalf("open: %d %s", r.StatusCode(), r.Body)
	}
	d := r.JSON200
	var edges []string
	for _, n := range d.Neighbors {
		edges = append(edges, string(n.Direction)+":"+n.EdgeKind+":"+n.Node.Name)
	}
	// Out first, then in; the busiest neighbour first within each.
	want := "out:references:Store,out:references:pgStore,in:calls:Validate,in:calls:main,in:tests:TestOpen,in:calls:TestOpen"
	if got := strings.Join(edges, ","); got != want {
		t.Fatalf("neighbors\n got %s\nwant %s", got, want)
	}
	if d.Node.Name != "Open" || val(d.Node.UnlinkedCalls) != 2 || d.Community.Label != "internal/store: Open, Store, Tx" || d.MoreIncoming || d.MoreOutgoing || d.Hotspot {
		t.Fatalf("open = %+v", d)
	}

	// The limit applies each way, and says there is more.
	r, _ = bob.GetGraphNodeWithResponse(ctx, "acme", "widgets", open, &client.GetGraphNodeParams{Limit: ptr(1)})
	if r.StatusCode() != 200 || len(r.JSON200.Neighbors) != 2 || !r.JSON200.MoreIncoming || !r.JSON200.MoreOutgoing {
		t.Fatalf("limit 1: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := bob.GetGraphNodeWithResponse(ctx, "acme", "widgets", open, &client.GetGraphNodeParams{Limit: ptr(201)}); r.StatusCode() != 400 {
		t.Fatalf("limit 201: %d", r.StatusCode())
	}

	// Inferred edges come after extracted ones; a hotspot says so.
	r, _ = bob.GetGraphNodeWithResponse(ctx, "acme", "widgets", validate, nil)
	if r.StatusCode() != 200 || !r.JSON200.Hotspot || val(r.JSON200.Node.Complexity) != 14 {
		t.Fatalf("validate: %d %s", r.StatusCode(), r.Body)
	}

	etag := r.HTTPResponse.Header.Get("ETag")
	if again, _ := bob.GetGraphNodeWithResponse(ctx, "acme", "widgets", validate, &client.GetGraphNodeParams{IfNoneMatch: &etag}); again.StatusCode() != 304 {
		t.Fatalf("revalidate: %d", again.StatusCode())
	}

	// Keys belong to one branch's graph.
	if r, _ := bob.GetGraphNodeWithResponse(ctx, "acme", "widgets", "no-such-key", nil); r.StatusCode() != 404 || code(t, r.Body) != "not_found" {
		t.Fatalf("unknown key: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := bob.GetGraphNodeWithResponse(ctx, "acme", "widgets", open, &client.GetGraphNodeParams{Ref: ptr("dev")}); r.StatusCode() != 404 || code(t, r.Body) != "graph_not_built" {
		t.Fatalf("dev: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := h.as(fixture.TokenCarol).GetGraphNodeWithResponse(ctx, "acme", "widgets", open, nil); r.StatusCode() != 404 || code(t, r.Body) != "not_found" {
		t.Fatalf("carol: %d %s", r.StatusCode(), r.Body)
	}
}
