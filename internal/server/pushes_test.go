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
	t.Parallel()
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

// TestPushCommits: a branch push's payload carries what it added, as
// GitHub's push webhook does: total_commits, commits oldest first, and
// forced when the old tip left the branch. A new branch counts what HEAD
// lacks, and an empty repo's first push its history.
func TestPushCommits(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob := h.as(fixture.TokenBob)
	git := h.srv.Git
	W := fixture.RepoWidgets
	drain := func() {
		t.Helper()
		if err := h.srv.Pushes(ctx); err != nil {
			t.Fatal(err)
		}
	}
	type commit struct{ ID, Message string }
	type payload struct {
		Ref          string
		Created      bool
		Forced       bool
		TotalCommits *int `json:"total_commits"`
		Commits      []commit
	}
	last := func(repo string) payload {
		t.Helper()
		var p payload
		if err := h.srv.DB.Super.QueryRow(ctx, `SELECT payload FROM events WHERE repo_id = $1 AND type LIKE 'push.%'
			ORDER BY seq DESC LIMIT 1`, repo).Scan(&p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	check := func(name, repo string, total int, forced bool, msgs ...string) payload {
		t.Helper()
		p := last(repo)
		var got []string
		for _, c := range p.Commits {
			got = append(got, c.Message)
		}
		if p.TotalCommits == nil || *p.TotalCommits != total || p.Forced != forced || strings.Join(got, ",") != strings.Join(msgs, ",") {
			t.Errorf("%s: total %v forced %v commits %v; want %d %v %v", name, p.TotalCommits, p.Forced, got, total, forced, msgs)
		}
		return p
	}
	drain() // the first run starts from now

	start := git.Tip(W, "feature/x")
	git.Push(W, "feature/x", "One", map[string]string{"a.txt": "1"})
	b := git.Push(W, "feature/x", "Two", map[string]string{"b.txt": "2"})
	drain()
	check("a push", W, 1, false, "Two")
	git.MoveAs(W, "feature/x", start, 0)
	drain()
	// The old tip is in no ref now: forced, with what the branch has over
	// HEAD (the fixture's two commits on feature/x).
	check("a force push back", W, 2, true, "Add the w package", "Drop the guide")
	git.MoveAs(W, "feature/x", b, 0)
	drain()
	if p := check("forward over two", W, 2, false, "One", "Two"); p.Commits[1].ID != b {
		t.Errorf("the newest commit is last: %+v", p.Commits)
	}

	br, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "topic", From: "main"})
	want(t, "branch at HEAD", br, err, 201)
	drain()
	if p := check("a branch at HEAD", W, 0, false); !p.Created {
		t.Errorf("not created: %+v", p)
	}
	git.Push(W, "topic", "On topic", map[string]string{"t.txt": "t"})
	drain()
	check("topic's first commit", W, 1, false, "On topic")

	key := &client.CreateOrgRepositoryParams{IdempotencyKey: ptr(client.IdempotencyKeyParam("push-empty"))}
	cr, err := h.as(fixture.TokenAlice).CreateOrgRepositoryWithResponse(ctx, "acme", key, client.CreateRepository{Name: "empty"})
	want(t, "an empty repo", cr, err, 201)
	E := cr.JSON201.Id.String()
	git.Push(E, "main", "Initial", map[string]string{"README": "hi"})
	drain()
	check("an empty repo's first push", E, 1, false, "Initial")
	git.Push(E, "main", "Second", map[string]string{"README": "hi!"})
	drain()
	check("an empty repo's second push", E, 1, false, "Second")
}
