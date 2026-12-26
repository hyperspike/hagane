package server_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// ui is a client of the UI's mount, signed in with a session cookie.
func (h *harness) ui(session string) *client.ClientWithResponses {
	h.t.Helper()
	c, err := client.NewClientWithResponses(h.ts.URL+"/api/ui", client.WithRequestEditorFn(func(_ context.Context, r *http.Request) error {
		r.AddCookie(&http.Cookie{Name: "__Host-session", Value: session})
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		return nil
	}))
	if err != nil {
		h.t.Fatal(err)
	}
	return c
}

func TestUserTokens(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob := h.ui("sess-bob")

	// Only a session creates one, and only for a person.
	c, err := h.as(fixture.TokenBob).CreateUserTokenWithResponse(ctx, client.CreateUserToken{Name: "x"})
	want(t, "a token mints a token", c, err, 404)
	c, err = h.ui(fixture.TokenBob).CreateUserTokenWithResponse(ctx, client.CreateUserToken{Name: "x"})
	want(t, "a token as the session cookie", c, err, 401)
	l, err := h.as(fixture.TokenAgentBob).ListUserTokensWithResponse(ctx)
	want(t, "an agent lists", l, err, 403)
	for what, body := range map[string]client.CreateUserToken{
		"too long":        {Name: "x", ExpiresIn: ptr(367 * 86400)},
		"no such scope":   {Name: "x", Scopes: ptr([]string{"nope"})},
		"no such repo":    {Name: "x", Repositories: ptr([]string{"acme/nope"})},
		"not owner/name":  {Name: "x", Repositories: ptr([]string{"widgets"})},
		"an unnamed one":  {},
		"an empty narrow": {Name: "x", Repositories: ptr([]string{})},
	} {
		c, err = bob.CreateUserTokenWithResponse(ctx, body)
		want(t, what, c, err, 400)
	}

	// One that isn't narrowed does what bob may; its default is 30 days.
	c, err = bob.CreateUserTokenWithResponse(ctx, client.CreateUserToken{Name: "laptop"})
	want(t, "create", c, err, 201)
	full := c.JSON201
	if !strings.HasPrefix(full.Token, "hguser_") || !full.ExpiresAt.Equal(fixture.Now.AddDate(0, 0, 30)) || full.Permissions != nil || full.Repositories != nil {
		t.Fatalf("token %+v", full)
	}
	a := h.srv.Last(t)
	if a.Event != "user.token.created" || a.Resource != "principal:"+fixture.Bob {
		t.Fatalf("audit %+v", a)
	}
	me, err := h.as(full.Token).GetAuthenticatedUserWithResponse(ctx)
	want(t, "who it is", me, err, 200)
	if me.JSON200.Login != "bob" {
		t.Fatalf("it acts as %s", me.JSON200.Login)
	}
	br, err := h.as(full.Token).CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "by-token", From: "main"})
	want(t, "it writes", br, err, 201)

	// A narrowed one stays in its scopes and repositories.
	c, err = bob.CreateUserTokenWithResponse(ctx, client.CreateUserToken{Name: "ci", ExpiresIn: ptr(3600),
		Scopes: ptr([]string{"repo:read"}), Repositories: ptr([]string{"acme/Widgets"})})
	want(t, "create a narrowed one", c, err, 201)
	ci := c.JSON201
	if ci.Permissions == nil || !slices.Contains(*ci.Permissions, "repo.contents.read") || ci.Repositories == nil || !slices.Equal(*ci.Repositories, []string{"acme/widgets"}) {
		t.Fatalf("narrowed %+v", ci)
	}
	r, err := h.as(ci.Token).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "its repo", r, err, 200)
	r, err = h.as(ci.Token).GetRepositoryWithResponse(ctx, "acme", "handbook")
	want(t, "an internal repo, by its visibility", r, err, 200)
	pr, err := h.as(full.Token).CreateUserRepositoryWithResponse(ctx, nil, client.CreateRepository{Name: "notes", AutoInit: ptr(true)})
	want(t, "a private repo of bob's", pr, err, 201)
	r, err = h.as(ci.Token).GetRepositoryWithResponse(ctx, "bob", "notes")
	want(t, "another private repo", r, err, 404)
	c, err = bob.CreateUserTokenWithResponse(ctx, client.CreateUserToken{Name: "notes", Repositories: ptr([]string{"bob/notes"})})
	want(t, "one for a personal repo", c, err, 201)
	br, err = h.as(ci.Token).CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "no", From: "main"})
	want(t, "a read-only one writes", br, err, 403)
	l, err = h.as(ci.Token).ListUserTokensWithResponse(ctx)
	want(t, "without user:tokens", l, err, 403)

	// The list has both, and no session or secret.
	l, err = bob.ListUserTokensWithResponse(ctx)
	want(t, "list", l, err, 200)
	var names []string
	for _, k := range l.JSON200.Items {
		names = append(names, k.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"ci", "laptop", "notes"}) || strings.Contains(string(l.Body), "hguser_") {
		t.Fatalf("listed %s", l.Body)
	}

	// Another user can't revoke it; bob can, and it stops at once.
	d, err := h.ui(fixture.SessionAlice).RevokeUserTokenWithResponse(ctx, full.Id)
	want(t, "alice revokes bob's", d, err, 404)
	d, err = bob.RevokeUserTokenWithResponse(ctx, full.Id)
	want(t, "revoke", d, err, 204)
	if a := h.srv.Last(t); a.Event != "user.token.revoked" {
		t.Fatalf("audit %+v", a)
	}
	me, err = h.as(full.Token).GetAuthenticatedUserWithResponse(ctx)
	want(t, "the revoked one", me, err, 401)
	d, err = bob.RevokeUserTokenWithResponse(ctx, full.Id)
	want(t, "revoke it again", d, err, 404)
}
