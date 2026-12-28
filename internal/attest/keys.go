package attest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// The key (docs/design/attestations.md §2): every key that ever signed is
// in attestation_keys, published until revoked. One signs: the file's
// (HAGANE_ATTEST_KEY), or else the newest database key not retired, whose
// private half is sealed with the secret store.

// ErrNoKey is signing with no key: a file wasn't given, and the secret
// store can't seal one.
var ErrNoKey = errors.New("attest: no signing key (set HAGANE_ATTEST_KEY, or configure a secret store)")

// reload is how long a replica keeps the signing key it read.
const reload = time.Minute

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

// Keyring keeps the keys.
type Keyring struct {
	q    *db.Queries
	seal secrets.Sealer
	file *KeySigner
	now  func() time.Time

	mu     sync.Mutex
	signer Signer
	read   time.Time
}

// NewKeyring is the keys in q (as hagane_app, without a principal: the
// functions are a worker's), with seal for database keys, or file's key
// when it isn't nil.
func NewKeyring(q *db.Queries, seal secrets.Sealer, file *ecdsa.PrivateKey, now func() time.Time) (*Keyring, error) {
	if now == nil {
		now = time.Now
	}
	if seal == nil {
		seal = secrets.None{}
	}
	k := &Keyring{q: q, seal: seal, now: now}
	if file != nil {
		s, err := NewKeySigner(file)
		if err != nil {
			return nil, err
		}
		k.file = s
	}
	return k, nil
}

// Source names where the signing key is.
func (k *Keyring) Source() string {
	if k.file != nil {
		return "file"
	}
	return "database, sealed by " + k.seal.Name()
}

// Init records the file's key, or makes the first database key. Without
// a file or a secret store, it makes none, and says so.
func (k *Keyring) Init(ctx context.Context) error {
	if k.file != nil {
		der, err := x509.MarshalPKIXPublicKey(&k.file.Key.PublicKey)
		if err != nil {
			return err
		}
		_, err = k.q.AttestKeyAdd(ctx, db.AttestKeyAddParams{KeyID: k.file.KeyID(), PublicKey: der, Source: "file", Now: k.now()})
		return err
	}
	rows, err := k.q.AttestSigningKey(ctx)
	if err != nil || len(rows) > 0 {
		return err
	}
	if _, err := k.add(ctx, false); errors.Is(err, secrets.ErrNoStore) {
		slog.Warn("attestations: no signing key, as there is no secret store and no HAGANE_ATTEST_KEY; pushes wait for one")
		return nil
	} else if err != nil {
		return err
	}
	return nil
}

// Rotate makes a new database key, which signs from now on; the old ones
// stay published. It gives the new key's id.
func (k *Keyring) Rotate(ctx context.Context) (string, error) {
	if k.file != nil {
		return "", errors.New("attest: the key is HAGANE_ATTEST_KEY's; rotate by pointing it at a new file")
	}
	id, err := k.add(ctx, true)
	k.mu.Lock()
	k.signer = nil
	k.mu.Unlock()
	return id, err
}

// Revoke stops publishing key id: whatever it signed no longer verifies
// here.
func (k *Keyring) Revoke(ctx context.Context, id string) (bool, error) {
	ok, err := k.q.AttestKeyRevoke(ctx, db.AttestKeyRevokeParams{KeyID: id, Now: k.now()})
	k.mu.Lock()
	k.signer = nil
	k.mu.Unlock()
	return ok, err
}

func (k *Keyring) add(ctx context.Context, rotate bool) (string, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", err
	}
	id, err := KeyID(&priv.PublicKey)
	if err != nil {
		return "", err
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return "", err
	}
	sealed, err := k.seal.Seal(ctx, base64.StdEncoding.EncodeToString(der), aad(id))
	if err != nil {
		return "", err
	}
	pub, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		return "", err
	}
	_, err = k.q.AttestKeyAdd(ctx, db.AttestKeyAddParams{KeyID: id, PublicKey: pub, PrivateKey: &sealed, Source: "database", Rotate: rotate, Now: k.now()})
	return id, err
}

func aad(id string) string { return secrets.AAD("attestation_keys", "private_key", id) }

// Signer is the key that signs now; ErrNoKey when there's none.
func (k *Keyring) Signer(ctx context.Context) (Signer, error) {
	if k.file != nil {
		return k.file, nil
	}
	k.mu.Lock()
	if k.signer != nil && k.now().Sub(k.read) < reload {
		s := k.signer
		k.mu.Unlock()
		return s, nil
	}
	k.mu.Unlock()
	rows, err := k.q.AttestSigningKey(ctx)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, ErrNoKey
	}
	plain, err := k.seal.Open(ctx, rows[0].PrivateKey, aad(rows[0].KeyID))
	if err != nil {
		return nil, fmt.Errorf("attest: opening the signing key: %w", err)
	}
	der, err := base64.StdEncoding.DecodeString(plain)
	if err != nil {
		return nil, err
	}
	key, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, err
	}
	ec, ok := key.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("attest: the signing key isn't ECDSA")
	}
	s, err := NewKeySigner(ec)
	if err != nil {
		return nil, err
	}
	if s.KeyID() != rows[0].KeyID {
		return nil, errors.New("attest: the signing key isn't the one its row names")
	}
	k.mu.Lock()
	k.signer, k.read = s, k.now()
	k.mu.Unlock()
	return s, nil
}

// SigningID is the id of the key that signs now, "" for none.
func (k *Keyring) SigningID(ctx context.Context) string {
	s, err := k.Signer(ctx)
	if err != nil {
		return ""
	}
	return s.KeyID()
}

// Published are the keys anyone may verify with, the newest first.
func Published(ctx context.Context, q *db.Queries) ([]PublishedKey, error) {
	rows, err := q.AttestKeys(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]PublishedKey, 0, len(rows))
	for _, r := range rows {
		pub, err := x509.ParsePKIXPublicKey(r.PublicKey)
		if err != nil {
			return nil, err
		}
		ec, ok := pub.(*ecdsa.PublicKey)
		if !ok {
			return nil, fmt.Errorf("attest: key %s isn't ECDSA", r.KeyID)
		}
		k := PublishedKey{ID: r.KeyID, Key: ec, Source: r.Source, CreatedAt: r.CreatedAt}
		if r.RetiredAt.After(time.Unix(0, 0)) {
			k.RetiredAt = r.RetiredAt
		}
		out = append(out, k)
	}
	return out, nil
}

// ByID is keys by their ids, for Verify.
func ByID(keys []PublishedKey) map[string]*ecdsa.PublicKey {
	m := make(map[string]*ecdsa.PublicKey, len(keys))
	for _, k := range keys {
		m[k.ID] = k.Key
	}
	return m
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
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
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
	b, err := os.ReadFile(path)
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
