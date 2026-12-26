package server_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

func TestEnterpriseSSO(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)

	okta := client.CreateEnterpriseIdentityProvider{Slug: "okta", Issuer: ptr("https://acme.okta.example"), ClientId: ptr("hagane"),
		DisplayName: ptr("Acme SSO"), RequiredAcr: &[]string{"phr"}}
	c, err := bob.CreateEnterpriseIdentityProviderWithResponse(ctx, "acme", okta)
	want(t, "a member adds a provider", c, err, 403)
	c, err = h.as(fixture.TokenAgentBob).CreateEnterpriseIdentityProviderWithResponse(ctx, "acme", okta)
	want(t, "an agent does", c, err, 403)
	for what, b := range map[string]client.CreateEnterpriseIdentityProvider{
		"an http issuer":            {Slug: "x", Issuer: ptr("http://idp.example"), ClientId: ptr("c")},
		"Entra as plain OIDC":       {Slug: "x", Issuer: ptr("https://login.microsoftonline.com/common/v2.0"), ClientId: ptr("c")},
		"Entra on /common":          {Slug: "x", Kind: ptr(client.IdpKindEntra), TenantId: ptr("common"), ClientId: ptr("c")},
		"Entra with its own issuer": {Slug: "x", Kind: ptr(client.IdpKindEntra), TenantId: ptr("0b3f2c1e-1111-4222-8333-444455556666"), Issuer: ptr("https://x.example"), ClientId: ptr("c")},
		"no openid scope":           {Slug: "x", Issuer: ptr("https://idp.example"), ClientId: ptr("c"), Scopes: &[]string{"email"}},
	} {
		c, err := alice.CreateEnterpriseIdentityProviderWithResponse(ctx, "acme", b)
		want(t, what, c, err, 400)
	}
	c, err = alice.CreateEnterpriseIdentityProviderWithResponse(ctx, "acme", okta)
	want(t, "the enterprise owner adds okta", c, err, 201)
	if p := c.JSON201; p.HasClientSecret || p.SubjectClaim != "sub" || p.SessionTtl != 12*3600 || len(p.Scopes) != 3 ||
		p.SignInPath != "/login/okta" || len(p.RequiredAcr) != 1 {
		t.Fatalf("provider %+v", p)
	}
	if a := h.srv.Last(t); a.Event != "idp.created" {
		t.Fatalf("audit %+v", a)
	}
	c, err = alice.CreateEnterpriseIdentityProviderWithResponse(ctx, "acme", okta)
	want(t, "again", c, err, 409)
	e, err := alice.CreateEnterpriseIdentityProviderWithResponse(ctx, "acme", client.CreateEnterpriseIdentityProvider{
		Slug: "entra", Kind: ptr(client.IdpKindEntra), TenantId: ptr("0B3F2C1E-1111-4222-8333-444455556666"), ClientId: ptr("c")})
	want(t, "an Entra provider", e, err, 201)
	if e.JSON201.Issuer != "https://login.microsoftonline.com/0b3f2c1e-1111-4222-8333-444455556666/v2.0" || e.JSON201.SubjectClaim != "oid" {
		t.Fatalf("provider %+v", e.JSON201)
	}
	l, err := bob.ListEnterpriseIdentityProvidersWithResponse(ctx, "acme")
	want(t, "a member lists them", l, err, 403)
	l, err = alice.ListEnterpriseIdentityProvidersWithResponse(ctx, "acme")
	want(t, "the owner does", l, err, 200)
	if len(l.JSON200.Items) != 2 || l.JSON200.Items[0].Slug != "entra" {
		t.Fatalf("providers %+v", l.JSON200.Items)
	}

	// Disabled, an org can't require it.
	u, err := alice.UpdateEnterpriseIdentityProviderWithResponse(ctx, "acme", "okta", client.UpdateEnterpriseIdentityProvider{Disabled: ptr(true)})
	want(t, "disable okta", u, err, 200)
	if !u.JSON200.Disabled || u.JSON200.DisplayName != "Acme SSO" {
		t.Fatalf("provider %+v", u.JSON200)
	}
	s, err := alice.SetOrgSsoWithResponse(ctx, "acme", "acme", client.SetOrgSSO{IdentityProvider: "okta"})
	want(t, "require a disabled provider", s, err, 400)
	u, err = alice.UpdateEnterpriseIdentityProviderWithResponse(ctx, "acme", "okta", client.UpdateEnterpriseIdentityProvider{Disabled: ptr(false)})
	want(t, "enable it", u, err, 200)
	s, err = alice.SetOrgSsoWithResponse(ctx, "acme", "acme", client.SetOrgSSO{IdentityProvider: "nope"})
	want(t, "require a provider that isn't there", s, err, 400)
	s, err = bob.SetOrgSsoWithResponse(ctx, "acme", "acme", client.SetOrgSSO{IdentityProvider: "okta"})
	want(t, "a member requires it", s, err, 403)

	// Required, a token works only for someone with an identity there.
	r, err := bob.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "bob reads widgets", r, err, 200)
	s, err = alice.SetOrgSsoWithResponse(ctx, "acme", "acme", client.SetOrgSSO{IdentityProvider: "okta"})
	want(t, "require okta for acme", s, err, 200)
	if a := h.srv.Last(t); a.Event != "org.sso.updated" {
		t.Fatalf("audit %+v", a)
	}
	r, err = bob.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "bob without an okta identity", r, err, 403)
	if code(t, r.Body) != "sso_required" || !strings.Contains(string(r.Body), `"sign_in":"/login/okta"`) {
		t.Fatalf("code %s", r.Body)
	}
	tm, err := bob.ListTeamsWithResponse(ctx, "acme", nil)
	want(t, "bob lists the org's teams", tm, err, 403)
	pub, err := bob.GetRepositoryWithResponse(ctx, "acme", "site")
	want(t, "bob reads a public repo", pub, err, 200)
	cr, err := h.as(fixture.TokenCarol).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "another enterprise's user, as before", cr, err, 404)
	ag, err := h.as(fixture.TokenAgentBob).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "bob's agent", ag, err, 403)

	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO external_identities (provider_id, subject, principal_id)
		SELECT id, 'sub-bob', $1 FROM identity_providers WHERE slug = 'okta'`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	r, err = bob.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "bob with one", r, err, 200)
	ag, err = h.as(fixture.TokenAgentBob).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "bob's agent then", ag, err, 200)

	// Over git there is no session: the identity decides.
	su := h.srv.DB.Super
	if _, err := su.Exec(ctx, `UPDATE principals SET gitdb_id = 9001 WHERE id = $1`, fixture.Alice); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `UPDATE repos SET gitdb_id = 9002 WHERE id = $1`, fixture.RepoWidgets); err != nil {
		t.Fatal(err)
	}
	overGit := func() bool {
		t.Helper()
		var ok bool
		if err := su.QueryRow(ctx, `SELECT coalesce('repo.contents.read' = ANY(perms), false) FROM hagane_gitdb_check(9001, 9002)`).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if overGit() {
		t.Fatal("alice reads widgets over git without an okta identity")
	}

	// The enterprise's owner, held out of the org, still lifts it.
	ar, err := alice.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "alice without an okta identity", ar, err, 403)
	g, err := alice.GetOrgSsoWithResponse(ctx, "acme", "acme")
	want(t, "the org's requirement", g, err, 200)
	if g.JSON200.IdentityProvider != "okta" {
		t.Fatalf("sso %+v", g.JSON200)
	}
	s, err = alice.SetOrgSsoWithResponse(ctx, "acme", "acme", client.SetOrgSSO{IdentityProvider: ""})
	want(t, "lift it", s, err, 200)
	ar, err = alice.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "alice then", ar, err, 200)
	if !overGit() {
		t.Fatal("alice can't read widgets over git once it's lifted")
	}
}
