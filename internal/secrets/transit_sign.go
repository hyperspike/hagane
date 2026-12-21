package secrets

import (
	"context"
	"crypto/ecdsa"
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

// TransitSigner signs with an ecdsa-p256 key in OpenBao's Transit engine:
// the private key never leaves OpenBao. Each version of the key is one
// signing key; rotating adds a version. The token needs create and read
// on the key, update on sign/<key>, and for Rotate update on
// keys/<key>/rotate.
type TransitSigner struct {
	t   *Transit
	key string
}

// Signer is a TransitSigner on the same OpenBao, mount and token, with key
// (default hagane-issuer).
func (t *Transit) Signer(key string) *TransitSigner {
	if key == "" {
		key = "hagane-issuer"
	}
	return &TransitSigner{t: t, key: key}
}

// Ref names the key, as transit:<mount>/<key>.
func (s *TransitSigner) Ref() string { return "transit:" + s.t.mount + "/" + s.key }

// SigningKey is one version of the key.
type SigningKey struct {
	Version int
	Public  *ecdsa.PublicKey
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
	if errors.Is(err, errNotFound) {
		return s.t.call(ctx, http.MethodPost, "keys/"+s.key, map[string]any{"type": "ecdsa-p256"}, nil)
	}
	if err != nil {
		return err
	}
	if out.Data.Type != "ecdsa-p256" {
		return fmt.Errorf("secrets: transit key %s is %s, not ecdsa-p256", s.key, out.Data.Type)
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
	if out.Data.Type != "ecdsa-p256" {
		return nil, fmt.Errorf("secrets: transit key %s is %s, not ecdsa-p256", s.key, out.Data.Type)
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
		ec, ok := pub.(*ecdsa.PublicKey)
		if !ok {
			return nil, fmt.Errorf("secrets: transit key %s v%d isn't ECDSA", s.key, n)
		}
		keys = append(keys, SigningKey{Version: n, Public: ec, Created: k.CreationTime})
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Version > keys[j].Version })
	return keys, nil
}

// Sign signs input (SHA-256, by Transit) with version of the key, and
// returns the signature as JWS wants it: r || s, 64 bytes.
func (s *TransitSigner) Sign(ctx context.Context, version int, input []byte) ([]byte, error) {
	var out struct {
		Data struct {
			Signature string `json:"signature"`
		} `json:"data"`
	}
	if err := s.t.call(ctx, http.MethodPost, "sign/"+s.key, map[string]any{
		"input": base64.StdEncoding.EncodeToString(input), "key_version": version,
		"hash_algorithm": "sha2-256", "marshaling_algorithm": "jws",
	}, &out); err != nil {
		return nil, err
	}
	want := "vault:v" + strconv.Itoa(version) + ":"
	sig, ok := strings.CutPrefix(out.Data.Signature, want)
	if !ok {
		return nil, fmt.Errorf("secrets: transit signed with another version than v%d", version)
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(sig, "="))
	if err != nil || len(raw) != 64 {
		return nil, errors.New("secrets: transit answered a malformed signature")
	}
	return raw, nil
}

// Rotate adds a version of the key, which then signs.
func (s *TransitSigner) Rotate(ctx context.Context) error {
	return s.t.call(ctx, http.MethodPost, "keys/"+s.key+"/rotate", map[string]any{}, nil)
}
