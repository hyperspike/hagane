package server_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

// signer is a trust domain's JWT-SVID key.
type signer struct {
	kid string
	key *ecdsa.PrivateKey
}

func newSigner(t *testing.T, kid string) signer {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return signer{kid: kid, key: k}
}

func bundleOf(t *testing.T, ss ...signer) client.JWKS {
	t.Helper()
	set := jose.JSONWebKeySet{}
	for _, s := range ss {
		set.Keys = append(set.Keys, jose.JSONWebKey{Key: &s.key.PublicKey, KeyID: s.kid, Algorithm: "ES256", Use: "jwt-svid"})
	}
	raw, _ := json.Marshal(set)
	var out client.JWKS
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (s signer) svid(t *testing.T, sub string, aud string, exp time.Time) string {
	t.Helper()
	sig, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: s.key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", s.kid))
	if err != nil {
		t.Fatal(err)
	}
	tok, err := jwt.Signed(sig).Claims(jwt.Claims{Subject: sub, Audience: jwt.Audience{aud}, Expiry: jwt.NewNumericDate(exp),
		IssuedAt: jwt.NewNumericDate(fixture.Now)}).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func trust(t *testing.T, h *harness, name string, ss ...signer) {
	t.Helper()
	b := bundleOf(t, ss...)
	r, err := h.as(fixture.TokenAlice).CreateTrustDomainWithResponse(ctx, "acme", client.CreateTrustDomain{Name: name, Bundle: &b})
	want(t, "trust "+name, r, err, 201)
}

func TestTrustDomains(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	k1 := newSigner(t, "k1")
	b := bundleOf(t, k1)

	for _, c := range []struct {
		who, token string
		want       int
	}{{"a member", fixture.TokenDave, 403}, {"an agent", fixture.TokenAgentBob, 403}, {"another enterprise", fixture.TokenCarol, 404}} {
		r, err := h.as(c.token).CreateTrustDomainWithResponse(ctx, "acme", client.CreateTrustDomain{Name: "acme.example", Bundle: &b})
		want(t, c.who+" trusts a domain", r, err, c.want)
	}
	r, err := alice.CreateTrustDomainWithResponse(ctx, "acme", client.CreateTrustDomain{Name: "acme.example"})
	want(t, "no bundle", r, err, 400)
	priv := map[string]any{"keys": []any{map[string]any{"kty": "EC", "crv": "P-256", "kid": "p", "x": "AA", "y": "AA", "d": "AA"}}}
	raw, _ := json.Marshal(priv)
	var pb client.JWKS
	_ = json.Unmarshal(raw, &pb)
	r, err = alice.CreateTrustDomainWithResponse(ctx, "acme", client.CreateTrustDomain{Name: "acme.example", Bundle: &pb})
	want(t, "a bundle with a private key", r, err, 400)
	r, err = alice.CreateTrustDomainWithResponse(ctx, "acme", client.CreateTrustDomain{Name: "acme.example", Bundle: &b})
	want(t, "trust acme.example", r, err, 201)
	if d := r.JSON201; len(d.Keys) != 1 || d.Keys[0].Kid != "k1" || d.Keys[0].Kty != "EC" {
		t.Fatalf("trust domain %+v", d)
	}
	if a := h.srv.Last(t); a.Event != "spiffe.domain.created" {
		t.Fatalf("audit %+v", a)
	}
	r, err = alice.CreateTrustDomainWithResponse(ctx, "acme", client.CreateTrustDomain{Name: "acme.example", Bundle: &b})
	want(t, "trust it again", r, err, 409)

	// From a bundle endpoint (SPIFFE's https_web profile).
	k2 := newSigner(t, "k2")
	serve := bundleOf(t, k2)
	ep := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bundle" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": serve.Keys, "spiffe_refresh_hint": 600})
	}))
	t.Cleanup(ep.Close)
	h.srv.SPIFFEClient.Transport = ep.Client().Transport
	r, err = alice.CreateTrustDomainWithResponse(ctx, "acme", client.CreateTrustDomain{Name: "ci.example", BundleEndpoint: ptr(ep.URL + "/bundle")})
	want(t, "trust ci.example by its endpoint", r, err, 201)
	if d := r.JSON201; len(d.Keys) != 1 || d.Keys[0].Kid != "k2" || d.BundleEndpoint == nil || d.RefreshedAt == nil {
		t.Fatalf("trust domain %+v", d)
	}
	r, err = alice.CreateTrustDomainWithResponse(ctx, "acme", client.CreateTrustDomain{Name: "down.example",
		BundleEndpoint: ptr(ep.URL + "/missing")})
	want(t, "an endpoint that doesn't answer", r, err, 400)

	// The server refreshes it when its hint says to.
	serve = bundleOf(t, newSigner(t, "k3"))
	if n, err := h.srv.SPIFFE.Refresh(ctx); err != nil || n != 0 {
		t.Fatalf("refresh, not due: %d %v", n, err)
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE spiffe_trust_domains SET refreshed_at = refreshed_at - interval '11 minutes'
		WHERE name = 'ci.example'`); err != nil {
		t.Fatal(err)
	}
	if n, err := h.srv.SPIFFE.Refresh(ctx); err != nil || n != 1 {
		t.Fatalf("refresh: %d %v", n, err)
	}
	g, err := alice.GetTrustDomainWithResponse(ctx, "acme", "ci.example")
	want(t, "get ci.example", g, err, 200)
	if k := g.JSON200.Keys; len(k) != 1 || k[0].Kid != "k3" {
		t.Fatalf("refreshed keys %+v", k)
	}

	l, err := h.as(fixture.TokenAlice).ListTrustDomainsWithResponse(ctx, "acme")
	want(t, "list", l, err, 200)
	if len(l.JSON200.Items) < 2 || l.JSON200.Items[0].Name != "acme.example" {
		t.Fatalf("trust domains %+v", l.JSON200.Items)
	}
	d, err := alice.DeleteTrustDomainWithResponse(ctx, "acme", "ci.example")
	want(t, "stop trusting ci.example", d, err, 204)
	g, err = alice.GetTrustDomainWithResponse(ctx, "acme", "ci.example")
	want(t, "get it", g, err, 404)
}

func TestSPIFFEAuth(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	k1, k2 := newSigner(t, "k1"), newSigner(t, "k2")

	b, err := alice.CreateBotWithResponse(ctx, "acme", client.CreateBot{Login: "ci-bot", SpiffeId: ptr("spiffe://acme.example/ci")})
	want(t, "a bot in an untrusted domain", b, err, 400)
	trust(t, h, "acme.example", k1)
	b, err = alice.CreateBotWithResponse(ctx, "acme", client.CreateBot{Login: "ci-bot", SpiffeId: ptr("spiffe://acme.example/ci")})
	want(t, "a bot in a trusted domain", b, err, 201)
	sc, err := alice.SetCollaboratorWithResponse(ctx, "acme", "widgets", "ci-bot", client.SetCollaborator{Role: "write"})
	want(t, "the bot writes widgets", sc, err, 200)

	exp := fixture.Now.Add(5 * time.Minute)
	good := k1.svid(t, "spiffe://acme.example/ci", servertest.SPIFFEAudience, exp)
	for i := range 2 { // the second time, as the credential it became
		c, err := h.as(good).CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "svid-" + string(rune('a'+i)), From: "main"})
		want(t, "the bot, by SVID, creates a branch", c, err, 201)
	}
	if a := h.srv.Last(t); a.Actor != "ci-bot" || a.ActorKind != "bot" {
		t.Fatalf("audit %+v", a)
	}

	hs, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.HS256, Key: []byte("0123456789abcdef0123456789abcdef")},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "k1"))
	hmacTok, _ := jwt.Signed(hs).Claims(jwt.Claims{Subject: "spiffe://acme.example/ci", Audience: jwt.Audience{servertest.SPIFFEAudience},
		Expiry: jwt.NewNumericDate(exp)}).Serialize()
	for _, c := range []struct {
		what, tok string
	}{
		{"another audience", k1.svid(t, "spiffe://acme.example/ci", "https://elsewhere.example", exp)},
		{"expired", k1.svid(t, "spiffe://acme.example/ci", servertest.SPIFFEAudience, fixture.Now.Add(-time.Minute))},
		{"too long-lived", k1.svid(t, "spiffe://acme.example/ci", servertest.SPIFFEAudience, fixture.Now.Add(2*time.Hour))},
		{"an untrusted key", k2.svid(t, "spiffe://acme.example/ci", servertest.SPIFFEAudience, exp)},
		{"an ID no bot has", k1.svid(t, "spiffe://acme.example/other", servertest.SPIFFEAudience, exp)},
		{"an untrusted domain", k1.svid(t, "spiffe://evil.example/ci", servertest.SPIFFEAudience, exp)},
		{"HMAC", hmacTok},
	} {
		r, err := h.as(c.tok).GetOrgMemberWithResponse(ctx, "acme", "alice")
		want(t, c.what, r, err, 401)
	}

	// New keys revoke what the old ones signed.
	nb := bundleOf(t, k2)
	u, err := alice.UpdateTrustDomainWithResponse(ctx, "acme", "acme.example", client.UpdateTrustDomain{Bundle: &nb})
	want(t, "rotate to k2", u, err, 200)
	r, err := h.as(good).GetOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "the k1 SVID after rotation", r, err, 401)
	rotated := k2.svid(t, "spiffe://acme.example/ci", servertest.SPIFFEAudience, exp)
	r, err = h.as(rotated).GetOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "a k2 SVID", r, err, 200)

	// Unbinding the bot revokes its SVIDs; so does no longer trusting the
	// domain.
	ub, err := alice.UpdateBotWithResponse(ctx, "acme", "ci-bot", client.UpdateBot{SpiffeId: ptr("")})
	want(t, "unbind", ub, err, 200)
	r, err = h.as(rotated).GetOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "the SVID of an unbound bot", r, err, 401)
	ub, err = alice.UpdateBotWithResponse(ctx, "acme", "ci-bot", client.UpdateBot{SpiffeId: ptr("spiffe://acme.example/ci")})
	want(t, "bind again", ub, err, 200)
	again := k2.svid(t, "spiffe://acme.example/ci", servertest.SPIFFEAudience, exp.Add(time.Second))
	r, err = h.as(again).GetOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "a new SVID", r, err, 200)
	d, err := alice.DeleteTrustDomainWithResponse(ctx, "acme", "acme.example")
	want(t, "stop trusting acme.example", d, err, 204)
	r, err = h.as(again).GetOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "an SVID of a domain no longer trusted", r, err, 401)
}
