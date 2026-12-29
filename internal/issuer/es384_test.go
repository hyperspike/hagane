package issuer_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"testing"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

// checkES384 signs a SET with is and verifies it with is's JWKS: the key
// is P-384 and says ES384, and the signature verifies as ES384 only.
func checkES384(t *testing.T, what string, is *issuer.Issuer) string {
	t.Helper()
	set, err := is.SignSET(ctx, map[string]any{"iss": "https://h.example", "jti": "j1", "events": map[string]any{}})
	if err != nil {
		t.Fatalf("%s: sign: %v", what, err)
	}
	if _, err := jwt.ParseSigned(set, []jose.SignatureAlgorithm{jose.ES256}); err == nil {
		t.Fatalf("%s: an ES384 SET parsed as ES256", what)
	}
	p, err := jwt.ParseSigned(set, []jose.SignatureAlgorithm{jose.ES384})
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	jwks, err := is.JWKS(ctx)
	if err != nil {
		t.Fatal(err)
	}
	keys := jwks.Key(p.Headers[0].KeyID)
	if len(keys) != 1 || keys[0].Algorithm != "ES384" {
		t.Fatalf("%s: kid %s in %+v", what, p.Headers[0].KeyID, jwks)
	}
	if k, ok := keys[0].Key.(*ecdsa.PublicKey); !ok || k.Curve != elliptic.P384() {
		t.Fatalf("%s: the key is %T", what, keys[0].Key)
	}
	var c map[string]any
	if err := p.Claims(keys[0].Key, &c); err != nil || c["jti"] != "j1" {
		t.Fatalf("%s: claims %v %v", what, c, err)
	}
	return p.Headers[0].KeyID
}

// TestES384: the SSF transmitter's second key, in the database and in
// Transit (ecdsa-p384), apart from the ES256 one.
func TestES384(t *testing.T) {
	t.Parallel()
	d := pgtest.Shared(t).NewDB(t)
	es256 := issuer.New(d.App, issuer.Options{Keys: issuer.NewDBKeysFor(d.App, nil, issuer.PurposeSSF, jose.ES256)})
	if err := es256.Init(ctx); err != nil {
		t.Fatal(err)
	}
	db384 := issuer.New(d.App, issuer.Options{Keys: issuer.NewDBKeysFor(d.App, nil, issuer.PurposeSSFES384, jose.ES384), Alg: jose.ES384})
	if err := db384.Init(ctx); err != nil {
		t.Fatal(err)
	}
	first := checkES384(t, "database", db384)
	if err := db384.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	if checkES384(t, "database, rotated", db384) == first {
		t.Fatal("rotation didn't change the key")
	}
	// The two purposes keep their own keys.
	set, err := es256.JWKS(ctx)
	if err != nil || len(set.Keys) != 1 || set.Keys[0].Algorithm != "ES256" {
		t.Fatalf("es256 %+v %v", set, err)
	}

	addr := bao(t)
	tr := secrets.NewTransit(addr, "", "", secrets.StaticToken("root"))
	bao384 := issuer.New(d.App, issuer.Options{Keys: issuer.NewTransitKeysFor(tr.P384Signer("hagane-ssf-es384"), d.App, nil,
		issuer.PurposeSSFES384, jose.ES384), Alg: jose.ES384})
	if err := bao384.Init(ctx); err != nil {
		t.Fatal(err)
	}
	v1 := checkES384(t, "transit", bao384)
	if err := bao384.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	if checkES384(t, "transit, rotated", bao384) == v1 {
		t.Fatal("rotation didn't change the transit key")
	}
	// A P-256 key of that name isn't taken for one.
	if err := tr.Signer("hagane-ssf-es384").Ensure(ctx); err == nil {
		t.Fatal("an ecdsa-p384 key passed as ecdsa-p256")
	}
}
