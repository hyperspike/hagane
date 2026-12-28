package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeCert writes a self-signed certificate for 127.0.0.1 and its key,
// returning the certificate.
func writeCert(t *testing.T, certFile, keyFile string, serial int64) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "hagane-authz"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

// TestServeTLSHandler: the in-cluster issuer listener speaks TLS 1.3 only,
// with a certificate read for each connection, so cert-manager's renewal
// needs no restart; it stops with its context.
func TestServeTLSHandler(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	first := writeCert(t, certFile, keyFile, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"keys":[]}`) })
	if err := serveTLSHandler(ctx, addr, certFile, keyFile, h); err != nil {
		t.Fatal(err)
	}
	get := func(ca *x509.Certificate, maxVersion uint16) (string, error) {
		pool := x509.NewCertPool()
		pool.AddCert(ca)
		c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool, MaxVersion: maxVersion}}}
		resp, err := c.Get("https://" + addr + "/.well-known/jwks.json")
		if err != nil {
			return "", err
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		return string(b), err
	}
	if body, err := get(first, 0); err != nil || body != `{"keys":[]}` {
		t.Fatalf("GET: %q %v", body, err)
	}
	if _, err := get(first, tls.VersionTLS12); err == nil {
		t.Fatal("a TLS 1.2 client was served")
	}
	if _, err := http.Get("http://" + addr + "/.well-known/jwks.json"); err == nil {
		resp, _ := http.Get("http://" + addr + "/.well-known/jwks.json")
		if resp != nil && resp.StatusCode == http.StatusOK {
			t.Fatal("served in the clear")
		}
	}
	renewed := writeCert(t, certFile, keyFile, 2)
	if body, err := get(renewed, 0); err != nil || body != `{"keys":[]}` {
		t.Fatalf("after renewal: %q %v", body, err)
	}
	if _, err := get(first, 0); err == nil {
		t.Fatal("the old certificate is still served")
	}
	cancel()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := get(renewed, 0); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("still serving after its context ended")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestServeIssuerTLSConfig: unset serves nothing; set without a
// certificate is refused at start, not at the first fetch.
func TestServeIssuerTLSConfig(t *testing.T) {
	t.Setenv("HAGANE_ISSUER_LISTEN", "")
	if err := serveIssuerTLS(context.Background(), nil); err != nil {
		t.Fatalf("unset: %v", err)
	}
	t.Setenv("HAGANE_ISSUER_LISTEN", freeAddr(t))
	for _, k := range []string{"HAGANE_ISSUER_TLS_CERT", "HAGANE_ISSUER_TLS_KEY", "HAGANE_AUTHZ_TLS_CERT", "HAGANE_AUTHZ_TLS_KEY"} {
		t.Setenv(k, "")
	}
	if err := serveTLSHandler(context.Background(), os.Getenv("HAGANE_ISSUER_LISTEN"), "", "", http.NotFoundHandler()); err == nil ||
		!strings.Contains(err.Error(), "needs a certificate") {
		t.Fatalf("no certificate: %v", err)
	}
	if err := serveTLSHandler(context.Background(), os.Getenv("HAGANE_ISSUER_LISTEN"), "/nonexistent/tls.crt", "/nonexistent/tls.key",
		http.NotFoundHandler()); err == nil {
		t.Fatal("a missing certificate was accepted")
	}
}
