// Package issuer is Hagane as a token issuer (architecture §4.4): it signs
// the JWTs gitdb verifies, and publishes the discovery document and JWKS
// that any verifier fetches:
//
//	GET /.well-known/openid-configuration
//	GET /.well-known/jwks.json
//
// Keys are ES256 (RS256 for the Actions issuer, ES384 for the SSF
// transmitter's second key: Options.Alg), in a
// Keyring: OpenBao's Transit engine in production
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
	// Alg is the signing algorithm: ES256 (the default), ES384 or RS256.
	// Keys must hold keys of its type.
	Alg jose.SignatureAlgorithm
	// Claims are the claims the discovery document lists, beyond the
	// registered ones; preferred_username and gitdb_scope by default.
	Claims []string
	// Trail signs with the key before the newest, once there is one: for a
	// verifier that learns of new keys only when it's restarted. A rotation
	// then publishes the key that the next one starts signing with.
	Trail bool
	// Discovery is more of the discovery document, over the issuer's own
	// fields: an OpenID provider's endpoints (Hagane's OAuth apps). issuer
	// and jwks_uri, which gitdb reads, are always the issuer's.
	Discovery map[string]any
}

// Issuer signs tokens.
type Issuer struct {
	keys   Keyring
	url    string
	now    func() time.Time
	alg    jose.SignatureAlgorithm
	claims []string
	trail  bool
	disc   map[string]any

	mu        sync.Mutex
	published []PublicKey // newest (the signing key) first
	loaded    time.Time
}

// PublicKey is a published key.
type PublicKey struct {
	Kid string
	Key crypto.PublicKey // *ecdsa.PublicKey (ES256, ES384) or *rsa.PublicKey (RS256)
	// Signs: the keyring has its private half too.
	Signs bool
}

// Keyring keeps the signing keys.
type Keyring interface {
	// Init makes a key if there is none to sign with.
	Init(ctx context.Context) error
	// Keys are the published keys, the signing key first.
	Keys(ctx context.Context) ([]PublicKey, error)
	// Sign signs input (the JWS signing input) with key kid: for ES256
	// and ES384, r || s; for RS256, the PKCS#1 v1.5 signature.
	Sign(ctx context.Context, kid string, input []byte) ([]byte, error)
	// Rotate makes a new signing key, keeping the one before published.
	Rotate(ctx context.Context) error
	// Name is the backend, for logs.
	Name() string
}

// Retirer is a Keyring that can retire every key at once: after a restore
// (docs/design/backup-restore.md §5), so that no token signed after the
// point, which the database no longer knows, still verifies.
type Retirer interface {
	RetireAll(ctx context.Context) error
}

