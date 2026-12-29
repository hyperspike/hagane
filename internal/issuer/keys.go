package issuer

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// DBKeys keeps the keys in signing_keys: for development, where there is
// no OpenBao. A key handed over to Transit is published but doesn't sign.
// Each issuer's keys have a purpose of their own: Hagane's (ES256), the
// Actions issuer's (RS256), and the SSF transmitter's two (ES256, ES384).
type DBKeys struct {
	q       *db.Queries
	now     func() time.Time
	purpose string
	alg     jose.SignatureAlgorithm

	mu   sync.Mutex
	priv map[string]crypto.Signer
}

// Key purposes in signing_keys.
const (
	PurposeHagane  = "hagane"
	PurposeActions = "actions"
	// PurposeRegistry's sign what the registry's door sends to its storage.
	PurposeRegistry = "registry"
	// PurposeSSF's sign the Shared Signals transmitter's SETs.
	PurposeSSF = "ssf"
	// PurposeSSFES384's sign them ES384, for receivers that asked (00646).
	PurposeSSFES384 = "ssf-es384"
)

// NewDBKeys is Hagane's ES256 DBKeys on pool (as hagane_app).
func NewDBKeys(pool *pgxpool.Pool, now func() time.Time) *DBKeys {
	return NewDBKeysFor(pool, now, PurposeHagane, jose.ES256)
}

// NewDBKeysFor is DBKeys for purpose's keys, of alg (ES256, ES384 or
// RS256).
func NewDBKeysFor(pool *pgxpool.Pool, now func() time.Time, purpose string, alg jose.SignatureAlgorithm) *DBKeys {
	if now == nil {
		now = time.Now
	}
	return &DBKeys{q: db.New(pool), now: now, purpose: purpose, alg: alg, priv: map[string]crypto.Signer{}}
}

// Name implements Keyring.
func (k *DBKeys) Name() string { return "database (" + k.purpose + ")" }

