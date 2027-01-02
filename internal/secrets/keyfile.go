package secrets

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
)

// KeyFile seals with AES-256-GCM under a local key: for development and
// tests, where there is no OpenBao. The key's id (a hash prefix) is in
// each sealed value, so a value sealed under another key is refused
// rather than misread.
type KeyFile struct {
	id   string
	aead cipher.AEAD
}

// NewKey is a KeyFile on key, 32 bytes.
func NewKey(key []byte) (*KeyFile, error) {
	if len(key) != 32 {
		return nil, errors.New("secrets: a key is 32 bytes")
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(b)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(key)
	return &KeyFile{id: hex.EncodeToString(sum[:4]), aead: aead}, nil
}

// RandomKey is a KeyFile on a new random key, gone when the process ends.
func RandomKey() *KeyFile {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		panic(err)
	}
	f, _ := NewKey(k)
	return f
}

// LoadKeyFile reads a key file: the key, base64, on one line.
func LoadKeyFile(path string) (*KeyFile, error) {
	fi, err := os.Stat(path) // #nosec G703 -- the operator's key file setting
	if err != nil {
		return nil, err
	}
	// Group read is allowed: Kubernetes gives a Secret volume's files to
	// the pod's fsGroup and adds group read, so a 0400 Secret mounts as
	// 0440. Group write and anything for others are refused.
	if fi.Mode().Perm()&0o037 != 0 {
		return nil, fmt.Errorf("%s is writable by its group or open to others (chmod 600, or 440 for a Kubernetes Secret)", path)
	}
	b, err := os.ReadFile(path) // #nosec G304 G703 -- the operator's key file setting
	if err != nil {
		return nil, err
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil {
		return nil, errors.New("the key file isn't base64")
	}
	return NewKey(key)
}

// GenerateKeyFile writes a new key file at path, mode 0600; it won't
// overwrite one.
func GenerateKeyFile(path string) error {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- the key file the operator names, created 0600
	if err != nil {
		return err
	}
	if _, err := f.WriteString(base64.StdEncoding.EncodeToString(k) + "\n"); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// Name implements Sealer.
func (k *KeyFile) Name() string { return "file" }

// Seal implements Sealer.
func (k *KeyFile) Seal(_ context.Context, plaintext, aad string) (string, error) {
	nonce := make([]byte, k.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	ct := k.aead.Seal(nonce, nonce, []byte(plaintext), []byte(aad))
	return Prefix + "file:" + k.id + ":" + base64.RawStdEncoding.EncodeToString(ct), nil
}

// Open implements Sealer.
func (k *KeyFile) Open(_ context.Context, v, aad string) (string, error) {
	if !Sealed(v) {
		return v, nil
	}
	name, rest, err := backend(v)
	if err != nil {
		return "", err
	}
	if name != "file" {
		return "", fmt.Errorf("secrets: sealed with %s, but the store is a key file", name)
	}
	id, ct, ok := strings.Cut(rest, ":")
	if !ok || id != k.id {
		return "", errors.New("secrets: sealed under another key file")
	}
	b, err := base64.RawStdEncoding.DecodeString(ct)
	if err != nil || len(b) < k.aead.NonceSize() {
		return "", errors.New("secrets: malformed sealed value")
	}
	n := k.aead.NonceSize()
	pt, err := k.aead.Open(nil, b[:n], b[n:], []byte(aad))
	if err != nil {
		return "", errors.New("secrets: the sealed value doesn't open here")
	}
	return string(pt), nil
}
