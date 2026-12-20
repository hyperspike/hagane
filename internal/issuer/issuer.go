// Package issuer is Hagane as a token issuer (architecture §4.4): it signs
// the JWTs gitdb verifies, and publishes the discovery document and JWKS
// that any verifier fetches:
//
//	GET /.well-known/openid-configuration
//	GET /.well-known/jwks.json
//
// Keys are ES256, kept in signing_keys. The newest live key signs; every
// live key is published, so a rotation doesn't break tokens in flight.
// Rotation retires all but the two newest keys, so rotate no more often
// than the longest token lifetime (8h). Each server reloads the keys every
// minute, so a rotation reaches every replica.
package issuer

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	_ "crypto/sha256" // for crypto.SHA256
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/store/db"
)

// Options configure the issuer.
type Options struct {
	// URL is the issuer (iss), Hagane's external URL. Verifiers fetch
	// URL/.well-known/openid-configuration.
	URL string
	// Now is the clock (tests).
	Now func() time.Time
}

// Issuer signs tokens.
type Issuer struct {
	q   *db.Queries
	url string
	now func() time.Time

	mu     sync.Mutex
	keys   []key // newest first
	loaded time.Time
}

type key struct {
	kid  string
	priv *ecdsa.PrivateKey
}

// reload is how often the keys are read again.
const reload = time.Minute

// New returns an issuer on pool (as hagane_app). Call Init before use.
func New(pool *pgxpool.Pool, opt Options) *Issuer {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	return &Issuer{q: db.New(pool), url: strings.TrimRight(opt.URL, "/"), now: opt.Now}
}

// URL is the issuer.
func (i *Issuer) URL() string { return i.url }

// Init makes a key if there is none, and loads the keys.
func (i *Issuer) Init(ctx context.Context) error {
	keys, err := i.load(ctx)
	if err != nil {
		return err
	}
	if len(keys) == 0 {
		if err := i.add(ctx); err != nil {
			return err
		}
	}
	_, err = i.load(ctx)
	return err
}

// Rotate makes a new signing key and retires all but it and the one before.
func (i *Issuer) Rotate(ctx context.Context) error {
	if err := i.add(ctx); err != nil {
		return err
	}
	if err := i.q.RetireSigningKeys(ctx, db.RetireSigningKeysParams{At: i.now(), Keep: 2}); err != nil {
		return err
	}
	_, err := i.load(ctx)
	return err
}

func (i *Issuer) add(ctx context.Context) error {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return err
	}
	return i.q.AddSigningKey(ctx, db.AddSigningKeyParams{Kid: kid(&priv.PublicKey), PrivateKey: der, CreatedAt: i.now()})
}

// kid is the key's RFC 7638 thumbprint, so it names the key itself.
func kid(pub *ecdsa.PublicKey) string {
	tp, err := (&jose.JSONWebKey{Key: pub}).Thumbprint(crypto.SHA256)
	if err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(tp)
}

func (i *Issuer) load(ctx context.Context) ([]key, error) {
	rows, err := i.q.SigningKeys(ctx)
	if err != nil {
		return nil, err
	}
	keys := make([]key, 0, len(rows))
	for _, r := range rows {
		k, err := x509.ParsePKCS8PrivateKey(r.PrivateKey)
		if err != nil {
			return nil, err
		}
		priv, ok := k.(*ecdsa.PrivateKey)
		if !ok {
			return nil, errors.New("issuer: a signing key is not ECDSA")
		}
		keys = append(keys, key{kid: r.Kid, priv: priv})
	}
	i.mu.Lock()
	i.keys, i.loaded = keys, time.Now()
	i.mu.Unlock()
	return keys, nil
}

func (i *Issuer) current(ctx context.Context) ([]key, error) {
	i.mu.Lock()
	keys, fresh := i.keys, time.Since(i.loaded) < reload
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
	k := keys[0]
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: k.priv},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", k.kid))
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
			set.Keys = append(set.Keys, jose.JSONWebKey{Key: &k.priv.PublicKey, KeyID: k.kid, Algorithm: "ES256", Use: "sig"})
		}
		write(w, set)
	})
}

func write(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_ = json.NewEncoder(w).Encode(v)
}
