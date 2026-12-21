package server_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestPushes: the ref stream into the outbox and open pull requests: a
// push to a head, a replay, a branch made over the API, and a merge
// pushed outside Hagane.
func TestPushes(t *testing.T) {
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	git := h.srv.Git
	W := fixture.RepoWidgets
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	drain := func() {
		t.Helper()
		if err := h.srv.Pushes(ctx); err != nil {
			t.Fatal(err)
		}
	}
	git.UserIDs = map[string]int64{"bob": 42}
	drain() // the first run starts from now
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main"})
	want(t, "open", cr, err, 201)
	events := func() map[string]int {
		t.Helper()
		r, err := alice.ListRepoEventsWithResponse(ctx, "acme", "widgets", &client.ListRepoEventsParams{Limit: ptr(100)})
		want(t, "events", r, err, 200)
		out := map[string]int{}
		for _, e := range r.JSON200.Items {
			out[e.Type]++
			if e.Actor.Login == "bob" {
				out[e.Type+"_by_bob"]++
			}
			if e.Type == "push.updated" && e.Actor.Login != "bob" {
				t.Errorf("push by %q", e.Actor.Login)
			}
		}
		return out
	}

	tip := git.PushAs(W, "feature/x", "More", map[string]string{"pkg/w/more.go": "package w\n"}, 42)
	drain()
	if ev := events(); ev["push.updated"] != 1 || ev["pull.synchronize"] != 1 {
		t.Fatalf("after a push: %v", ev)
	}
	tl, err := alice.ListIssueTimelineWithResponse(ctx, "acme", "widgets", 1, nil)
	want(t, "timeline", tl, err, 200)
	found := false
	for _, it := range tl.JSON200.Items {
		if it.Kind == "head_updated" && it.Actor != nil && it.Actor.Login == "bob" && (*it.Data)["to"] == tip {
			found = true
		}
	}
	if !found {
		t.Fatalf("no head_updated by bob in %+v", tl.JSON200.Items)
	}
	// A replay of the whole stream changes nothing.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE gitdb_cursors SET cursor = '0'`); err != nil {
		t.Fatal(err)
	}
	drain()
	if ev := events(); ev["push.updated"] != 1 || ev["pull.synchronize"] != 1 {
		t.Fatalf("after a replay: %v", ev)
	}
	// A branch made over the API is a push too.
	br, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "topic", From: "main"})
	want(t, "branch", br, err, 201)
	drain()
	if ev := events(); ev["push.created"] != 1 || ev["push.created_by_bob"] != 1 {
		t.Fatalf("after a new branch: %v", ev)
	}
	// main takes feature/x outside Hagane: the pull request is merged.
	git.MoveAs(W, "main", tip, 42)
	drain()
	g, err := alice.GetPullWithResponse(ctx, "acme", "widgets", 1)
	want(t, "get", g, err, 200)
	if !g.JSON200.Merged || g.JSON200.Issue.State != client.Closed || g.JSON200.MergedBy.Login != "bob" {
		t.Fatalf("after the outside merge: merged %v, %s, by %+v", g.JSON200.Merged, g.JSON200.Issue.State, g.JSON200.MergedBy)
	}
	if ev := events(); ev["pull.merged"] != 1 {
		t.Fatalf("events %v", ev)
	}
	audited := false
	for _, a := range h.srv.Audit(t) {
		audited = audited || (a.Event == "pull.merged" && a.Operation == "push" && a.Actor == "bob" && strings.HasPrefix(a.Resource, "pull:"))
	}
	if !audited {
		t.Fatal("the outside merge isn't audited")
	}
}
