package secrets_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/hyperspike/hagane/internal/secrets"
)

var ctx = context.Background()

// conformance is what every Sealer must do.
func conformance(t *testing.T, s secrets.Sealer) {
	t.Helper()
	aad := secrets.AAD("identity_providers", "client_secret", "row-1")
	v, err := s.Seal(ctx, "s3cret", aad)
	if err != nil {
		t.Fatal(err)
	}
	if !secrets.Sealed(v) || strings.Contains(v, "s3cret") || !strings.HasPrefix(v, secrets.Prefix+s.Name()+":") {
		t.Fatalf("sealed %q", v)
	}
	if again, _ := s.Seal(ctx, "s3cret", aad); again == v {
		t.Fatal("sealing twice gives the same value")
	}
	if got, err := s.Open(ctx, v, aad); err != nil || got != "s3cret" {
		t.Fatalf("open: %q %v", got, err)
	}
	// Bound to its row: copied to another, it doesn't open.
	if _, err := s.Open(ctx, v, secrets.AAD("identity_providers", "client_secret", "row-2")); err == nil {
		t.Fatal("opened under another row's aad")
	}
	if got, err := s.Open(ctx, "legacy plaintext", aad); err != nil || got != "legacy plaintext" {
		t.Fatalf("legacy: %q %v", got, err)
	}
	if _, err := s.Open(ctx, secrets.Prefix+"elsewhere:x", aad); err == nil {
		t.Fatal("opened another backend's value")
	}
}

func TestKeyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	if err := secrets.GenerateKeyFile(path); err != nil {
		t.Fatal(err)
	}
	if err := secrets.GenerateKeyFile(path); err == nil {
		t.Fatal("overwrote a key file")
	}
	k, err := secrets.LoadKeyFile(path)
	if err != nil {
		t.Fatal(err)
	}
	conformance(t, k)
	v, _ := k.Seal(ctx, "x", "a")
	if _, err := secrets.RandomKey().Open(ctx, v, "a"); err == nil {
		t.Fatal("another key opened it")
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := secrets.LoadKeyFile(path); err == nil {
		t.Fatal("loaded a world-readable key file")
	}
}

func TestNone(t *testing.T) {
	if _, err := (secrets.None{}).Seal(ctx, "x", "a"); err != secrets.ErrNoStore {
		t.Fatalf("seal: %v", err)
	}
	if v, err := (secrets.None{}).Open(ctx, "plain", "a"); err != nil || v != "plain" {
		t.Fatalf("legacy: %q %v", v, err)
	}
	v, _ := secrets.RandomKey().Seal(ctx, "x", "a")
	if _, err := (secrets.None{}).Open(ctx, v, "a"); err == nil {
		t.Fatal("opened a sealed value with no store")
	}
}

// TestTransit runs against an OpenBao dev server (HAGANE_TEST_BAO_IMAGE
// overrides the image).
func TestTransit(t *testing.T) {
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
	bao := func(method, path string, body any) {
		t.Helper()
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, addr+"/v1/"+path, bytes.NewReader(b))
		req.Header.Set("X-Vault-Token", "root")
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode/100 != 2 {
			t.Fatalf("%s %s: %v %v", method, path, resp, err)
		}
		resp.Body.Close()
	}
	bao("POST", "sys/mounts/transit", map[string]any{"type": "transit"})

	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("root\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tr := secrets.NewTransit(addr, "", "", secrets.FileToken(tokenFile))
	if err := tr.Check(ctx); err != nil {
		t.Fatal(err)
	}
	conformance(t, tr)

	// After rotation, old values still open and new ones use the new version.
	v, _ := tr.Seal(ctx, "before", "a")
	bao("POST", "transit/keys/hagane-secrets/rotate", map[string]any{})
	if got, err := tr.Open(ctx, v, "a"); err != nil || got != "before" {
		t.Fatalf("after rotation: %q %v", got, err)
	}
	if w, _ := tr.Seal(ctx, "after", "a"); !strings.Contains(w, ":vault:v2:") {
		t.Fatalf("new value %q", w)
	}
	// A value sealed under another key isn't sent to this one.
	other := secrets.NewTransit(addr, "", "other", secrets.StaticToken("root"))
	if _, err := other.Open(ctx, v, "a"); err == nil {
		t.Fatal("another transit key opened it")
	}
	// A bad token is an error, not an empty secret.
	if _, err := secrets.NewTransit(addr, "", "", secrets.StaticToken("nope")).Seal(ctx, "x", "a"); err == nil {
		t.Fatal("sealed with a bad token")
	}
}
