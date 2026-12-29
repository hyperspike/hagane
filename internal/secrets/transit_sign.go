package secrets

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// TransitSigner signs with a key in OpenBao's Transit engine: ecdsa-p256
// (ES256), ecdsa-p384 (ES384), or rsa-2048 with PKCS#1 v1.5 signatures
// (RS256). The private
// key never leaves OpenBao. Each version of the key is one signing key;
// rotating adds a version. The token needs create and read on the key,
// update on sign/<key>, and for Rotate update on keys/<key>/rotate.
type TransitSigner struct {
	t    *Transit
	key  string
	kind string
}

// Transit key types a TransitSigner signs with.
const (
	ECDSAP256 = "ecdsa-p256"
	ECDSAP384 = "ecdsa-p384"
	RSA2048   = "rsa-2048"
)

// Signer is an ecdsa-p256 TransitSigner on the same OpenBao, mount and
// token, with key (default hagane-issuer).
func (t *Transit) Signer(key string) *TransitSigner {
	if key == "" {
		key = "hagane-issuer"
	}
	return &TransitSigner{t: t, key: key, kind: ECDSAP256}
}

// P384Signer is an ecdsa-p384 TransitSigner with key, which must be named.
func (t *Transit) P384Signer(key string) *TransitSigner {
	return &TransitSigner{t: t, key: key, kind: ECDSAP384}
}

// RSASigner is an rsa-2048 TransitSigner with key, which must be named.
func (t *Transit) RSASigner(key string) *TransitSigner {
	return &TransitSigner{t: t, key: key, kind: RSA2048}
}

// Ref names the key, as transit:<mount>/<key>.
func (s *TransitSigner) Ref() string { return "transit:" + s.t.mount + "/" + s.key }

// SigningKey is one version of the key.
type SigningKey struct {
	Version int
	Public  crypto.PublicKey // *ecdsa.PublicKey or *rsa.PublicKey
	Created time.Time
}

// Ensure creates the key if it is missing, and checks its type.
func (s *TransitSigner) Ensure(ctx context.Context) error {
	var out struct {
		Data struct {
			Type string `json:"type"`
		} `json:"data"`
	}
	err := s.t.call(ctx, http.MethodGet, "keys/"+s.key, nil, &out)
	if errors.Is(err, ErrNotFound) {
		return s.t.call(ctx, http.MethodPost, "keys/"+s.key, map[string]any{"type": s.kind}, nil)
	}
	if err != nil {
		return err
	}
	if out.Data.Type != s.kind {
		return fmt.Errorf("secrets: transit key %s is %s, not %s", s.key, out.Data.Type, s.kind)
	}
	return nil
}

// Keys are the key's versions, newest first.
func (s *TransitSigner) Keys(ctx context.Context) ([]SigningKey, error) {
	var out struct {
		Data struct {
			Type string `json:"type"`
			Keys map[string]struct {
				PublicKey    string    `json:"public_key"`
				CreationTime time.Time `json:"creation_time"`
			} `json:"keys"`
		} `json:"data"`
	}
	if err := s.t.call(ctx, http.MethodGet, "keys/"+s.key, nil, &out); err != nil {
		return nil, err
	}
	if out.Data.Type != s.kind {
		return nil, fmt.Errorf("secrets: transit key %s is %s, not %s", s.key, out.Data.Type, s.kind)
	}
	keys := make([]SigningKey, 0, len(out.Data.Keys))
	for v, k := range out.Data.Keys {
		n, err := strconv.Atoi(v)
		if err != nil {
			return nil, fmt.Errorf("secrets: transit key version %q", v)
		}
		b, _ := pem.Decode([]byte(k.PublicKey))
		if b == nil {
			return nil, fmt.Errorf("secrets: transit key %s v%d has no public key", s.key, n)
		}
		pub, err := x509.ParsePKIXPublicKey(b.Bytes)
		if err != nil {
			return nil, err
		}
		switch k := pub.(type) {
		case *ecdsa.PublicKey:
			if (s.kind != ECDSAP256 || k.Curve != elliptic.P256()) && (s.kind != ECDSAP384 || k.Curve != elliptic.P384()) {
				return nil, fmt.Errorf("secrets: transit key %s v%d isn't %s", s.key, n, s.kind)
			}
		case *rsa.PublicKey:
			if s.kind != RSA2048 || k.N.BitLen() != 2048 {
				return nil, fmt.Errorf("secrets: transit key %s v%d isn't ECDSA or RSA-2048", s.key, n)
			}
		default:
			return nil, fmt.Errorf("secrets: transit key %s v%d is %T", s.key, n, pub)
		}
		keys = append(keys, SigningKey{Version: n, Public: pub, Created: k.CreationTime})
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Version > keys[j].Version })
	return keys, nil
}

// Sign signs input (SHA-256, by Transit; SHA-384 for ES384) with version
// of the key, and returns the signature as JWS wants it: r || s (64 bytes)
// for ES256, (96 bytes) for ES384, the PKCS#1 v1.5 signature (256 bytes)
// for RS256.
func (s *TransitSigner) Sign(ctx context.Context, version int, input []byte) ([]byte, error) {
	var out struct {
		Data struct {
			Signature string `json:"signature"`
		} `json:"data"`
	}
	req := map[string]any{"input": base64.StdEncoding.EncodeToString(input), "key_version": version,
		"hash_algorithm": "sha2-256", "marshaling_algorithm": "jws"}
	size := 64
	switch s.kind {
	case RSA2048:
		req["signature_algorithm"], size = "pkcs1v15", 256
	case ECDSAP384:
		req["hash_algorithm"], size = "sha2-384", 96
	}
	if err := s.t.call(ctx, http.MethodPost, "sign/"+s.key, req, &out); err != nil {
		return nil, err
	}
	want := "vault:v" + strconv.Itoa(version) + ":"
	sig, ok := strings.CutPrefix(out.Data.Signature, want)
	if !ok {
		return nil, fmt.Errorf("secrets: transit signed with another version than v%d", version)
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(sig, "="))
	if err != nil || len(raw) != size {
		return nil, errors.New("secrets: transit answered a malformed signature")
	}
	return raw, nil
}

// Rotate adds a version of the key, which then signs.
func (s *TransitSigner) Rotate(ctx context.Context) error {
	return s.t.call(ctx, http.MethodPost, "keys/"+s.key+"/rotate", map[string]any{}, nil)
}
