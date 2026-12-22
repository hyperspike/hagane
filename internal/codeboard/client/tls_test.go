package client

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// TestTransportWithCA: a server signed by a private CA is reached only
// with that CA's file; an unreadable or empty file is an error.
func TestTransportWithCA(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer srv.Close()
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o644); err != nil {
		t.Fatal(err)
	}
	get := func(rt http.RoundTripper) error {
		res, err := (&http.Client{Transport: rt}).Get(srv.URL)
		if err == nil {
			_ = res.Body.Close()
		}
		return err
	}
	def, err := TransportWithCA("")
	if err != nil || def != http.DefaultTransport {
		t.Fatalf("empty path: %v, %v", def, err)
	}
	if err := get(def); err == nil {
		t.Error("the default transport trusted the private CA")
	}
	rt, err := TransportWithCA(ca)
	if err != nil {
		t.Fatal(err)
	}
	if err := get(rt); err != nil {
		t.Errorf("with the CA file: %v", err)
	}
	if c := http.DefaultTransport.(*http.Transport).TLSClientConfig; c != nil && c.RootCAs != nil {
		t.Error("TransportWithCA changed http.DefaultTransport's roots")
	}
	if err := get(http.DefaultTransport); err == nil {
		t.Error("after TransportWithCA, the default transport trusts the private CA")
	}
	empty := filepath.Join(dir, "empty.crt")
	_ = os.WriteFile(empty, []byte("not a certificate"), 0o644)
	for _, p := range []string{filepath.Join(dir, "missing.crt"), empty} {
		if _, err := TransportWithCA(p); err == nil {
			t.Errorf("%s: no error", p)
		}
	}
}
