package issuer_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Close()
	os.Exit(code)
}

var ctx = context.Background()

func TestSignAndRotate(t *testing.T) {
	d := pgtest.Shared(t).NewDB(t)
	mux := http.NewServeMux()
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	is := issuer.New(d.App, issuer.Options{URL: ts.URL})
	if err := is.Init(ctx); err != nil {
		t.Fatal(err)
	}
	is.Register(mux)

	var disc struct {
		Issuer  string `json:"issuer"`
		JWKSURI string `json:"jwks_uri"`
	}
	getJSON(t, ts.URL+"/.well-known/openid-configuration", &disc)
	if disc.Issuer != ts.URL || disc.JWKSURI != ts.URL+"/.well-known/jwks.json" {
		t.Fatalf("discovery: %+v", disc)
	}
	verify := func(tok string) error {
		var set jose.JSONWebKeySet
		getJSON(t, disc.JWKSURI, &set)
		parsed, err := jwt.ParseSigned(tok, []jose.SignatureAlgorithm{jose.ES256})
		if err != nil {
			return err
		}
		keys := set.Key(parsed.Headers[0].KeyID)
		if len(keys) == 0 {
			return errors.New("no such key")
		}
		var c jwt.Claims
		var extra map[string]any
		if err := parsed.Claims(keys[0].Key, &c, &extra); err != nil {
			return err
		}
		if c.Issuer != ts.URL || c.Subject != "u-1" || !c.Audience.Contains("gitdb") || extra["preferred_username"] != "alice" {
			t.Errorf("claims %+v %v", c, extra)
		}
		return c.ValidateWithLeeway(jwt.Expected{Time: time.Now()}, 0)
	}
	sign := func() string {
		tok, exp, err := is.Sign(ctx, issuer.Token{Subject: "u-1", Audience: "gitdb", TTL: time.Hour,
			Claims: map[string]any{"preferred_username": "alice"}})
		if err != nil || time.Until(exp) < 59*time.Minute {
			t.Fatalf("sign: %v %v", exp, err)
		}
		return tok
	}

	first := sign()
	if err := verify(first); err != nil {
		t.Fatalf("verify: %v", err)
	}
	// Init again (another replica) makes no second key.
	if err := is.Init(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = d.Super.QueryRow(ctx, `SELECT count(*) FROM signing_keys`).Scan(&n)
	if n != 1 {
		t.Errorf("%d keys after a second Init", n)
	}
	// One rotation: new tokens use the new key, and the first still verifies.
	if err := is.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	second := sign()
	if kidOf(t, first) == kidOf(t, second) {
		t.Error("rotation didn't change the signing key")
	}
	if err := verify(first); err != nil {
		t.Errorf("a token from before the rotation: %v", err)
	}
	// A second rotation retires the first key.
	if err := is.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := verify(first); err == nil {
		t.Error("a retired key still verifies")
	}
	if err := verify(second); err != nil {
		t.Errorf("the previous key: %v", err)
	}
	// RetireAll, after a restore: nothing signed before it verifies, and
	// what's signed after does.
	third := sign()
	if err := is.RetireAll(ctx); err != nil {
		t.Fatal(err)
	}
	for name, tok := range map[string]string{"second": second, "third": third} {
		if err := verify(tok); err == nil {
			t.Errorf("the %s token verifies after RetireAll", name)
		}
	}
	fourth := sign()
	if err := verify(fourth); err != nil {
		t.Errorf("a token signed after RetireAll: %v", err)
	}
	if kidOf(t, fourth) == kidOf(t, third) {
		t.Error("RetireAll kept the signing key")
	}
	// Another replica loads the same keys.
	other := issuer.New(d.App, issuer.Options{URL: ts.URL})
	if err := other.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if err := other.RetireAll(ctx); err != nil {
		t.Fatal(err)
	}
	if err := is.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
}

func kidOf(t *testing.T, tok string) string {
	p, err := jwt.ParseSigned(tok, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		t.Fatal(err)
	}
	return p.Headers[0].KeyID
}

func getJSON(t *testing.T, url string, v any) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		t.Fatal(err)
	}
}

// TestTypes: a token of another type, such as an OpenID Connect ID token
// for an OAuth app, never passes Verify, whatever its audience; and
// discovery's extra fields never replace the issuer or its keys.
func TestTypes(t *testing.T) {
	t.Parallel()
	d := pgtest.Shared(t).NewDB(t)
	mux := http.NewServeMux()
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	is := issuer.New(d.App, issuer.Options{URL: ts.URL, Discovery: map[string]any{"issuer": "https://evil.example",
		"jwks_uri": "https://evil.example/jwks", "userinfo_endpoint": ts.URL + "/userinfo"}})
	if err := is.Init(ctx); err != nil {
		t.Fatal(err)
	}
	is.Register(mux)
	var disc map[string]any
	getJSON(t, ts.URL+"/.well-known/openid-configuration", &disc)
	if disc["issuer"] != ts.URL || disc["jwks_uri"] != ts.URL+"/.well-known/jwks.json" || disc["userinfo_endpoint"] != ts.URL+"/userinfo" {
		t.Fatalf("discovery: %v", disc)
	}

	jwtTok, _, err := is.Sign(ctx, issuer.Token{Subject: "s", Audience: "gitdb", TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := is.Verify(ctx, jwtTok, "gitdb", nil); err != nil {
		t.Fatalf("a JWT: %v", err)
	}
	idt, _, err := is.Sign(ctx, issuer.Token{Subject: "s", Audience: "gitdb", TTL: time.Minute, Type: issuer.IDTokenType})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := jwt.ParseSigned(idt, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		t.Fatal(err)
	}
	if typ := parsed.Headers[0].ExtraHeaders[jose.HeaderType]; typ != issuer.IDTokenType {
		t.Fatalf("typ %v", typ)
	}
	if _, err := is.Verify(ctx, idt, "gitdb", nil); err == nil {
		t.Fatal("an ID token passed Verify")
	}
}
