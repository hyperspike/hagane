package issuer

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// DBKeys keeps the keys in signing_keys: for development, where there is
// no OpenBao. A key handed over to Transit is published but doesn't sign.
type DBKeys struct {
	q   *db.Queries
	now func() time.Time

	mu   sync.Mutex
	priv map[string]*ecdsa.PrivateKey
}

// NewDBKeys is DBKeys on pool (as hagane_app).
func NewDBKeys(pool *pgxpool.Pool, now func() time.Time) *DBKeys {
	if now == nil {
		now = time.Now
	}
	return &DBKeys{q: db.New(pool), now: now, priv: map[string]*ecdsa.PrivateKey{}}
}

// Name implements Keyring.
func (k *DBKeys) Name() string { return "database" }

// Init implements Keyring.
func (k *DBKeys) Init(ctx context.Context) error {
	rows, err := k.q.SigningKeys(ctx, k.now())
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.PrivateKey != nil {
			return nil
		}
	}
	return k.add(ctx)
}

// Rotate implements Keyring.
func (k *DBKeys) Rotate(ctx context.Context) error {
	if err := k.add(ctx); err != nil {
		return err
	}
	return k.q.RetireSigningKeys(ctx, db.RetireSigningKeysParams{At: k.now(), Keep: 2})
}

func (k *DBKeys) add(ctx context.Context) error {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return err
	}
	return k.q.AddSigningKey(ctx, db.AddSigningKeyParams{Kid: kid(&priv.PublicKey), PrivateKey: der, CreatedAt: k.now()})
}

// Keys implements Keyring: the newest key that can sign first, then the
// rest of the published ones.
func (k *DBKeys) Keys(ctx context.Context) ([]PublicKey, error) {
	rows, err := k.q.SigningKeys(ctx, k.now())
	if err != nil {
		return nil, err
	}
	var signing, rest []PublicKey
	priv := map[string]*ecdsa.PrivateKey{}
	for _, r := range rows {
		pub, p, err := parseRow(r)
		if err != nil {
			return nil, err
		}
		pk := PublicKey{Kid: r.Kid, Key: pub}
		if p != nil {
			priv[r.Kid] = p
		}
		if p != nil && signing == nil {
			signing = []PublicKey{pk}
		} else {
			rest = append(rest, pk)
		}
	}
	if signing == nil {
		return nil, errors.New("issuer: no signing key in signing_keys (run Init)")
	}
	k.mu.Lock()
	k.priv = priv
	k.mu.Unlock()
	return append(signing, rest...), nil
}

// parseRow is a row's public key, and its private key if it still has one.
func parseRow(r db.SigningKeysRow) (*ecdsa.PublicKey, *ecdsa.PrivateKey, error) {
	if r.PrivateKey != nil {
		key, err := x509.ParsePKCS8PrivateKey(r.PrivateKey)
		if err != nil {
			return nil, nil, err
		}
		p, ok := key.(*ecdsa.PrivateKey)
		if !ok {
			return nil, nil, errors.New("issuer: a signing key is not ECDSA")
		}
		return &p.PublicKey, p, nil
	}
	key, err := x509.ParsePKIXPublicKey(r.PublicKey)
	if err != nil {
		return nil, nil, err
	}
	pub, ok := key.(*ecdsa.PublicKey)
	if !ok {
		return nil, nil, errors.New("issuer: a signing key is not ECDSA")
	}
	return pub, nil, nil
}

// Sign implements Keyring.
func (k *DBKeys) Sign(_ context.Context, kid string, input []byte) ([]byte, error) {
	k.mu.Lock()
	p := k.priv[kid]
	k.mu.Unlock()
	if p == nil {
		return nil, fmt.Errorf("issuer: no private key for %s", kid)
	}
	sum := sha256.Sum256(input)
	r, s, err := ecdsa.Sign(rand.Reader, p, sum[:])
	if err != nil {
		return nil, err
	}
	out := make([]byte, 64)
	r.FillBytes(out[:32])
	s.FillBytes(out[32:])
	return out, nil
}

// TransitKeys signs with an ecdsa-p256 key in OpenBao Transit. The newest
// two versions are published (the newest signs), and so, until tokens
// they signed have expired, are the keys signing_keys held before.
type TransitKeys struct {
	t   *secrets.TransitSigner
	q   *db.Queries
	now func() time.Time

	mu       sync.Mutex
	versions map[string]int // kid → version
}

// NewTransitKeys is TransitKeys on signer, with pool (as hagane_app) for
// the keys signing_keys held before.
func NewTransitKeys(signer *secrets.TransitSigner, pool *pgxpool.Pool, now func() time.Time) *TransitKeys {
	if now == nil {
		now = time.Now
	}
	return &TransitKeys{t: signer, q: db.New(pool), now: now, versions: map[string]int{}}
}

// Name implements Keyring.
func (k *TransitKeys) Name() string { return "openbao " + k.t.Ref() }

// Init implements Keyring: makes the key if it is missing, and hands over
// the keys in signing_keys, dropping their private halves and keeping
// them published for MaxTTL, so tokens they signed still verify.
func (k *TransitKeys) Init(ctx context.Context) error {
	if err := k.t.Ensure(ctx); err != nil {
		return err
	}
	rows, err := k.q.SigningKeys(ctx, k.now())
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.PrivateKey == nil {
			continue
		}
		pub, _, err := parseRow(r)
		if err != nil {
			return err
		}
		der, err := x509.MarshalPKIXPublicKey(pub)
		if err != nil {
			return err
		}
		if err := k.q.HandOverSigningKey(ctx, db.HandOverSigningKeyParams{Kid: r.Kid, PublicKey: der,
			RetireAt: k.now().Add(MaxTTL)}); err != nil {
			return err
		}
		slog.Info("issuer: signing key handed over to OpenBao; its private key is gone from the database", "kid", r.Kid)
	}
	return nil
}

// Rotate implements Keyring.
func (k *TransitKeys) Rotate(ctx context.Context) error { return k.t.Rotate(ctx) }

// Keys implements Keyring.
func (k *TransitKeys) Keys(ctx context.Context) ([]PublicKey, error) {
	vs, err := k.t.Keys(ctx)
	if err != nil {
		return nil, err
	}
	if len(vs) == 0 {
		return nil, errors.New("issuer: the transit key has no versions")
	}
	if len(vs) > 2 {
		vs = vs[:2]
	}
	out := make([]PublicKey, 0, len(vs))
	versions := map[string]int{}
	for _, v := range vs {
		id := kid(v.Public)
		versions[id] = v.Version
		out = append(out, PublicKey{Kid: id, Key: v.Public})
	}
	rows, err := k.q.SigningKeys(ctx, k.now())
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.PrivateKey != nil {
			continue // not handed over yet (another replica's Init will)
		}
		pub, _, err := parseRow(r)
		if err != nil {
			return nil, err
		}
		out = append(out, PublicKey{Kid: r.Kid, Key: pub})
	}
	k.mu.Lock()
	k.versions = versions
	k.mu.Unlock()
	return out, nil
}

// Sign implements Keyring.
func (k *TransitKeys) Sign(ctx context.Context, kid string, input []byte) ([]byte, error) {
	k.mu.Lock()
	v, ok := k.versions[kid]
	k.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("issuer: %s isn't a version of %s", kid, k.t.Ref())
	}
	sig, err := k.t.Sign(ctx, v, input)
	if err != nil {
		return nil, fmt.Errorf("issuer: transit v%s: %w", strconv.Itoa(v), err)
	}
	return sig, nil
}
