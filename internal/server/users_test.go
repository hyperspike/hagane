package server_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

func TestAuthenticatedUser(t *testing.T) {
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
