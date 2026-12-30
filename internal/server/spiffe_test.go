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

// Another enterprise may trust a trust domain of the same name with keys of
// its own. Those keys never sign for acme's bots, even under the same kid,
// and they don't stop acme's own keys from verifying.
func TestSPIFFEOtherEnterprise(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	mine, theirs, theirsOnly := newSigner(t, "k1"), newSigner(t, "k1"), newSigner(t, "k9")
	trust(t, h, "acme.example", mine)
	b, err := alice.CreateBotWithResponse(ctx, "acme", client.CreateBot{Login: "ci-bot", SpiffeId: ptr("spiffe://acme.example/ci")})
	want(t, "a bot in a trusted domain", b, err, 201)

	// As the other enterprise's owners would, through its own API.
	theirBundle, _ := json.Marshal(bundleOf(t, theirs, theirsOnly))
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO spiffe_trust_domains (enterprise_id, name, jwks, created_at, updated_at)
		VALUES ($1, 'acme.example', $2, $3, $3)`, fixture.EnterpriseOther, theirBundle, fixture.Now); err != nil {
		t.Fatal(err)
	}
	exp := fixture.Now.Add(5 * time.Minute)
	forged := theirs.svid(t, "spiffe://acme.example/ci", servertest.SPIFFEAudience, exp)
	r, err := h.as(forged).GetOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "an SVID signed by another enterprise's key", r, err, 401)
	forged = theirsOnly.svid(t, "spiffe://acme.example/ci", servertest.SPIFFEAudience, exp)
	r, err = h.as(forged).GetOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "an SVID under a kid only another enterprise has", r, err, 401)
	good := mine.svid(t, "spiffe://acme.example/ci", servertest.SPIFFEAudience, exp)
	r, err = h.as(good).GetOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "acme's own SVID, beside the other enterprise's key", r, err, 200)
}

// A bundle change revokes only the SVIDs a removed or changed key signed:
// SPIRE adds a key every rotation, while its agent keeps serving SVIDs the
// older key signed.
func TestSPIFFEKeyAdded(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	k1, k2 := newSigner(t, "k1"), newSigner(t, "k2")
	trust(t, h, "acme.example", k1)
	b, err := alice.CreateBotWithResponse(ctx, "acme", client.CreateBot{Login: "ci-bot", SpiffeId: ptr("spiffe://acme.example/ci")})
	want(t, "a bot", b, err, 201)
	exp := fixture.Now.Add(5 * time.Minute)
	old := k1.svid(t, "spiffe://acme.example/ci", servertest.SPIFFEAudience, exp)
	r, err := h.as(old).GetOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "a k1 SVID", r, err, 200)

	both := bundleOf(t, k1, k2)
	u, err := alice.UpdateTrustDomainWithResponse(ctx, "acme", "acme.example", client.UpdateTrustDomain{Bundle: &both})
	want(t, "add k2", u, err, 200)
	r, err = h.as(old).GetOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "the k1 SVID once k2 is added", r, err, 200)

	// The same kid with another key is another key.
	k1b := newSigner(t, "k1")
	swapped := bundleOf(t, k1b, k2)
	u, err = alice.UpdateTrustDomainWithResponse(ctx, "acme", "acme.example", client.UpdateTrustDomain{Bundle: &swapped})
	want(t, "replace k1's key", u, err, 200)
	r, err = h.as(old).GetOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "the k1 SVID once k1's key changed", r, err, 401)
}

// No bot may be bound under a trust domain's unbindable prefixes, such as
// agents' sandboxes', whose SVIDs then get nothing from Hagane.
func TestSPIFFEUnbindable(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	k1 := newSigner(t, "k1")
	b := bundleOf(t, k1)
	sandbox := "spiffe://acme.example/forge-operator/sandbox/"
	r, err := alice.CreateTrustDomainWithResponse(ctx, "acme", client.CreateTrustDomain{Name: "acme.example", Bundle: &b,
		UnbindablePrefixes: &[]string{"spiffe://elsewhere.example/x/"}})
	want(t, "a prefix of another domain", r, err, 400)
	r, err = alice.CreateTrustDomainWithResponse(ctx, "acme", client.CreateTrustDomain{Name: "acme.example", Bundle: &b,
		UnbindablePrefixes: &[]string{sandbox}})
	want(t, "trust with a sandbox prefix", r, err, 201)
	if p := r.JSON201.UnbindablePrefixes; len(p) != 1 || p[0] != sandbox {
		t.Fatalf("prefixes %v", p)
	}

	cb, err := alice.CreateBotWithResponse(ctx, "acme", client.CreateBot{Login: "sneaky", SpiffeId: ptr(sandbox + "ns/runners")})
	want(t, "an org bot under the prefix", cb, err, 409)
	eb, err := alice.CreateEnterpriseBotWithResponse(ctx, "acme", client.CreateBot{Login: "sneaky-e", SpiffeId: ptr(sandbox + "ns/runners")})
	want(t, "an enterprise bot under the prefix", eb, err, 409)
	cb, err = alice.CreateBotWithResponse(ctx, "acme", client.CreateBot{Login: "ci-bot", SpiffeId: ptr("spiffe://acme.example/ci")})
	want(t, "a bot elsewhere in the domain", cb, err, 201)
	ub, err := alice.UpdateBotWithResponse(ctx, "acme", "ci-bot", client.UpdateBot{SpiffeId: ptr(sandbox + "ns/runners")})
	want(t, "rebind under the prefix", ub, err, 409)

	// Not even written past the API: the SVID gets nothing.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET spiffe_id = $1 WHERE login = 'ci-bot'`, sandbox+"ns/runners"); err == nil {
		t.Fatal("bound under the prefix in the database")
	}
	exp := fixture.Now.Add(5 * time.Minute)
	sr, err := h.as(k1.svid(t, sandbox+"ns/runners", servertest.SPIFFEAudience, exp)).GetOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "a sandbox's SVID", sr, err, 401)

	// A prefix a bot is bound under is refused; once made unbindable, the
	// bot's accepted SVIDs go.
	ci := k1.svid(t, "spiffe://acme.example/ci", servertest.SPIFFEAudience, exp)
	sr, err = h.as(ci).GetOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "ci-bot's SVID", sr, err, 200)
	u, err := alice.UpdateTrustDomainWithResponse(ctx, "acme", "acme.example", client.UpdateTrustDomain{
		UnbindablePrefixes: &[]string{sandbox, "spiffe://acme.example/ci"}})
	want(t, "a prefix ci-bot is bound under", u, err, 409)
	ub, err = alice.UpdateBotWithResponse(ctx, "acme", "ci-bot", client.UpdateBot{SpiffeId: ptr("")})
	want(t, "unbind ci-bot", ub, err, 200)
	u, err = alice.UpdateTrustDomainWithResponse(ctx, "acme", "acme.example", client.UpdateTrustDomain{
		UnbindablePrefixes: &[]string{}})
	want(t, "clear the prefixes", u, err, 200)
	if p := u.JSON200.UnbindablePrefixes; len(p) != 0 {
		t.Fatalf("prefixes %v", p)
	}
	ub, err = alice.UpdateBotWithResponse(ctx, "acme", "ci-bot", client.UpdateBot{SpiffeId: ptr(sandbox + "ns/runners")})
	want(t, "bind once cleared", ub, err, 200)
}

