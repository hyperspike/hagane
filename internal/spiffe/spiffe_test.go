package spiffe

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"testing"

	"github.com/go-jose/go-jose/v4"
)

func TestTrustDomain(t *testing.T) {
	for id, want := range map[string]string{
		"spiffe://acme.example/ci":         "acme.example",
		"spiffe://acme.example/ns/prod/sa": "acme.example",
		"spiffe://ACME.example/ci":         "",
		"spiffe://acme.example":            "",
		"spiffe://acme.example/":           "",
		"spiffe://acme.example:443/ci":     "",
		"spiffe://user@acme.example/ci":    "",
		"spiffe://acme.example/ci?x=1":     "",
		"spiffe://acme.example/a//b":       "",
		"spiffe://acme.example/a/../b":     "",
		"https://acme.example/ci":          "",
	} {
		got, err := TrustDomain(id)
		if got != want || (want == "") != (err != nil) {
			t.Errorf("%s: %q %v", id, got, err)
		}
	}
}

func TestParseBundle(t *testing.T) {
	strong, _ := rsa.GenerateKey(rand.Reader, 2048)
	weak, _ := rsa.GenerateKey(rand.Reader, 1024)
	set := func(keys ...jose.JSONWebKey) []byte {
		b, _ := json.Marshal(jose.JSONWebKeySet{Keys: keys})
		return b
	}
	b, err := ParseBundle(set(jose.JSONWebKey{Key: &strong.PublicKey, KeyID: "a", Use: "jwt-svid"},
		jose.JSONWebKey{Key: &strong.PublicKey, KeyID: "x", Use: "x509-svid"}))
	if err != nil || len(b.Keys.Keys) != 1 || b.Keys.Keys[0].KeyID != "a" {
		t.Fatalf("bundle %+v %v", b, err)
	}
	for what, raw := range map[string][]byte{
		"a weak key":    set(jose.JSONWebKey{Key: &weak.PublicKey, KeyID: "w"}),
		"a private key": set(jose.JSONWebKey{Key: strong, KeyID: "p"}),
		"no kid":        set(jose.JSONWebKey{Key: &strong.PublicKey}),
		"x509 only":     set(jose.JSONWebKey{Key: &strong.PublicKey, KeyID: "x", Use: "x509-svid"}),
		"not JSON":      []byte("{"),
	} {
		if _, err := ParseBundle(raw); err == nil {
			t.Errorf("%s: accepted", what)
		}
	}
}
