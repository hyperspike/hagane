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
	h.srv.Graph.Put(fixture.RepoWidgets, "main", server.SampleGraphReport("main", tip, fixture.Now))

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
	rep := server.SampleGraphReport("main", tip, fixture.Now)
	rep.AnalyticsPending = true
	h.srv.Graph.Put(fixture.RepoWidgets, "main", rep)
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
