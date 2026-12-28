package gitdb

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// TestTLSConfig: a CA file trusts the router's certificate it holds; a
// file without certificates, or no file, is refused.
func TestTLSConfig(t *testing.T) {
	t.Parallel()
	router := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer router.Close()

	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: router.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	tc, err := TLSConfig(ca)
	if err != nil {
		t.Fatal(err)
	}
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: tc}}
	resp, err := c.Get(router.URL)
	if err != nil {
		t.Fatalf("router: %v", err)
	}
	_ = resp.Body.Close()

	empty := filepath.Join(dir, "empty.pem")
	if err := os.WriteFile(empty, []byte("not a certificate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := TLSConfig(empty); err == nil {
		t.Fatal("a file without certificates was accepted")
	}
	if _, err := TLSConfig(filepath.Join(dir, "missing.pem")); err == nil {
		t.Fatal("a missing file was accepted")
	}
}
