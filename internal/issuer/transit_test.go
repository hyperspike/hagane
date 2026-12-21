package issuer_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

// bao is an OpenBao dev server with Transit mounted (HAGANE_TEST_BAO_IMAGE
// overrides the image).
func bao(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("needs Docker")
	}
	image := "openbao/openbao:2.4.4"
	if v := os.Getenv("HAGANE_TEST_BAO_IMAGE"); v != "" {
		image = v
	}
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{Started: true,
		ContainerRequest: testcontainers.ContainerRequest{
			Image: image, Cmd: []string{"server", "-dev", "-dev-root-token-id=root", "-dev-listen-address=0.0.0.0:8200"},
			ExposedPorts: []string{"8200/tcp"},
			WaitingFor:   wait.ForHTTP("/v1/sys/health").WithPort("8200/tcp").WithStartupTimeout(time.Minute),
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ctr.Terminate(ctx) })
	host, _ := ctr.Host(ctx)
	port, _ := ctr.MappedPort(ctx, "8200/tcp")
	addr := "http://" + host + ":" + port.Port()
	b, _ := json.Marshal(map[string]any{"type": "transit"})
	req, _ := http.NewRequest("POST", addr+"/v1/sys/mounts/transit", bytes.NewReader(b))
	req.Header.Set("X-Vault-Token", "root")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode/100 != 2 {
		t.Fatalf("mount transit: %v %v", resp, err)
	}
	resp.Body.Close()
	return addr
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// TestTransitKeys: the issuer signs with OpenBao Transit, after taking over
// from keys in signing_keys without breaking their tokens.
func TestTransitKeys(t *testing.T) {
	addr := bao(t)
	d := pgtest.Shared(t).NewDB(t)
	c := &clock{t: time.Now()}
	mux := http.NewServeMux()
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	// What a verifier does, through the JWKS (no cache: it's read each time).
	verify := func(tok string) error {
		t.Helper()
		var set jose.JSONWebKeySet
		getJSON(t, ts.URL+"/.well-known/jwks.json", &set)
		p, err := jwt.ParseSigned(tok, []jose.SignatureAlgorithm{jose.ES256})
		if err != nil {
			return err
		}
		keys := set.Key(p.Headers[0].KeyID)
		if len(keys) == 0 {
			return errors.New("no such key")
		}
		var cl jwt.Claims
		if err := p.Claims(keys[0].Key, &cl); err != nil {
			return err
		}
		if cl.Issuer != ts.URL || cl.Subject != "u-1" {
			t.Errorf("claims %+v", cl)
		}
		return nil
	}
	var cur *issuer.Issuer
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		m := http.NewServeMux()
		cur.Register(m)
		m.ServeHTTP(w, r)
	})
	sign := func(is *issuer.Issuer) string {
		t.Helper()
		tok, _, err := is.Sign(ctx, issuer.Token{Subject: "u-1", Audience: "gitdb", TTL: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}

	// Before: the keys are in the database.
	cur = issuer.New(d.App, issuer.Options{URL: ts.URL, Now: c.now})
	if err := cur.Init(ctx); err != nil {
		t.Fatal(err)
	}
	old := sign(cur)

	// The server restarts on OpenBao.
	tr := secrets.NewTransit(addr, "", "", secrets.StaticToken("root")).Signer("")
	mk := func() *issuer.Issuer {
		is := issuer.New(d.App, issuer.Options{URL: ts.URL, Now: c.now, Keys: issuer.NewTransitKeys(tr, d.App, c.now)})
		if err := is.Init(ctx); err != nil {
			t.Fatal(err)
		}
		return is
	}
	cur = mk()
	var withPriv int
	_ = d.Super.QueryRow(ctx, `SELECT count(*) FROM signing_keys WHERE private_key IS NOT NULL`).Scan(&withPriv)
	if withPriv != 0 {
		t.Fatalf("%d private keys left in the database", withPriv)
	}
	v1 := sign(cur)
	if kidOf(t, v1) == kidOf(t, old) {
		t.Fatal("still signing with the database key")
	}
	for what, tok := range map[string]string{"the transit token": v1, "a token from before the handover": old} {
		if err := verify(tok); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	// Another replica's Init changes nothing.
	cur = mk()
	if kidOf(t, sign(cur)) != kidOf(t, v1) {
		t.Fatal("a second Init changed the signing key")
	}

	// Rotation, as with database keys: the one before stays published.
	if err := cur.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	v2 := sign(cur)
	if kidOf(t, v2) == kidOf(t, v1) {
		t.Fatal("rotation didn't change the signing key")
	}
	if err := verify(v1); err != nil {
		t.Errorf("the previous version: %v", err)
	}
	if err := cur.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := verify(v1); err == nil {
		t.Error("the version before last still verifies")
	}
	if err := verify(v2); err != nil {
		t.Errorf("the previous version: %v", err)
	}

	// Once tokens from before the handover have expired, its key is gone.
	if err := verify(old); err != nil {
		t.Errorf("the handed-over key, within 8h: %v", err)
	}
	c.add(issuer.MaxTTL + time.Minute)
	cur = mk()
	if err := verify(old); err == nil {
		t.Error("the handed-over key outlived its tokens")
	}
	if _, _, err := cur.Sign(ctx, issuer.Token{Subject: "u-1", Audience: "gitdb", TTL: 9 * time.Hour}); err == nil {
		t.Error("signed a token past MaxTTL")
	}

	// Back on the database (development): it makes a key of its own.
	cur = issuer.New(d.App, issuer.Options{URL: ts.URL, Now: c.now})
	if err := cur.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if err := verify(sign(cur)); err != nil {
		t.Errorf("back on the database: %v", err)
	}
}
