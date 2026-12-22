package issuer_test

import (
	"crypto/rsa"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4"

	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

// TestRS256: an RS256 issuer at a path (the Actions issuer's shape), with
// keys of its own in the database and in Transit, as a federating cloud
// sees it: discovery, a JWKS with use sig and alg RS256, and a token
// go-oidc verifies. Hagane's own ES256 keys stay apart.
func TestRS256(t *testing.T) {
	d := pgtest.Shared(t).NewDB(t)
	mux := http.NewServeMux()
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	hagane := issuer.New(d.App, issuer.Options{URL: ts.URL})
	if err := hagane.Init(ctx); err != nil {
		t.Fatal(err)
	}
	hagane.Register(mux)
	var cur *issuer.Issuer
	mux.HandleFunc("/oidc/", func(w http.ResponseWriter, r *http.Request) {
		m := http.NewServeMux()
		cur.RegisterAt(m, "/oidc")
		m.ServeHTTP(w, r)
	})
	check := func(what string) {
		t.Helper()
		var set jose.JSONWebKeySet
		getJSON(t, ts.URL+"/oidc/.well-known/jwks.json", &set)
		if len(set.Keys) == 0 {
			t.Fatalf("%s: no keys", what)
		}
		for _, k := range set.Keys {
			if _, ok := k.Key.(*rsa.PublicKey); !ok || k.Use != "sig" || k.Algorithm != "RS256" {
				t.Errorf("%s: key %s is %T, use %q, alg %q", what, k.KeyID, k.Key, k.Use, k.Algorithm)
			}
		}
		var hs jose.JSONWebKeySet
		getJSON(t, ts.URL+"/.well-known/jwks.json", &hs)
		for _, k := range hs.Keys {
			if k.Algorithm != "ES256" || len(set.Key(k.KeyID)) > 0 {
				t.Errorf("%s: Hagane's JWKS has %s (%s)", what, k.KeyID, k.Algorithm)
			}
		}
		tok, _, err := cur.Sign(ctx, issuer.Token{Subject: "repo:acme/widgets:ref:refs/heads/main", Audience: "sts.amazonaws.com",
			TTL: 10 * time.Minute, Claims: map[string]any{"repository": "acme/widgets"}})
		if err != nil {
			t.Fatal(err)
		}
		p, err := oidc.NewProvider(ctx, ts.URL+"/oidc")
		if err != nil {
			t.Fatalf("%s: discovery: %v", what, err)
		}
		idt, err := p.VerifierContext(ctx, &oidc.Config{ClientID: "sts.amazonaws.com", SupportedSigningAlgs: []string{"RS256"}}).Verify(ctx, tok)
		if err != nil {
			t.Fatalf("%s: verify: %v", what, err)
		}
		var cl struct {
			Repository string `json:"repository"`
		}
		if err := idt.Claims(&cl); err != nil || idt.Subject != "repo:acme/widgets:ref:refs/heads/main" || cl.Repository != "acme/widgets" ||
			idt.Issuer != ts.URL+"/oidc" {
			t.Fatalf("%s: token %+v %+v %v", what, idt, cl, err)
		}
	}

	// In the database, as 'actions' keys.
	cur = issuer.New(d.App, issuer.Options{URL: ts.URL + "/oidc", Alg: jose.RS256,
		Keys: issuer.NewDBKeysFor(d.App, nil, issuer.PurposeActions, jose.RS256)})
	if err := cur.Init(ctx); err != nil {
		t.Fatal(err)
	}
	check("database keys")
	if err := cur.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	check("database keys, rotated")
	var hk int
	_ = d.Super.QueryRow(ctx, `SELECT count(*) FROM signing_keys WHERE purpose = 'hagane' AND retired_at IS NULL`).Scan(&hk)
	if hk != 1 {
		t.Fatalf("rotating the Actions keys retired Hagane's: %d live", hk)
	}

	// In Transit, rsa-2048: the database keys are handed over.
	tr := secrets.NewTransit(bao(t), "", "", secrets.StaticToken("root")).RSASigner("hagane-actions-oidc")
	cur = issuer.New(d.App, issuer.Options{URL: ts.URL + "/oidc", Alg: jose.RS256,
		Keys: issuer.NewTransitKeysFor(tr, d.App, nil, issuer.PurposeActions, jose.RS256)})
	if err := cur.Init(ctx); err != nil {
		t.Fatal(err)
	}
	check("transit")
	var priv int
	_ = d.Super.QueryRow(ctx, `SELECT count(*) FROM signing_keys WHERE purpose = 'actions' AND private_key IS NOT NULL`).Scan(&priv)
	_ = d.Super.QueryRow(ctx, `SELECT count(*) FROM signing_keys WHERE purpose = 'hagane' AND private_key IS NOT NULL`).Scan(&hk)
	if priv != 0 || hk != 1 {
		t.Fatalf("after the handover: %d Actions and %d Hagane private keys in the database", priv, hk)
	}
	// An ES256 Transit key isn't an RS256 issuer's.
	es := secrets.NewTransit(bao(t), "", "", secrets.StaticToken("root")).Signer("")
	bad := issuer.New(d.App, issuer.Options{URL: ts.URL + "/oidc", Alg: jose.RS256,
		Keys: issuer.NewTransitKeysFor(es, d.App, nil, issuer.PurposeActions, jose.RS256)})
	if err := bad.Init(ctx); err == nil {
		t.Fatal("an RS256 issuer took an ecdsa key")
	}
}
