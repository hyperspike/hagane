package server_test

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/store"
)

// TestSealedSecrets: the secrets the API is given are stored sealed, bound
// to their row, and never read back; with no secret store they're refused.
func TestSealedSecrets(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	stored := func(table, slug string) (id, v string) {
		t.Helper()
		col := map[string]string{"identity_providers": "client_secret", "audit_streams": "secret"}[table]
		key := map[string]string{"identity_providers": "slug", "audit_streams": "name"}[table]
		if err := h.srv.DB.Super.QueryRow(ctx, "SELECT id::text, "+col+" FROM "+table+" WHERE "+key+" = $1", slug).Scan(&id, &v); err != nil {
			t.Fatal(err)
		}
		return id, v
	}
	opens := func(table, col, id, v, want string) {
		t.Helper()
		if !secrets.Sealed(v) || strings.Contains(v, want) {
			t.Fatalf("%s stored %q", table, v)
		}
		if got, err := h.srv.Secrets.Open(ctx, v, secrets.AAD(table, col, id)); err != nil || got != want {
			t.Fatalf("%s opens to %q %v", table, got, err)
		}
	}

	// A provider with a client secret, through the API.
	c, err := alice.CreateEnterpriseIdentityProviderWithResponse(ctx, "acme", client.CreateEnterpriseIdentityProvider{
		Slug: "okta", Issuer: ptr("https://acme.okta.example"), ClientId: ptr("hagane"), ClientSecret: ptr("okta-s3cret")})
	want(t, "add okta with a secret", c, err, 201)
	if !c.JSON201.HasClientSecret || strings.Contains(string(c.Body), "okta-s3cret") {
		t.Fatalf("provider %s", c.Body)
	}
	id, v := stored("identity_providers", "okta")
	opens("identity_providers", "client_secret", id, v, "okta-s3cret")
	// Bound to its row: under another provider's id it doesn't open.
	if _, err := h.srv.Secrets.Open(ctx, v, secrets.AAD("identity_providers", "client_secret", fixture.EnterpriseAcme)); err == nil {
		t.Fatal("opened under another row")
	}

	u, err := alice.UpdateEnterpriseIdentityProviderWithResponse(ctx, "acme", "okta", client.UpdateEnterpriseIdentityProvider{ClientSecret: ptr("rotated-s3cret")})
	want(t, "rotate it", u, err, 200)
	_, v2 := stored("identity_providers", "okta")
	opens("identity_providers", "client_secret", id, v2, "rotated-s3cret")
	if a := h.srv.Last(t); a.Event != "idp.updated" {
		t.Fatalf("audit %+v", a)
	}
	u, err = alice.UpdateEnterpriseIdentityProviderWithResponse(ctx, "acme", "okta", client.UpdateEnterpriseIdentityProvider{DisplayName: ptr("Okta")})
	want(t, "rename it", u, err, 200)
	if _, v3 := stored("identity_providers", "okta"); v3 != v2 {
		t.Fatal("renaming changed the secret")
	}
	u, err = alice.UpdateEnterpriseIdentityProviderWithResponse(ctx, "acme", "okta", client.UpdateEnterpriseIdentityProvider{ClientSecret: ptr("")})
	want(t, "remove it", u, err, 200)
	if _, v4 := stored("identity_providers", "okta"); v4 != "" || u.JSON200.HasClientSecret {
		t.Fatalf("removed: %q %+v", v4, u.JSON200)
	}
	b, err := h.as(fixture.TokenBob).UpdateEnterpriseIdentityProviderWithResponse(ctx, "acme", "okta", client.UpdateEnterpriseIdentityProvider{ClientSecret: ptr("bob")})
	want(t, "a member sets it", b, err, 403)

	// The function refuses a secret in the clear, whoever calls it.
	if _, err := h.srv.DB.App.Exec(ctx, "SELECT hagane_set_idp_secret($1, 'okta', 'plain')", fixture.EnterpriseAcme); err == nil {
		t.Fatal("stored a plaintext secret")
	}

	// A stream's secret.
	s, err := alice.CreateAuditStreamWithResponse(ctx, "acme", client.CreateAuditStream{Name: "siem", Kind: client.Https,
		Url: "https://siem.example/ingest", Secret: "0123456789abcdef"})
	want(t, "a stream", s, err, 201)
	sid, sv := stored("audit_streams", "siem")
	if sid != s.JSON201.Id.String() {
		t.Fatalf("stream id %s, stored %s", s.JSON201.Id, sid)
	}
	opens("audit_streams", "secret", sid, sv, "0123456789abcdef")
	us, err := alice.UpdateAuditStreamWithResponse(ctx, "acme", s.JSON201.Id, client.UpdateAuditStream{Secret: ptr("fedcba9876543210")})
	want(t, "a new stream secret", us, err, 200)
	_, sv = stored("audit_streams", "siem")
	opens("audit_streams", "secret", sid, sv, "fedcba9876543210")

	// No secret store: refused, not kept in the clear.
	bare := server.NewServer(&store.Store{Pool: h.srv.DB.App}, h.srv.Git, server.Options{Now: func() time.Time { return fixture.Now }})
	ts := httptest.NewServer(newConformance(t).wrap(server.New(bare)))
	t.Cleanup(ts.Close)
	nc := (&harness{t: t, srv: h.srv, ts: ts}).as(fixture.TokenAlice)
	n, err := nc.CreateAuditStreamWithResponse(ctx, "acme", client.CreateAuditStream{Name: "plain", Kind: client.Https,
		Url: "https://siem.example/ingest", Secret: "0123456789abcdef"})
	want(t, "a stream with no store", n, err, 503)
	if code(t, n.Body) != "no_secret_store" {
		t.Fatalf("problem %s", n.Body)
	}
	ni, err := nc.UpdateEnterpriseIdentityProviderWithResponse(ctx, "acme", "okta", client.UpdateEnterpriseIdentityProvider{ClientSecret: ptr("x")})
	want(t, "a client secret with no store", ni, err, 503)
	ni, err = nc.UpdateEnterpriseIdentityProviderWithResponse(ctx, "acme", "okta", client.UpdateEnterpriseIdentityProvider{ClientSecret: ptr("")})
	want(t, "removing one needs no store", ni, err, 200)
}
