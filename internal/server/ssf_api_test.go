package server_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

func TestSSFReceiverAPI(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO identity_providers (id, enterprise_id, slug, issuer, client_id)
		VALUES (gen_random_uuid(), $1, 'acme-okta', 'https://acme.okta.example', 'hagane')`, fixture.EnterpriseAcme); err != nil {
		t.Fatal(err)
	}
	alice := h.as(fixture.TokenAlice)
	g, err := alice.GetIdentityProviderSsfWithResponse(ctx, "acme", "acme-okta")
	want(t, "none yet", g, err, 404)
	p, err := alice.SetIdentityProviderSsfWithResponse(ctx, "acme", "acme-okta", client.SetSSFReceiver{Issuer: "https://acme.okta.example"})
	want(t, "set", p, err, 200)
	r := p.JSON200
	if !strings.HasSuffix(r.PushUrl, "/ssf/acme-okta/events") || r.Audience != r.PushUrl || r.DeliveryMethod != "urn:ietf:rfc:8935" || r.JwksUri != "" || !r.RevokeTokens {
		t.Fatalf("receiver %+v", r)
	}
	p, err = alice.SetIdentityProviderSsfWithResponse(ctx, "acme", "acme-okta", client.SetSSFReceiver{Issuer: "https://acme.okta.example",
		JwksUri: ptr("https://acme.okta.example/keys"), Audience: ptr("hagane"), RevokeTokens: ptr(false)})
	want(t, "change", p, err, 200)
	if p.JSON200.Audience != "hagane" || p.JSON200.JwksUri != "https://acme.okta.example/keys" || p.JSON200.RevokeTokens {
		t.Fatalf("changed %+v", p.JSON200)
	}
	if b, err := alice.SetIdentityProviderSsfWithResponse(ctx, "acme", "acme-okta", client.SetSSFReceiver{Issuer: "http://plain.example"}); err != nil || b.StatusCode() != 400 {
		t.Fatalf("http issuer: %v %d", err, b.StatusCode())
	}
	// Another enterprise's provider is as none.
	if c, err := h.as(fixture.TokenCarol).GetIdentityProviderSsfWithResponse(ctx, "acme", "acme-okta"); err != nil || c.StatusCode() == 200 {
		t.Fatalf("carol reads it: %v %d", err, c.StatusCode())
	}
	if b, err := h.as(fixture.TokenBob).SetIdentityProviderSsfWithResponse(ctx, "acme", "acme-okta", client.SetSSFReceiver{Issuer: "https://evil.example"}); err != nil || b.StatusCode() != 403 {
		t.Fatalf("bob sets it: %v %d", err, b.StatusCode())
	}
	d, err := alice.DeleteIdentityProviderSsfWithResponse(ctx, "acme", "acme-okta")
	want(t, "delete", d, err, 204)
	g, err = alice.GetIdentityProviderSsfWithResponse(ctx, "acme", "acme-okta")
	want(t, "gone", g, err, 404)
	var n int
	_ = h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event IN ('idp.ssf.updated', 'idp.ssf.deleted')`).Scan(&n)
	if n != 3 {
		t.Errorf("%d audit records, want 3", n)
	}
}
