package server_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestAutolinks: a repo's and its org's autolinks link references in
// bodies, outside code, the longer prefix and the repo's own first.
func TestAutolinks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	mk := func(c *client.ClientWithResponses, b client.CreateAutolink, status int) {
		t.Helper()
		r, err := c.CreateRepoAutolinkWithResponse(ctx, "acme", "widgets", b)
		want(t, "autolink "+b.KeyPrefix, r, err, status)
	}
	mk(bob, client.CreateAutolink{KeyPrefix: "TICKET-", UrlTemplate: "https://tracker.test/t/<num>", IsAlphanumeric: ptr(false)}, 403) // bob writes, but isn't admin
	mk(alice, client.CreateAutolink{KeyPrefix: "TICKET-", UrlTemplate: "https://tracker.test/t/"}, 400)
	mk(alice, client.CreateAutolink{KeyPrefix: "TICKET-", UrlTemplate: "https://tracker.test/t/<num>", IsAlphanumeric: ptr(false)}, 201)
	mk(alice, client.CreateAutolink{KeyPrefix: "ticket-", UrlTemplate: "https://other.test/<num>"}, 409)
	od, err := dave.CreateOrgAutolinkWithResponse(ctx, "acme", client.CreateAutolink{KeyPrefix: "PROJ-", UrlTemplate: "https://jira.test/browse/PROJ-<num>"})
	want(t, "dave's org autolink", od, err, 403)
	o, err := alice.CreateOrgAutolinkWithResponse(ctx, "acme", client.CreateAutolink{KeyPrefix: "PROJ-", UrlTemplate: "https://jira.test/browse/PROJ-<num>"})
	want(t, "org autolink", o, err, 201)
	o, err = alice.CreateOrgAutolinkWithResponse(ctx, "acme", client.CreateAutolink{KeyPrefix: "P", UrlTemplate: "https://p.test/<num>", IsAlphanumeric: ptr(false)})
	want(t, "a short one", o, err, 201)

	is, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{
		Title: "Linked", Body: ptr("See TICKET-42, PROJ-7a and P9 but not `TICKET-1`, TICKET-x or XTICKET-5.")})
	want(t, "issue", is, err, 201)
	g, err := bob.GetIssueWithResponse(ctx, "acme", "widgets", is.JSON201.Number, &client.GetIssueParams{Render: ptr(client.GetIssueParamsRenderRenderHTML)})
	want(t, "read", g, err, 200)
	html := deref(g.JSON200.BodyHtml)
	for _, w := range []string{`href="https://tracker.test/t/42"`, `href="https://jira.test/browse/PROJ-7a"`, `href="https://p.test/9"`} {
		if !strings.Contains(html, w) {
			t.Errorf("no %s in %s", w, html)
		}
	}
	for _, w := range []string{"tracker.test/t/1", "tracker.test/t/x", "tracker.test/t/5"} {
		if strings.Contains(html, w) {
			t.Errorf("%s linked in %s", w, html)
		}
	}
	l, err := bob.ListRepoAutolinksWithResponse(ctx, "acme", "widgets")
	want(t, "list", l, err, 200)
	if len(l.JSON200.Items) != 1 || l.JSON200.Items[0].IsAlphanumeric {
		t.Fatalf("list %+v", l.JSON200.Items)
	}
	d, err := alice.DeleteRepoAutolinkWithResponse(ctx, "acme", "widgets", l.JSON200.Items[0].Id)
	want(t, "delete", d, err, 204)
}
