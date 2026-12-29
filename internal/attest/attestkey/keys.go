package attestkey

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/hyperspike/hagane/internal/attest"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// The key (docs/design/attestations.md §2): every key that ever signed is
// in attestation_keys, published until revoked. One signs: the file's
// (HAGANE_ATTEST_KEY), or else the newest database key not retired, whose
// private half is sealed with the secret store.

// reload is how long a replica keeps the signing key it read.
const reload = time.Minute

// Keyring keeps the keys.
type Keyring struct {
	q    *db.Queries
	seal secrets.Sealer
	file *attest.KeySigner
	now  func() time.Time

	mu     sync.Mutex
	signer attest.Signer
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
		s, err := attest.NewKeySigner(file)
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
	id, err := attest.KeyID(&priv.PublicKey)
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
func (k *Keyring) Signer(ctx context.Context) (attest.Signer, error) {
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
		return nil, attest.ErrNoKey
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
	s, err := attest.NewKeySigner(ec)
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
func Published(ctx context.Context, q *db.Queries) ([]attest.PublishedKey, error) {
	rows, err := q.AttestKeys(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]attest.PublishedKey, 0, len(rows))
	for _, r := range rows {
		pub, err := x509.ParsePKIXPublicKey(r.PublicKey)
		if err != nil {
			return nil, err
		}
		ec, ok := pub.(*ecdsa.PublicKey)
		if !ok {
			return nil, fmt.Errorf("attest: key %s isn't ECDSA", r.KeyID)
		}
		k := attest.PublishedKey{ID: r.KeyID, Key: ec, Source: r.Source, CreatedAt: r.CreatedAt}
		if r.RetiredAt.After(time.Unix(0, 0)) {
			k.RetiredAt = r.RetiredAt
		}
		out = append(out, k)
	}
	return out, nil
}
