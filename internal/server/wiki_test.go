package server_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestWiki: the first edit makes the wiki; pages are read by readers,
// written by writers, listed, versioned and deleted; links stay in the
// wiki; turned off, it's gone, and it follows a rename.
func TestWiki(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave, carol := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenCarol)
	page := func(c *client.ClientWithResponses, repo, name string, status int) *client.WikiPage {
		t.Helper()
		r, err := c.GetWikiPageWithResponse(ctx, "acme", repo, &client.GetWikiPageParams{Name: name})
		want(t, "read "+name, r, err, status)
		return r.JSON200
	}
	save := func(c *client.ClientWithResponses, repo, name, body string, status int, expect ...string) *client.WikiPage {
		t.Helper()
		b := client.SaveWikiPage{Body: body}
		if len(expect) > 0 {
			b.ExpectedCommitId = &expect[0]
		}
		r, err := c.SaveWikiPageWithResponse(ctx, "acme", repo, &client.SaveWikiPageParams{Name: name}, b)
		want(t, "save "+name, r, err, status)
		return r.JSON200
	}
	w, err := bob.GetWikiWithResponse(ctx, "acme", "site")
	want(t, "wiki", w, err, 200)
	if !w.JSON200.Enabled || w.JSON200.Exists {
		t.Fatalf("before %+v", w.JSON200)
	}
	l, err := bob.ListWikiPagesWithResponse(ctx, "acme", "site")
	want(t, "no pages", l, err, 200)
	if len(l.JSON200.Items) != 0 {
		t.Fatal(l.JSON200.Items)
	}
	page(bob, "site", "Home", 404)
	save(bob, "site", "Home", "x", 403) // bob only reads site
	save(alice, "site", "../x", "x", 400)
	home := save(alice, "site", "Home", "# Welcome\n\nSee [setup](guides/Set-up) and ![logo](logo.png).\n", 200)
	if !strings.Contains(home.Html, `href="/acme/site/wiki/guides/Set-up"`) || !strings.Contains(home.Html, `/repos/acme/site/wiki/raw?`) || home.Title != "Home" {
		t.Errorf("home %+v", home)
	}
	save(alice, "site", "guides/Set-up", "Steps.", 200)
	got := page(dave, "site", "Home", 200) // a member reads the public repo's
	if got.Body != home.Body || got.CommitId == "" {
		t.Errorf("read %+v", got)
	}
	save(alice, "site", "Home", "stale", 409, home.CommitId)
	again := save(alice, "site", "Home", "# Welcome back\n", 200, got.CommitId)
	if again.Body != "# Welcome back\n" {
		t.Error(again.Body)
	}
	l, err = bob.ListWikiPagesWithResponse(ctx, "acme", "site")
	want(t, "pages", l, err, 200)
	var names []string
	for _, p := range l.JSON200.Items {
		names = append(names, p.Name+"|"+p.Title)
	}
	if strings.Join(names, ",") != "Home|Home,guides/Set-up|Set up" {
		t.Errorf("pages %v", names)
	}
	hist, err := bob.ListWikiPageHistoryWithResponse(ctx, "acme", "site", &client.ListWikiPageHistoryParams{Name: "Home"})
	want(t, "history", hist, err, 200)
	if len(hist.JSON200.Items) != 2 {
		t.Errorf("%d versions", len(hist.JSON200.Items))
	}
	// Bob writes widgets, carol can't see it.
	save(bob, "widgets", "Notes", "Private notes.", 200)
	page(carol, "widgets", "Notes", 404)
	d, err := bob.DeleteWikiPageWithResponse(ctx, "acme", "widgets", &client.DeleteWikiPageParams{Name: "Notes"})
	want(t, "delete", d, err, 204)
	page(bob, "widgets", "Notes", 404)

	off, err := bob.UpdateWikiWithResponse(ctx, "acme", "site", client.SetWiki{Enabled: false})
	want(t, "bob can't turn it off", off, err, 403)
	off, err = alice.UpdateWikiWithResponse(ctx, "acme", "site", client.SetWiki{Enabled: false})
	want(t, "off", off, err, 200)
	page(bob, "site", "Home", 404)
	on, err := alice.UpdateWikiWithResponse(ctx, "acme", "site", client.SetWiki{Enabled: true})
	want(t, "on", on, err, 200)
	if !on.JSON200.Exists {
		t.Error("the pages went")
	}

	// A rename takes the wiki with it; no repo is named <x>.wiki.
	patch := func(repo string, b client.UpdateRepository) *client.UpdateRepositoryResponse {
		t.Helper()
		g, err := alice.GetRepositoryWithResponse(ctx, "acme", repo)
		want(t, "get "+repo, g, err, 200)
		tag := g.HTTPResponse.Header.Get("ETag")
		r, err := alice.UpdateRepositoryWithResponse(ctx, "acme", repo, &client.UpdateRepositoryParams{IfMatch: &tag}, b)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if rn := patch("site", client.UpdateRepository{Name: ptr("site2")}); rn.StatusCode() != 200 {
		t.Fatalf("rename %d", rn.StatusCode())
	}
	page(bob, "site2", "Home", 200)
	bad, err := patch("site2", client.UpdateRepository{Name: ptr("x.wiki")}), error(nil)
	if err != nil || bad.StatusCode() != 400 {
		t.Fatalf("a .wiki name: %d", bad.StatusCode())
	}
}