// A bot's spiffe_scopes narrow its SVIDs as a token's scopes narrow it,
// and changing them revokes the SVIDs it has used.
func TestSPIFFEScopes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	k1 := newSigner(t, "k1")
	trust(t, h, "acme.example", k1)
	const id = "spiffe://acme.example/scaler"
	r, err := alice.CreateBotWithResponse(ctx, "acme", client.CreateBot{Login: "scaler", SpiffeId: ptr(id),
		SpiffeScopes: &[]string{"nope"}})
	want(t, "an unknown scope", r, err, 400)
	r, err = alice.CreateBotWithResponse(ctx, "acme", client.CreateBot{Login: "scaler", SpiffeId: ptr(id),
		SpiffeScopes: &[]string{"org:runners"}})
	want(t, "a bot narrowed to org:runners", r, err, 201)
	if p := r.JSON201.SpiffePermissions; p == nil || len(*p) != 1 || (*p)[0] != "org.runners.write" {
		t.Fatalf("spiffe_permissions %v", p)
	}
	sm, err := alice.SetOrgMemberWithResponse(ctx, "acme", "scaler", client.SetOrgMember{Role: ptr("owner")})
	want(t, "it owns the org", sm, err, 200)

	exp := fixture.Now.Add(5 * time.Minute)
	narrow := k1.svid(t, id, servertest.SPIFFEAudience, exp)
	lr, err := h.as(narrow).ListOrgRunnersWithResponse(ctx, "acme", nil)
	want(t, "its SVID lists the runners", lr, err, 200)
	m, err := h.as(narrow).GetOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "its SVID reads a member", m, err, 403)

	u, err := alice.UpdateBotWithResponse(ctx, "acme", "scaler", client.UpdateBot{SpiffeScopes: &[]string{}})
	want(t, "widen it", u, err, 200)
	if u.JSON200.SpiffePermissions != nil {
		t.Fatalf("spiffe_permissions %v", *u.JSON200.SpiffePermissions)
	}
	if a := h.srv.Last(t); a.Event != "bot.updated" {
		t.Fatalf("audit %+v", a)
	}
	lr, err = h.as(narrow).ListOrgRunnersWithResponse(ctx, "acme", nil)
	want(t, "the narrowed SVID, once widened", lr, err, 401)
	wide := k1.svid(t, id, servertest.SPIFFEAudience, exp.Add(time.Second))
	m, err = h.as(wide).GetOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "a new SVID reads a member", m, err, 200)
	g, err := alice.GetBotWithResponse(ctx, "acme", "scaler")
	want(t, "get it", g, err, 200)
	if g.JSON200.SpiffePermissions != nil {
		t.Fatalf("spiffe_permissions %v", *g.JSON200.SpiffePermissions)
	}
}
