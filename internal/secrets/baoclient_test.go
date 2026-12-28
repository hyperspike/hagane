package secrets

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestBaoClient: with a CA file, Bao's private certificate is trusted;
// without one, the system roots are used; a bad file is refused.
func TestBaoClient(t *testing.T) {
	t.Parallel()
	bao := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer bao.Close()
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: bao.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := baoClient(5*time.Second, ca)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Get(bao.URL + "/v1/sys/health")
	if err != nil {
		t.Fatalf("with the CA: %v", err)
	}
	_ = resp.Body.Close()

	plain, err := baoClient(5*time.Second, "")
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := plain.Get(bao.URL); err == nil {
		_ = resp.Body.Close()
		t.Fatal("without a CA file, the test certificate was trusted")
	}
	bad := filepath.Join(dir, "bad.pem")
	if err := os.WriteFile(bad, []byte("nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := baoClient(time.Second, bad); err == nil {
		t.Fatal("a file without certificates was accepted")
	}
}
