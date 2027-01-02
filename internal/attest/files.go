package attest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"time"
)

// Keys (docs/design/attestations.md §2): what needs no database. The
// keyring itself, which keeps keys in attestation_keys, is attestkey's.

// ErrNoKey is signing with no key: a file wasn't given, and the secret
// store can't seal one.
var ErrNoKey = errors.New("attest: no signing key (set HAGANE_ATTEST_KEY, or configure a secret store)")

// PublishedKey is a published key.
type PublishedKey struct {
	ID        string
	Key       *ecdsa.PublicKey
	Source    string
	CreatedAt time.Time
	RetiredAt time.Time // zero while it signs, or may
}

// PEM is the key's.
func (k PublishedKey) PEM() string {
	b, _ := PublicPEM(k.Key)
	return string(b)
}

// ByID is keys by their ids, for Verify.
func ByID(keys []PublishedKey) map[string]*ecdsa.PublicKey {
	m := make(map[string]*ecdsa.PublicKey, len(keys))
	for _, k := range keys {
		m[k.ID] = k.Key
	}
	return m
}

// ParsePublicPEMs reads one or more PEM PUBLIC KEY blocks, as
// /.well-known/hagane/attestation-keys.pem serves them or cosign's .pub
// holds one, each named by its KeyID.
func ParsePublicPEMs(b []byte) ([]PublishedKey, error) {
	var out []PublishedKey
	for {
		var blk *pem.Block
		blk, b = pem.Decode(b)
		if blk == nil {
			break
		}
		if blk.Type != "PUBLIC KEY" {
			continue
		}
		pub, err := x509.ParsePKIXPublicKey(blk.Bytes)
		if err != nil {
			return nil, err
		}
		ec, ok := pub.(*ecdsa.PublicKey)
		if !ok || ec.Curve != elliptic.P256() {
			return nil, errors.New("attest: a key isn't ECDSA P-256")
		}
		id, err := KeyID(ec)
		if err != nil {
			return nil, err
		}
		out = append(out, PublishedKey{ID: id, Key: ec})
	}
	if len(out) == 0 {
		return nil, errors.New("attest: no PEM public key")
	}
	return out, nil
}

// GenerateFile writes a new private key to path (PKCS #8 PEM, mode
// 0600), for HAGANE_ATTEST_KEY. It doesn't overwrite one.
func GenerateFile(path string) (*ecdsa.PrivateKey, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- the key file the operator names on the command line, created 0600
	if err != nil {
		return nil, err
	}
	if err := pem.Encode(f, &pem.Block{Type: "PRIVATE KEY", Bytes: der}); err != nil {
		_ = f.Close()
		return nil, err
	}
	return priv, f.Close()
}

// LoadFile reads HAGANE_ATTEST_KEY's file: a PKCS #8 (or SEC 1) PEM
// ECDSA P-256 private key.
func LoadFile(path string) (*ecdsa.PrivateKey, error) {
	b, err := os.ReadFile(path) // #nosec G304 -- the operator's HAGANE_ATTEST_KEY file
	if err != nil {
		return nil, err
	}
	blk, _ := pem.Decode(b)
	if blk == nil {
		return nil, fmt.Errorf("attest: %s has no PEM block", path)
	}
	var key any
	switch blk.Type {
	case "PRIVATE KEY":
		key, err = x509.ParsePKCS8PrivateKey(blk.Bytes)
	case "EC PRIVATE KEY":
		key, err = x509.ParseECPrivateKey(blk.Bytes)
	default:
		return nil, fmt.Errorf("attest: %s holds a %s, not a private key", path, blk.Type)
	}
	if err != nil {
		return nil, err
	}
	ec, ok := key.(*ecdsa.PrivateKey)
	if !ok || ec.Curve != elliptic.P256() {
		return nil, fmt.Errorf("attest: %s isn't an ECDSA P-256 key", path)
	}
	return ec, nil
}
