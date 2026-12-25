package wag

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"strings"
	"testing"

	"github.com/go-jose/go-jose/v4"
)

func set(t *testing.T, keys ...jose.JSONWebKey) []byte {
	t.Helper()
	b, err := json.Marshal(jose.JSONWebKeySet{Keys: keys})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseKeys(t *testing.T) {
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	small, _ := rsa.GenerateKey(rand.Reader, 1024)
	big, _ := rsa.GenerateKey(rand.Reader, 2048)

	ks, err := ParseKeys(set(t, jose.JSONWebKey{Key: &ec.PublicKey, KeyID: "a", Algorithm: "ES256"},
		jose.JSONWebKey{Key: &p384.PublicKey, KeyID: "b"}, jose.JSONWebKey{Key: &big.PublicKey, KeyID: "c", Algorithm: "RS256"},
		jose.JSONWebKey{Key: &ec.PublicKey, KeyID: "enc", Use: "enc"}))
	if err != nil || len(ks.Keys) != 3 {
		t.Fatalf("keys %v %v", ks.Keys, err)
	}
	for name, tc := range map[string]struct {
		k    jose.JSONWebKey
		want string
	}{
		"private":       {jose.JSONWebKey{Key: ec, KeyID: "p", Algorithm: "ES256"}, "private"},
		"no kid":        {jose.JSONWebKey{Key: &ec.PublicKey, Algorithm: "ES256"}, "no kid"},
		"weak RSA":      {jose.JSONWebKey{Key: &small.PublicKey, KeyID: "w"}, "unsupported"},
		"HMAC":          {jose.JSONWebKey{Key: []byte("0123456789abcdef0123456789abcdef"), KeyID: "h", Algorithm: "HS256"}, ""},
		"alg for curve": {jose.JSONWebKey{Key: &p384.PublicKey, KeyID: "x", Algorithm: "ES256"}, "alg"},
		"PS256":         {jose.JSONWebKey{Key: &big.PublicKey, KeyID: "ps", Algorithm: "PS256"}, "alg"},
	} {
		_, err := ParseKeys(set(t, tc.k))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := ParseKeys([]byte(`{"keys":[]}`)); err == nil {
		t.Error("no keys")
	}
}
