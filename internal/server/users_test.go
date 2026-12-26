package server_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

func TestAuthenticatedUser(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	r, err := h.as(fixture.TokenAlice).GetAuthenticatedUserWithResponse(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r.StatusCode() != 200 || r.JSON200.Login != "alice" || r.JSON200.Kind != client.AuthenticatedUserKindUser ||
		r.JSON200.Enterprise != "acme" || r.JSON200.OnBehalfOf != nil {
		t.Fatalf("alice: %d %s", r.StatusCode(), r.Body)
	}
	// An agent says whom it acts for.
	if r, _ := h.as(fixture.TokenAgentBob).GetAuthenticatedUserWithResponse(ctx); r.StatusCode() != 200 ||
		r.JSON200.Kind != client.AuthenticatedUserKindAgent || val(r.JSON200.OnBehalfOf) != "bob" {
		t.Fatalf("agent: %d %s", r.StatusCode(), r.Body)
	}
	// No one signed in: 401, which is how the SPA knows.
	if r, _ := h.as("").GetAuthenticatedUserWithResponse(ctx); r.StatusCode() != 401 {
		t.Fatalf("anonymous: %d %s", r.StatusCode(), r.Body)
	}
	// It needs user:read, as any other permission needs its scope.
	if r, _ := h.as(fixture.TokenBobReadOnly).GetAuthenticatedUserWithResponse(ctx); r.StatusCode() != 403 || code(t, r.Body) != "insufficient_scope" {
		t.Fatalf("repo:read token: %d %s", r.StatusCode(), r.Body)
	}
}

func TestIdentityProviders(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO identity_providers (enterprise_id, slug, issuer, client_id, display_name, disabled_at)
		SELECT id, 'okta', 'https://okta.test', 'c1', 'Acme Okta', NULL FROM enterprises WHERE slug = 'acme'
		UNION ALL SELECT id, 'entra-old', 'https://login.test', 'c2', 'Old', now() FROM enterprises WHERE slug = 'acme'
		UNION ALL SELECT id, 'aaa-google', 'https://accounts.test', 'c3', '', NULL FROM enterprises WHERE slug = 'acme'`); err != nil {
		t.Fatal(err)
	}
	// Anyone, before signing in, and whatever a token's scopes: by name, the
	// slug standing in for a missing one, the disabled one left out.
	for _, tok := range []string{"", fixture.TokenBobReadOnly, fixture.TokenAlice} {
		r, err := h.as(tok).ListIdentityProvidersWithResponse(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if r.StatusCode() != 200 {
			t.Fatalf("%q: %d %s", tok, r.StatusCode(), r.Body)
		}
		var got []string
		for _, p := range r.JSON200.Items {
			got = append(got, p.Slug+"="+p.Name+"@"+p.Url)
		}
		if strings.Join(got, ",") != "aaa-google=aaa-google@/login/aaa-google,okta=Acme Okta@/login/okta" {
			t.Fatalf("%q: %v", tok, got)
		}
	}
}

// A client learns what it may do, as the server will judge it: by role,
// narrowed by the credential.
func TestViewerPermissions(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	perms := func(tok, repo string) string {
		t.Helper()
		r, err := h.as(tok).GetRepositoryWithResponse(ctx, "acme", repo)
		if err != nil || r.StatusCode() != 200 {
			t.Fatalf("%s %s: %v %d %s", tok, repo, err, r.StatusCode(), r.Body)
		}
		return strings.Join(val(r.JSON200.ViewerPermissions), " ")
	}
	if got := perms(fixture.TokenBob, "widgets"); !strings.Contains(got, "repo.branches.write") || strings.Contains(got, "repo.delete") {
		t.Errorf("bob on widgets: %s", got)
	}
	if got := perms(fixture.TokenBobReadOnly, "widgets"); strings.Contains(got, "repo.branches.write") || !strings.Contains(got, "repo.contents.read") {
		t.Errorf("bob's repo:read token on widgets: %s", got)
	}
	if got := perms(fixture.TokenAlice, "widgets"); !strings.Contains(got, "repo.delete") || strings.Contains(got, "org.") {
		t.Errorf("alice on widgets: %s", got)
	}
	// Lists leave it out: it is per repo and costs a check each.
	l, _ := h.as(fixture.TokenBob).ListOrgRepositoriesWithResponse(ctx, "acme", nil)
	if l.StatusCode() != 200 || l.JSON200.Items[0].ViewerPermissions != nil {
		t.Fatalf("list: %d %s", l.StatusCode(), l.Body)
	}
}

func TestGetOrganization(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	get := func(tok string) *client.GetOrganizationResponse {
		t.Helper()
		r, err := h.as(tok).GetOrganizationWithResponse(ctx, "acme")
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	// Anyone, signed in or not, sees the org; what they may do differs.
	anon := get("")
	if anon.StatusCode() != 200 || anon.JSON200.Login != "acme" || strings.Join(anon.JSON200.ViewerPermissions, " ") != "org.read org.repos.list" {
		t.Fatalf("anonymous: %d %s", anon.StatusCode(), anon.Body)
	}
	if r := get(fixture.TokenAlice); !strings.Contains(strings.Join(r.JSON200.ViewerPermissions, " "), "org.repos.create") {
		t.Errorf("alice (owner): %s", r.Body)
	}
	if r := get(fixture.TokenBob); strings.Contains(strings.Join(r.JSON200.ViewerPermissions, " "), "org.repos.create") {
		t.Errorf("bob: %s", r.Body)
	}
	if r, _ := h.as("").GetOrganizationWithResponse(ctx, "nope"); r.StatusCode() != 404 {
		t.Errorf("no such org: %d", r.StatusCode())
	}
}

func TestGetUser(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob := h.as(fixture.TokenBob)
	r, err := bob.GetUserWithResponse(ctx, "Alice")
	if err != nil {
		t.Fatal(err)
	}
	if r.StatusCode() != 200 || r.JSON200.Login != "alice" || r.JSON200.Kind != client.UserProfileKindUser || r.JSON200.OnBehalfOf != nil {
		t.Fatalf("alice: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := bob.GetUserWithResponse(ctx, "agent-bob"); r.StatusCode() != 200 || val(r.JSON200.OnBehalfOf) != "bob" {
		t.Fatalf("agent: %d %s", r.StatusCode(), r.Body)
	}
	// Any credential may read profiles: a narrow token too.
	if r, _ := h.as(fixture.TokenBobReadOnly).GetUserWithResponse(ctx, "alice"); r.StatusCode() != 200 {
		t.Fatalf("repo:read token: %d %s", r.StatusCode(), r.Body)
	}
	// 404, alike: no such login, another enterprise's user, no one signed in,
	// a deleted user, and a tombstone's login.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET deleted_at = now() WHERE login = 'dave'`); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ token, login string }{
		{fixture.TokenBob, "nobody"}, {fixture.TokenBob, "carol"}, {fixture.TokenCarol, "alice"}, {"", "alice"},
		{fixture.TokenBob, "dave"}, {fixture.TokenBob, "deleted-" + fixture.Dave},
	} {
		if r, _ := h.as(c.token).GetUserWithResponse(ctx, c.login); r.StatusCode() != 404 {
			t.Errorf("%q as %q: %d %s", c.login, c.token, r.StatusCode(), r.Body)
		}
	}
}
