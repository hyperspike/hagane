package server_test

import (
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestFollows: people follow people of their enterprise; the followed see
// who follows them, the follower whom; the Following feed has what the
// followed did where the follower can see it.
func TestFollows(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave, carol := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenCarol)
	f, err := dave.FollowUserWithResponse(ctx, "bob")
	want(t, "dave follows bob", f, err, 204)
	f, err = dave.FollowUserWithResponse(ctx, "dave")
	want(t, "dave follows himself", f, err, 400)
	f, err = carol.FollowUserWithResponse(ctx, "bob")
	want(t, "carol, of another enterprise", f, err, 404)
	c, err := dave.CheckFollowingWithResponse(ctx, "bob")
	want(t, "check", c, err, 204)
	c, err = alice.CheckFollowingWithResponse(ctx, "bob")
	want(t, "alice doesn't", c, err, 404)
	fs, err := bob.ListFollowersWithResponse(ctx, nil)
	want(t, "bob's followers", fs, err, 200)
	if len(fs.JSON200.Items) != 1 || fs.JSON200.Items[0].User.Login != "dave" {
		t.Fatalf("followers %+v", fs.JSON200.Items)
	}
	fg, err := dave.ListFollowingWithResponse(ctx, nil)
	want(t, "dave's following", fg, err, 200)
	if len(fg.JSON200.Items) != 1 || fg.JSON200.Items[0].User.Login != "bob" {
		t.Fatalf("following %+v", fg.JSON200.Items)
	}

	// bob acts in public site and private widgets; dave reads site only.
	for _, repo := range []string{"site", "widgets"} {
		r, err := bob.CreateIssueWithResponse(ctx, "acme", repo, client.CreateIssue{Title: "bob in " + repo})
		want(t, "bob's issue in "+repo, r, err, 201)
	}
	r, err := alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "alice in site"})
	want(t, "alice's", r, err, 201)
	yes := true
	feed, err := dave.ListMyActivityWithResponse(ctx, &client.ListMyActivityParams{Following: &yes})
	want(t, "dave's following feed", feed, err, 200)
	var titles []string
	for _, it := range feed.JSON200.Items {
		if it.Actor.Login != "bob" {
			t.Errorf("not bob's: %+v", it)
		}
		if it.Subject.Title != nil {
			titles = append(titles, *it.Subject.Title)
		}
	}
	if len(titles) != 1 || titles[0] != "bob in site" {
		t.Fatalf("dave's feed %v", titles)
	}
	u, err := dave.UnfollowUserWithResponse(ctx, "bob")
	want(t, "unfollow", u, err, 204)
	feed, err = dave.ListMyActivityWithResponse(ctx, &client.ListMyActivityParams{Following: &yes})
	want(t, "feed after", feed, err, 200)
	if len(feed.JSON200.Items) != 0 {
		t.Fatalf("still %+v", feed.JSON200.Items)
	}
	ag, err := h.as(fixture.TokenAgentBob).FollowUserWithResponse(ctx, "alice")
	if err != nil || ag.StatusCode() < 400 {
		t.Fatalf("an agent follows: %d", ag.StatusCode())
	}
}

// TestReleaseWatchAndDownloads: watching for releases only puts a
// published release in the inbox; downloads of its files and its source
// are counted.
func TestReleaseWatchAndDownloads(t *testing.T) {
	t.Parallel()
	h := newReleases(t)
	bob, dave := h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	s, err := dave.SetRepoSubscriptionWithResponse(ctx, "acme", "widgets", client.RepoSubscription{Level: client.RepoReleases})
	want(t, "releases only", s, err, 200)
	yes, no := true, false
	d := h.create(bob, client.CreateRelease{Tag: "v9", Draft: &yes}, 201)
	h.upload(bob, d.Id, "app.bin", "binary", 201)
	// An issue doesn't reach dave's inbox; the release does, once published.
	is, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "not for dave"})
	want(t, "issue", is, err, 201)
	if err := h.srv.Notifications(ctx); err != nil {
		t.Fatal(err)
	}
	if got := nonAccess(t, dave); len(got) != 0 {
		t.Fatalf("before publishing %+v", got)
	}
	up, err := bob.UpdateReleaseWithResponse(ctx, "acme", "widgets", d.Id, nil, client.UpdateRelease{Draft: &no})
	want(t, "publish", up, err, 200)
	if got := nonAccess(t, dave); len(got) != 1 || got[0].Subject != client.SubjectRelease || deref(got[0].ReleaseTag) != "v9" ||
		got[0].Repository != "acme/widgets" {
		t.Fatalf("release entry %+v", got)
	}

	for range 2 {
		if code, _, _ := h.get(fixture.TokenDave, "/tags/v9/release/assets/app.bin", ""); code != 200 {
			t.Fatalf("download: %d", code)
		}
	}
	ref := "v9"
	a, err := dave.GetArchiveWithResponse(ctx, "acme", "widgets", &client.GetArchiveParams{Ref: &ref})
	if err != nil || a.StatusCode() != 200 {
		t.Fatalf("archive: %v %v", a, err)
	}
	g, err := dave.GetReleaseWithResponse(ctx, "acme", "widgets", d.Id, nil)
	want(t, "release", g, err, 200)
	if len(g.JSON200.Assets) != 1 || deref(g.JSON200.Assets[0].DownloadCount) != 2 || deref(g.JSON200.SourceDownloads) != 1 {
		t.Fatalf("counts %+v / %+v", g.JSON200.Assets, g.JSON200)
	}
}

// nonAccess is c's inbox but for being given access.
func nonAccess(t *testing.T, c *client.ClientWithResponses) []client.Notification {
	t.Helper()
	r, err := c.ListNotificationsWithResponse(ctx, nil)
	want(t, "inbox", r, err, 200)
	out := []client.Notification{}
	for _, n := range r.JSON200.Items {
		if n.Subject != client.SubjectAccess {
			out = append(out, n)
		}
	}
	return out
}