// Init implements Keyring.
func (k *DBKeys) Init(ctx context.Context) error {
	rows, err := k.q.SigningKeys(ctx, db.SigningKeysParams{At: k.now(), Purpose: k.purpose})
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

// RetireAll implements Retirer: a new key signs, and it is the only one
// published.
func (k *DBKeys) RetireAll(ctx context.Context) error {
	if err := k.add(ctx); err != nil {
		return err
	}
	return k.q.RetireAllSigningKeys(ctx, db.RetireAllSigningKeysParams{At: k.now(), Purpose: k.purpose, Keep: 1})
}

// Rotate implements Keyring.
func (k *DBKeys) Rotate(ctx context.Context) error {
	if err := k.add(ctx); err != nil {
		return err
	}
	return k.q.RetireSigningKeys(ctx, db.RetireSigningKeysParams{At: k.now(), Keep: 2, Purpose: k.purpose})
}

func (k *DBKeys) add(ctx context.Context) error {
	var priv crypto.Signer
	var err error
	switch k.alg {
	case jose.RS256:
		priv, err = rsa.GenerateKey(rand.Reader, 2048)
	case jose.ES384:
		priv, err = ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	default:
		priv, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	}
	if err != nil {
		return err
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return err
	}
	return k.q.AddSigningKey(ctx, db.AddSigningKeyParams{Kid: kid(priv.Public()), PrivateKey: der, CreatedAt: k.now(), Purpose: k.purpose})
}

// Keys implements Keyring: the newest key that can sign first, then the
// rest of the published ones.
func (k *DBKeys) Keys(ctx context.Context) ([]PublicKey, error) {
	rows, err := k.q.SigningKeys(ctx, db.SigningKeysParams{At: k.now(), Purpose: k.purpose})
	if err != nil {
		return nil, err
	}
	var signing, rest []PublicKey
	priv := map[string]crypto.Signer{}
	for _, r := range rows {
		pub, p, err := parseRow(r, k.alg)
		if err != nil {
			return nil, err
		}
		pk := PublicKey{Kid: r.Kid, Key: pub, Signs: p != nil}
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

// parseRow is a row's public key, and its private key if it still has
// one; both must be alg's (ECDSA P-256 for ES256, P-384 for ES384, RSA
// for RS256).
func parseRow(r db.SigningKeysRow, alg jose.SignatureAlgorithm) (crypto.PublicKey, crypto.Signer, error) {
	if r.PrivateKey != nil {
		key, err := x509.ParsePKCS8PrivateKey(r.PrivateKey)
		if err != nil {
			return nil, nil, err
		}
		p, ok := key.(crypto.Signer)
		if !ok || !ofAlg(p.Public(), alg) {
			return nil, nil, fmt.Errorf("issuer: a signing key isn't %s's", alg)
		}
		return p.Public(), p, nil
	}
	pub, err := x509.ParsePKIXPublicKey(r.PublicKey)
	if err != nil {
		return nil, nil, err
	}
	if !ofAlg(pub, alg) {
		return nil, nil, fmt.Errorf("issuer: a signing key isn't %s's", alg)
	}
	return pub, nil, nil
}

func ofAlg(pub crypto.PublicKey, alg jose.SignatureAlgorithm) bool {
	switch k := pub.(type) {
	case *ecdsa.PublicKey:
		return (alg == jose.ES256 && k.Curve == elliptic.P256()) || (alg == jose.ES384 && k.Curve == elliptic.P384())
	case *rsa.PublicKey:
		return alg == jose.RS256 && k.N.BitLen() >= 2048
	}
	return false
}

// Sign implements Keyring.
func (k *DBKeys) Sign(_ context.Context, kid string, input []byte) ([]byte, error) {
	k.mu.Lock()
	p := k.priv[kid]
	k.mu.Unlock()
	if p == nil {
		return nil, fmt.Errorf("issuer: no private key for %s", kid)
	}
	if rk, ok := p.(*rsa.PrivateKey); ok {
		sum := sha256.Sum256(input)
		return rsa.SignPKCS1v15(rand.Reader, rk, crypto.SHA256, sum[:])
	}
	ek := p.(*ecdsa.PrivateKey)
	// JWS's ECDSA signature is r || s, each the curve's size: SHA-256 and
	// 32 bytes for P-256 (ES256), SHA-384 and 48 for P-384 (ES384).
	var digest []byte
	size := (ek.Curve.Params().BitSize + 7) / 8
	if ek.Curve == elliptic.P384() {
		sum := sha512.Sum384(input)
		digest = sum[:]
	} else {
		sum := sha256.Sum256(input)
		digest = sum[:]
	}
	r, s, err := ecdsa.Sign(rand.Reader, ek, digest)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 2*size)
	r.FillBytes(out[:size])
	s.FillBytes(out[size:])
	return out, nil
}

// TransitKeys signs with a key in OpenBao Transit (ecdsa-p256 for ES256,
// ecdsa-p384 for ES384, rsa-2048 for RS256). The newest two versions are published (the newest
// signs), and so, until tokens they signed have expired, are the keys
// signing_keys held before for its purpose.
type TransitKeys struct {
	t       *secrets.TransitSigner
	q       *db.Queries
	now     func() time.Time
	purpose string
	alg     jose.SignatureAlgorithm

	mu       sync.Mutex
	versions map[string]int // kid → version
}

// NewTransitKeys is Hagane's ES256 TransitKeys on signer, with pool (as
// hagane_app) for the keys signing_keys held before.
func NewTransitKeys(signer *secrets.TransitSigner, pool *pgxpool.Pool, now func() time.Time) *TransitKeys {
	return NewTransitKeysFor(signer, pool, now, PurposeHagane, jose.ES256)
}

// NewTransitKeysFor is TransitKeys for purpose, of alg; signer's key must
// be of alg's type.
func NewTransitKeysFor(signer *secrets.TransitSigner, pool *pgxpool.Pool, now func() time.Time, purpose string,
	alg jose.SignatureAlgorithm) *TransitKeys {
	if now == nil {
		now = time.Now
	}
	return &TransitKeys{t: signer, q: db.New(pool), now: now, purpose: purpose, alg: alg, versions: map[string]int{}}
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
	rows, err := k.q.SigningKeys(ctx, db.SigningKeysParams{At: k.now(), Purpose: k.purpose})
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.PrivateKey == nil {
			continue
		}
		pub, _, err := parseRow(r, k.alg)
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

// RetireAll implements Retirer: a new version signs, and it is the only
// one published; the keys signing_keys held before go too.
func (k *TransitKeys) RetireAll(ctx context.Context) error {
	if err := k.t.Rotate(ctx); err != nil {
		return err
	}
	vs, err := k.t.Keys(ctx)
	if err != nil {
		return err
	}
	newest := 0
	for _, v := range vs {
		newest = max(newest, v.Version)
	}
	if err := k.q.SetSigningKeyFloor(ctx, db.SetSigningKeyFloorParams{Purpose: k.purpose, MinVersion: int32(newest)}); err != nil { //nolint:gosec // small
		return err
	}
	return k.q.RetireAllSigningKeys(ctx, db.RetireAllSigningKeysParams{At: k.now(), Purpose: k.purpose, Keep: 0})
}

// Keys implements Keyring.
func (k *TransitKeys) Keys(ctx context.Context) ([]PublicKey, error) {
	vs, err := k.t.Keys(ctx)
	if err != nil {
		return nil, err
	}
	floor, err := k.q.SigningKeyFloor(ctx, k.purpose)
	if err != nil {
		return nil, err
	}
	vs = slices.DeleteFunc(vs, func(v secrets.SigningKey) bool { return v.Version < int(floor) })
	if len(vs) == 0 {
		return nil, errors.New("issuer: the transit key has no versions")
	}
	if len(vs) > 2 {
		vs = vs[:2]
	}
	out := make([]PublicKey, 0, len(vs))
	versions := map[string]int{}
	for _, v := range vs {
		if !ofAlg(v.Public, k.alg) {
			return nil, fmt.Errorf("issuer: %s isn't %s's key", k.t.Ref(), k.alg)
		}
		id := kid(v.Public)
		versions[id] = v.Version
		out = append(out, PublicKey{Kid: id, Key: v.Public, Signs: true})
	}
	rows, err := k.q.SigningKeys(ctx, db.SigningKeysParams{At: k.now(), Purpose: k.purpose})
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.PrivateKey != nil {
			continue // not handed over yet (another replica's Init will)
		}
		pub, _, err := parseRow(r, k.alg)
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
