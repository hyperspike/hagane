package server_test

import (
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestStars: users star repos they can see, once each; everyone who can see
// the repo sees the count and who; an agent can't star; your list keeps
// only repos you can still see.
func TestStars(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	star := func(c *client.ClientWithResponses, repo string) client.RepoStar {
		t.Helper()
		r, err := c.StarRepoWithResponse(ctx, "acme", repo)
		want(t, "star "+repo, r, err, 200)
		return *r.JSON200
	}
	if s := star(alice, "widgets"); !s.Starred || s.Count != 1 {
		t.Fatalf("alice's star: %+v", s)
	}
	if s := star(alice, "widgets"); s.Count != 1 {
		t.Fatalf("starring twice: %+v", s)
	}
	if s := star(bob, "widgets"); s.Count != 2 {
		t.Fatalf("bob's star: %+v", s)
	}
	star(alice, "site")
	ag, err := h.as(fixture.TokenAgentBob).StarRepoWithResponse(ctx, "acme", "widgets")
	if err != nil || ag.StatusCode() < 400 {
		t.Fatalf("an agent stars: %d %s", ag.StatusCode(), ag.Body)
	}

	g, err := bob.GetRepoStarWithResponse(ctx, "acme", "site")
	want(t, "bob sees site's star", g, err, 200)
	if g.JSON200.Starred || g.JSON200.Count != 1 {
		t.Fatalf("site, to bob: %+v", g.JSON200)
	}
	sg, err := bob.ListStargazersWithResponse(ctx, "acme", "widgets", &client.ListStargazersParams{Limit: ptr(client.LimitParam(1))})
	want(t, "stargazers", sg, err, 200)
	if len(sg.JSON200.Items) != 1 || sg.JSON200.Items[0].User.Login != "bob" || sg.JSON200.NextCursor == nil {
		t.Fatalf("first page: %+v", sg.JSON200)
	}
	sg2, err := bob.ListStargazersWithResponse(ctx, "acme", "widgets", &client.ListStargazersParams{Limit: ptr(client.LimitParam(1)),
		Cursor: (*client.CursorParam)(sg.JSON200.NextCursor)})
	want(t, "stargazers, page 2", sg2, err, 200)
	if len(sg2.JSON200.Items) != 1 || sg2.JSON200.Items[0].User.Login != "alice" || sg2.JSON200.NextCursor != nil {
		t.Fatalf("second page: %+v", sg2.JSON200)
	}

	mine, err := alice.ListStarredReposWithResponse(ctx, nil)
	want(t, "alice's stars", mine, err, 200)
	if len(mine.JSON200.Items) != 2 || mine.JSON200.Items[0].Name != "site" || mine.JSON200.Items[1].Name != "widgets" {
		t.Fatalf("alice's stars: %+v", mine.JSON200.Items)
	}
	// Carol stars public site; once it's private to her, it leaves her list.
	carol := h.as(fixture.TokenCarol)
	star(carol, "site")
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE repos SET visibility = 'private' WHERE id = $1`, fixture.RepoSite); err != nil {
		t.Fatal(err)
	}
	if r, _ := carol.GetRepositoryWithResponse(ctx, "acme", "site"); r.StatusCode() != 404 {
		t.Fatalf("carol still sees site: %d", r.StatusCode())
	}
	hers, err := carol.ListStarredReposWithResponse(ctx, nil)
	want(t, "carol's stars", hers, err, 200)
	if len(hers.JSON200.Items) != 0 {
		t.Fatalf("carol's stars: %+v", hers.JSON200.Items)
	}
	un, err := alice.UnstarRepoWithResponse(ctx, "acme", "site")
	want(t, "unstar", un, err, 200)
	if un.JSON200.Starred || un.JSON200.Count != 1 { // carol's stays, though she can't see site now
		t.Fatalf("after unstarring: %+v", un.JSON200)
	}

}
