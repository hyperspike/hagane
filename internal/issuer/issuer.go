// Package issuer is Hagane as a token issuer (architecture §4.4): it signs
// the JWTs gitdb verifies, and publishes the discovery document and JWKS
// that any verifier fetches:
//
//	GET /.well-known/openid-configuration
//	GET /.well-known/jwks.json
//
// Keys are ES256, in a Keyring: OpenBao's Transit engine in production
// (TransitKeys: the private key never leaves OpenBao), or signing_keys in
// development (DBKeys). The newest key signs; every published key is in
// the JWKS, so a rotation doesn't break tokens in flight. Rotation keeps
// the two newest keys, so rotate no more often than the longest token
// lifetime (8h). Each server reloads the keys every minute, so a rotation
// reaches every replica.
package issuer

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	_ "crypto/sha256" // for crypto.SHA256
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Options configure the issuer.
type Options struct {
	// URL is the issuer (iss), Hagane's external URL. Verifiers fetch
	// URL/.well-known/openid-configuration.
	URL string
	// Now is the clock (tests).
	Now func() time.Time
	// Keys is where the signing keys live; signing_keys (DBKeys) if nil.
	Keys Keyring
}

// Issuer signs tokens.
type Issuer struct {
	keys Keyring
	url  string
	now  func() time.Time

	mu        sync.Mutex
	published []PublicKey // newest (the signing key) first
	loaded    time.Time
}

// PublicKey is a published key.
type PublicKey struct {
	Kid string
	Key *ecdsa.PublicKey
}

// Keyring keeps the signing keys.
type Keyring interface {
	// Init makes a key if there is none to sign with.
	Init(ctx context.Context) error
	// Keys are the published keys, the signing key first.
	Keys(ctx context.Context) ([]PublicKey, error)
	// Sign signs input (the JWS signing input) with key kid: ES256, r || s.
	Sign(ctx context.Context, kid string, input []byte) ([]byte, error)
	// Rotate makes a new signing key, keeping the one before published.
	Rotate(ctx context.Context) error
	// Name is the backend, for logs.
	Name() string
}

// reload is how often the keys are read again.
const reload = time.Minute

// MaxTTL is the longest token the issuer signs; a retired key stays
// published at least this long.
const MaxTTL = 8 * time.Hour

// New returns an issuer on pool (as hagane_app). Call Init before use.
func New(pool *pgxpool.Pool, opt Options) *Issuer {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Keys == nil {
		opt.Keys = NewDBKeys(pool, opt.Now)
	}
	return &Issuer{keys: opt.Keys, url: strings.TrimRight(opt.URL, "/"), now: opt.Now}
}

// URL is the issuer.
func (i *Issuer) URL() string { return i.url }

// Backend names where the keys are.
func (i *Issuer) Backend() string { return i.keys.Name() }

// Init makes a key if there is none, and loads the keys.
func (i *Issuer) Init(ctx context.Context) error {
	if err := i.keys.Init(ctx); err != nil {
		return err
	}
	_, err := i.load(ctx)
	return err
}

// Rotate makes a new signing key and retires all but it and the one before.
func (i *Issuer) Rotate(ctx context.Context) error {
	if err := i.keys.Rotate(ctx); err != nil {
		return err
	}
	_, err := i.load(ctx)
	return err
}

// kid is the key's RFC 7638 thumbprint, so it names the key itself.
func kid(pub *ecdsa.PublicKey) string {
	tp, err := (&jose.JSONWebKey{Key: pub}).Thumbprint(crypto.SHA256)
	if err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(tp)
}

func (i *Issuer) load(ctx context.Context) ([]PublicKey, error) {
	keys, err := i.keys.Keys(ctx)
	if err != nil {
		return nil, err
	}
	i.mu.Lock()
	i.published, i.loaded = keys, time.Now()
	i.mu.Unlock()
	return keys, nil
}

func (i *Issuer) current(ctx context.Context) ([]PublicKey, error) {
	i.mu.Lock()
	keys, fresh := i.published, time.Since(i.loaded) < reload
	i.mu.Unlock()
	if fresh && len(keys) > 0 {
		return keys, nil
	}
	keys, err := i.load(ctx)
	if err == nil && len(keys) == 0 {
		err = errors.New("issuer: no signing key (run Init)")
	}
	return keys, err
}

// opaque signs one token with the keyring, for go-jose.
type opaque struct {
	ctx  context.Context
	keys Keyring
	pub  PublicKey
}

func (o opaque) Public() *jose.JSONWebKey {
	return &jose.JSONWebKey{Key: o.pub.Key, KeyID: o.pub.Kid, Algorithm: string(jose.ES256), Use: "sig"}
}

func (o opaque) Algs() []jose.SignatureAlgorithm { return []jose.SignatureAlgorithm{jose.ES256} }

func (o opaque) SignPayload(payload []byte, alg jose.SignatureAlgorithm) ([]byte, error) {
	if alg != jose.ES256 {
		return nil, fmt.Errorf("issuer: %s isn't ES256", alg)
	}
	return o.keys.Sign(o.ctx, o.pub.Kid, payload)
}

// Token is what to sign.
type Token struct {
	Subject  string
	Audience string
	TTL      time.Duration
	// Claims are added as is (preferred_username, gitdb_scope, ...).
	Claims map[string]any
}

// Sign signs t with the newest key and returns it and when it expires.
func (i *Issuer) Sign(ctx context.Context, t Token) (string, time.Time, error) {
	keys, err := i.current(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	if t.TTL > MaxTTL {
		return "", time.Time{}, fmt.Errorf("issuer: a token lives at most %s", MaxTTL)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: opaque{ctx: ctx, keys: i.keys, pub: keys[0]}},
		(&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		return "", time.Time{}, err
	}
	now := i.now().Truncate(time.Second)
	exp := now.Add(t.TTL)
	std := jwt.Claims{Issuer: i.url, Subject: t.Subject, Audience: jwt.Audience{t.Audience},
		IssuedAt: jwt.NewNumericDate(now), NotBefore: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(exp),
		ID: uuid.NewString()}
	b := jwt.Signed(signer).Claims(std)
	if len(t.Claims) > 0 {
		b = b.Claims(t.Claims)
	}
	tok, err := b.Serialize()
	return tok, exp, err
}

// Register adds the discovery document and the JWKS to mux.
func (i *Issuer) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		write(w, map[string]any{
			"issuer": i.url, "jwks_uri": i.url + "/.well-known/jwks.json",
			"id_token_signing_alg_values_supported": []string{"ES256"},
			"subject_types_supported":               []string{"public"},
			"response_types_supported":              []string{"id_token"},
			"claims_supported":                      []string{"sub", "aud", "exp", "iat", "nbf", "jti", "preferred_username", "gitdb_scope"},
		})
	})
	mux.HandleFunc("GET /.well-known/jwks.json", func(w http.ResponseWriter, r *http.Request) {
		keys, err := i.current(r.Context())
		if err != nil {
			http.Error(w, "no keys", http.StatusServiceUnavailable)
			return
		}
		set := jose.JSONWebKeySet{}
		for _, k := range keys {
			set.Keys = append(set.Keys, jose.JSONWebKey{Key: k.Key, KeyID: k.Kid, Algorithm: "ES256", Use: "sig"})
		}
		write(w, set)
	})
}

func write(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_ = json.NewEncoder(w).Encode(v)
}
