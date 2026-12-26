package server_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestSearch: forge-wide search shows only what each caller could read
// anyway. bob writes widgets (private); dave reads site (public) and
// handbook (internal); carol, of another enterprise, and anonymous
// callers see only public site; bob's repo:read token can't read issues.
func TestSearch(t *testing.T) {
	t.Parallel()
	testSearch(t, newHarness(t), func() {})
}

// testSearch is TestSearch on whatever answers h's searches; sync waits
// until it has caught up with what was written.
func testSearch(t *testing.T, h *harness, sync func()) {
	alice, bob, dave, carol := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenCarol)
	anon := h.as("")

	r1, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Crash when frobbing",
		Body: ptr("It runs out of memory.")})
	want(t, "widgets issue", r1, err, 201)
	l, err := bob.CreateLabelWithResponse(ctx, "acme", "widgets", client.CreateLabel{Name: "Bug", Color: "#d73a4a"})
	want(t, "label", l, err, 201)
	al, err := bob.AddIssueLabelsWithResponse(ctx, "acme", "widgets", 1, client.IssueLabelNames{Labels: []string{"bug"}})
	want(t, "labelled", al, err, 200)
	h.srv.Advance(time.Minute) // so newest-first means something
	r2, err := dave.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "Typo on the front page"})
	want(t, "site issue", r2, err, 201)
	c, err := alice.CreateIssueCommentWithResponse(ctx, "acme", "site", 1, client.IssueCommentBody{Body: "And a crash on reload."})
	want(t, "a comment", c, err, 201)
	h.srv.Advance(time.Minute)
	pr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Fix the frobber", Head: "feature/x", Base: "main"})
	want(t, "a pull request", pr, err, 201)
	sync()

	type hit struct {
		ref  string
		pull bool
	}
	issues := func(c *client.ClientWithResponses, q string, wantHits ...hit) client.IssueSearchPage {
		t.Helper()
		r, err := c.SearchIssuesWithResponse(ctx, &client.SearchIssuesParams{Q: q})
		want(t, "search "+q, r, err, 200)
		var got []hit
		for _, it := range r.JSON200.Items {
			got = append(got, hit{fmt.Sprintf("%s/%s#%d", it.Repository.Owner, it.Repository.Name, it.Number), it.PullRequest})
		}
		if !slices.Equal(got, wantHits) || r.JSON200.TotalCount != len(wantHits) {
			t.Fatalf("%q: got %v (total %d), want %v", q, got, r.JSON200.TotalCount, wantHits)
		}
		return *r.JSON200
	}
	w1, s1, w2 := hit{"acme/widgets#1", false}, hit{"acme/site#1", false}, hit{"acme/widgets#2", true}

	// Text: the title or body, or a comment's; a title match ranks first.
	issues(bob, "crash", w1, s1)
	issues(dave, "crash", s1) // can't see widgets
	issues(carol, "crash", s1)
	issues(anon, "crash", s1)
	issues(h.as(fixture.TokenBobReadOnly), "crash") // repo:read doesn't read issues
	issues(bob, `"out of memory"`, w1)
	issues(bob, "crash -memory", s1)
	issues(bob, "frobbing or frobber", w2, w1) // as good a match: newest first
	issues(bob, "nothing-matches-this")

	// Qualifiers.
	issues(bob, "is:pr", w2)
	issues(bob, "is:pr is:open is:unmerged repo:acme/widgets", w2)
	issues(bob, "is:pr is:merged")
	issues(bob, "is:issue sort:created-asc", w1, s1)
	issues(bob, "is:issue org:ACME", s1, w1) // newest first
	issues(bob, "label:BUG", w1)
	issues(bob, "label:bug label:other")
	issues(bob, "author:dave", s1)
	issues(bob, "author:nobody")
	issues(bob, "crash repo:acme/site", s1)
	issues(bob, "is:closed")
	got := issues(bob, "crash is:issue", w1, s1)
	if a := got.Items[0]; a.Author.Login != "bob" || a.Title != "Crash when frobbing" || a.State != client.Open ||
		a.Score <= 0 || a.Score <= got.Items[1].Score {
		t.Fatalf("hit %+v", a)
	}

	// Paging: an offset cursor, and the total.
	p1, err := bob.SearchIssuesWithResponse(ctx, &client.SearchIssuesParams{Q: "crash", Limit: ptr(1)})
	want(t, "page 1", p1, err, 200)
	if len(p1.JSON200.Items) != 1 || p1.JSON200.TotalCount != 2 || p1.JSON200.NextCursor == nil {
		t.Fatalf("page 1 %+v", p1.JSON200)
	}
	p2, err := bob.SearchIssuesWithResponse(ctx, &client.SearchIssuesParams{Q: "crash", Limit: ptr(1), Cursor: p1.JSON200.NextCursor})
	want(t, "page 2", p2, err, 200)
	if len(p2.JSON200.Items) != 1 || p2.JSON200.Items[0].Repository.Name != "site" || p2.JSON200.NextCursor != nil {
		t.Fatalf("page 2 %+v", p2.JSON200)
	}

	// A query to fix is a 400 that says how.
	for _, q := range []string{"labels:bug", "is:open is:closed", "repo:widgets"} {
		r, err := bob.SearchIssuesWithResponse(ctx, &client.SearchIssuesParams{Q: q})
		want(t, q, r, err, 400)
		if code(t, r.Body) != "invalid_query" {
			t.Fatalf("%q: %s", q, r.Body)
		}
	}
	r, err := bob.SearchIssuesWithResponse(ctx, &client.SearchIssuesParams{Q: ""})
	want(t, "an empty query", r, err, 400)

	// Repositories.
	tp, err := alice.ReplaceTopicsWithResponse(ctx, "acme", "site", client.Topics{Topics: []string{"docs", "web"}})
	want(t, "topics", tp, err, 200)
	repos := func(c *client.ClientWithResponses, q string, names ...string) {
		t.Helper()
		r, err := c.SearchRepositoriesWithResponse(ctx, &client.SearchRepositoriesParams{Q: q})
		want(t, "repos "+q, r, err, 200)
		var got []string
		for _, it := range r.JSON200.Items {
			got = append(got, it.Owner.Login+"/"+it.Name)
		}
		if !slices.Equal(got, names) || r.JSON200.TotalCount != len(names) {
			t.Fatalf("repos %q: got %v (total %d), want %v", q, got, r.JSON200.TotalCount, names)
		}
	}
	repos(bob, "org:acme", "acme/handbook", "acme/site", "acme/widgets")
	repos(bob, "org:acme sort:name-desc", "acme/widgets", "acme/site", "acme/handbook")
	repos(dave, "org:acme", "acme/handbook", "acme/site")
	repos(carol, "org:acme", "acme/site")
	repos(anon, "org:acme", "acme/site")
	repos(bob, "widg", "acme/widgets") // a fragment of the name
	repos(dave, "widg")
	repos(bob, "site", "acme/site")
	repos(bob, "topic:docs", "acme/site")
	repos(bob, "web", "acme/site") // a topic's word
	repos(bob, "is:private", "acme/widgets")
	repos(bob, "is:archived")
	repos(bob, "100%_")

	// Organizations.
	orgs := func(c *client.ClientWithResponses, q string, logins ...string) {
		t.Helper()
		r, err := c.SearchOrgsWithResponse(ctx, &client.SearchOrgsParams{Q: q})
		want(t, "orgs "+q, r, err, 200)
		var got []string
		for _, it := range r.JSON200.Items {
			got = append(got, it.Login)
		}
		if !slices.Equal(got, logins) || r.JSON200.TotalCount != len(logins) {
			t.Fatalf("orgs %q: got %v (total %d), want %v", q, got, r.JSON200.TotalCount, logins)
		}
	}
	orgs(bob, "acm", "acme")
	orgs(anon, "ACME", "acme")
	orgs(bob, "zzz")
	ro, err := alice.SearchOrgsWithResponse(ctx, &client.SearchOrgsParams{Q: "acme"})
	want(t, "alice's view", ro, err, 200)
	if o := ro.JSON200.Items[0]; !slices.Contains(o.ViewerPermissions, "org.delete") {
		t.Fatalf("an owner's permissions %+v", o)
	}
}