// RetireAll makes a new signing key and retires every other, at once:
// every token signed before stops verifying (rotate-signing-key
// --retire-all).
func (i *Issuer) RetireAll(ctx context.Context) error {
	r, ok := i.keys.(Retirer)
	if !ok {
		return errors.New("issuer: " + i.keys.Name() + " can't retire every key")
	}
	if err := r.RetireAll(ctx); err != nil {
		return err
	}
	_, err := i.load(ctx)
	return err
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
	if opt.Alg == "" {
		opt.Alg = jose.ES256
	}
	if opt.Alg != jose.ES256 && opt.Alg != jose.ES384 && opt.Alg != jose.RS256 {
		panic("issuer: ES256, ES384 or RS256")
	}
	if opt.Keys == nil {
		opt.Keys = NewDBKeys(pool, opt.Now)
	}
	if opt.Claims == nil {
		opt.Claims = []string{"preferred_username", "gitdb_scope"}
	}
	return &Issuer{keys: opt.Keys, url: strings.TrimRight(opt.URL, "/"), now: opt.Now, alg: opt.Alg, claims: opt.Claims, trail: opt.Trail, disc: opt.Discovery}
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
func kid(pub crypto.PublicKey) string {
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
	alg  jose.SignatureAlgorithm
}

func (o opaque) Public() *jose.JSONWebKey {
	return &jose.JSONWebKey{Key: o.pub.Key, KeyID: o.pub.Kid, Algorithm: string(o.alg), Use: "sig"}
}

func (o opaque) Algs() []jose.SignatureAlgorithm { return []jose.SignatureAlgorithm{o.alg} }

func (o opaque) SignPayload(payload []byte, alg jose.SignatureAlgorithm) ([]byte, error) {
	if alg != o.alg {
		return nil, fmt.Errorf("issuer: %s isn't %s", alg, o.alg)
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
	// Type is the JWS typ header: JWT when empty. A token of another type
	// (an OpenID Connect ID token, IDTokenType) never passes Verify.
	Type string
}

// IDTokenType is an OpenID Connect ID token's typ: not JWT, so that no
// verifier of Hagane's own tokens (Verify) takes one.
const IDTokenType = "id_token+jwt" // #nosec G101 -- a JWT typ header, not a credential

// Sign signs t with the newest key (or as Options.Trail says) and returns it and when it expires.
func (i *Issuer) Sign(ctx context.Context, t Token) (string, time.Time, error) {
	keys, err := i.current(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	if t.TTL > MaxTTL {
		return "", time.Time{}, fmt.Errorf("issuer: a token lives at most %s", MaxTTL)
	}
	key := keys[0]
	if i.trail && len(keys) > 1 && keys[1].Signs {
		key = keys[1]
	}
	typ := jose.ContentType("JWT")
	if t.Type != "" {
		typ = jose.ContentType(t.Type)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: i.alg, Key: opaque{ctx: ctx, keys: i.keys, pub: key, alg: i.alg}},
		(&jose.SignerOptions{}).WithType(typ))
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

// SignSET signs a Security Event Token (RFC 8417) of claims, as is, with
// the newest key and typ secevent+jwt: no exp, nbf or sub of its own. Use
// it only with keys of their own (the SSF transmitter's), so a SET never
// verifies as another token.
func (i *Issuer) SignSET(ctx context.Context, claims map[string]any) (string, error) {
	keys, err := i.current(ctx)
	if err != nil {
		return "", err
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: i.alg, Key: opaque{ctx: ctx, keys: i.keys, pub: keys[0], alg: i.alg}},
		(&jose.SignerOptions{}).WithType("secevent+jwt"))
	if err != nil {
		return "", err
	}
	return jwt.Signed(signer).Claims(claims).Serialize()
}

// Alg is what the issuer signs with.
func (i *Issuer) Alg() jose.SignatureAlgorithm { return i.alg }

// Register adds the discovery document and the JWKS to mux.
func (i *Issuer) Register(mux *http.ServeMux) { i.RegisterAt(mux, "") }

// RegisterAt adds them under prefix (the issuer URL's path, as
// /api/actions), where a verifier looks for them.
func (i *Issuer) RegisterAt(mux *http.ServeMux, prefix string) {
	mux.HandleFunc("GET "+prefix+"/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		doc := map[string]any{
			"id_token_signing_alg_values_supported": []string{string(i.alg)},
			"subject_types_supported":               []string{"public"},
			"response_types_supported":              []string{"id_token"},
			"scopes_supported":                      []string{"openid"},
			"claims_supported":                      append([]string{"sub", "aud", "exp", "iat", "nbf", "jti", "iss"}, i.claims...),
		}
		for k, v := range i.disc {
			doc[k] = v
		}
		doc["issuer"], doc["jwks_uri"] = i.url, i.url+"/.well-known/jwks.json"
		write(w, doc)
	})
	mux.HandleFunc("GET "+prefix+"/.well-known/jwks.json", func(w http.ResponseWriter, r *http.Request) {
		set, err := i.JWKS(r.Context())
		if err != nil {
			http.Error(w, "no keys", http.StatusServiceUnavailable)
			return
		}
		write(w, set)
	})
}

// JWKS is the published keys.
func (i *Issuer) JWKS(ctx context.Context) (jose.JSONWebKeySet, error) {
	keys, err := i.current(ctx)
	if err != nil {
		return jose.JSONWebKeySet{}, err
	}
	set := jose.JSONWebKeySet{}
	for _, k := range keys {
		set.Keys = append(set.Keys, jose.JSONWebKey{Key: k.Key, KeyID: k.Kid, Algorithm: string(i.alg), Use: "sig"})
	}
	return set, nil
}

func write(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_ = json.NewEncoder(w).Encode(v)
}

// Verify is the claims of a token this issuer signed for audience, still
// good now; an error for any other. extra, if not nil, gets its claims too.
func (i *Issuer) Verify(ctx context.Context, token, audience string, extra any) (jwt.Claims, error) {
	var c jwt.Claims
	tok, err := jwt.ParseSigned(token, []jose.SignatureAlgorithm{i.alg})
	if err != nil {
		return c, err
	}
	if len(tok.Headers) != 1 {
		return c, errors.New("issuer: a token has one signature")
	}
	if typ, _ := tok.Headers[0].ExtraHeaders[jose.HeaderType].(string); typ != "" && !strings.EqualFold(typ, "JWT") {
		return c, errors.New("issuer: a token of type " + typ + " isn't one of these")
	}
	keys, err := i.current(ctx)
	if err != nil {
		return c, err
	}
	for _, k := range keys {
		if k.Kid != tok.Headers[0].KeyID {
			continue
		}
		out := []any{&c}
		if extra != nil {
			out = append(out, extra)
		}
		if err := tok.Claims(k.Key, out...); err != nil {
			return jwt.Claims{}, err
		}
		if err := c.ValidateWithLeeway(jwt.Expected{Issuer: i.url, AnyAudience: jwt.Audience{audience}, Time: i.now()}, 0); err != nil {
			return jwt.Claims{}, err
		}
		if c.Expiry == nil {
			return jwt.Claims{}, errors.New("issuer: a token without an expiry")
		}
		return c, nil
	}
	return c, errors.New("issuer: not a key of ours")
}
