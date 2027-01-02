// Package spiffe authenticates bots by SPIFFE JWT-SVID. An enterprise
// trusts SPIFFE trust domains, each with a JWT bundle (a JWK set) that is
// uploaded or fetched from the domain's SPIFFE bundle endpoint (the
// https_web profile) and kept fresh. A JWT-SVID is accepted when it is
// signed by a key of its subject's trust domain, is addressed to Hagane
// (aud), hasn't expired, and lives no longer than MaxLifetime; the store
// then maps its SPIFFE ID to the bot bound to it (00021).
package spiffe

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/store/db"
)

var tdPattern = regexp.MustCompile(`^[a-z0-9._-]{1,255}$`)

// TrustDomain returns the trust domain of SPIFFE ID id, checking the ID
// is well formed (spiffe://<trust domain>/<path>, no port, user, query or
// fragment).
func TrustDomain(id string) (string, error) {
	rest, ok := strings.CutPrefix(id, "spiffe://")
	if !ok {
		return "", errors.New("spiffe: not a SPIFFE ID")
	}
	td, path, ok := strings.Cut(rest, "/")
	if !ok || path == "" || !tdPattern.MatchString(td) || strings.ContainsAny(path, "?#") || strings.Contains(path, "//") ||
		strings.HasSuffix(path, "/") {
		return "", errors.New("spiffe: not a SPIFFE ID")
	}
	for _, seg := range strings.Split(path, "/") {
		if seg == "." || seg == ".." {
			return "", errors.New("spiffe: not a SPIFFE ID")
		}
	}
	return td, nil
}

// algs are the signature algorithms an SVID may use (the JWT-SVID spec's,
// never none or HMAC).
var algs = []jose.SignatureAlgorithm{jose.RS256, jose.RS384, jose.RS512, jose.PS256, jose.PS384, jose.PS512,
	jose.ES256, jose.ES384, jose.ES512, jose.EdDSA}

// Bundle is a trust domain's JWT bundle, parsed.
type Bundle struct {
	Keys jose.JSONWebKeySet
	// RefreshHint is the bundle's spiffe_refresh_hint, if it has one.
	RefreshHint time.Duration
}

// JSON is the bundle as Hagane stores it: its public keys only.
func (b Bundle) JSON() []byte {
	out, _ := json.Marshal(b.Keys)
	return out
}

// ParseBundle parses a JWK set or SPIFFE bundle. It keeps the keys for
// JWT-SVIDs (use jwt-svid, or none given), refuses a private key or an
// unsupported or weak one, and needs at least one key with a key id.
func ParseBundle(data []byte) (Bundle, error) {
	var raw struct {
		Keys        []json.RawMessage `json:"keys"`
		RefreshHint int64             `json:"spiffe_refresh_hint"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return Bundle{}, fmt.Errorf("spiffe: bundle: %w", err)
	}
	var b Bundle
	if raw.RefreshHint > 0 {
		// A hint past 68 years is no hint the database can keep.
		b.RefreshHint = time.Duration(min(raw.RefreshHint, math.MaxInt32)) * time.Second
	}
	for i, r := range raw.Keys {
		var k jose.JSONWebKey
		if err := k.UnmarshalJSON(r); err != nil {
			return Bundle{}, fmt.Errorf("spiffe: bundle key %d: %w", i, err)
		}
		if k.Use == "x509-svid" {
			continue
		}
		if k.Use != "" && k.Use != "jwt-svid" && k.Use != "sig" {
			return Bundle{}, fmt.Errorf("spiffe: bundle key %d: use %q", i, k.Use)
		}
		if !k.IsPublic() {
			return Bundle{}, fmt.Errorf("spiffe: bundle key %d is a private key", i)
		}
		if k.KeyID == "" {
			return Bundle{}, fmt.Errorf("spiffe: bundle key %d has no kid", i)
		}
		switch pub := k.Key.(type) {
		case *rsa.PublicKey:
			if pub.N.BitLen() < 2048 {
				return Bundle{}, fmt.Errorf("spiffe: bundle key %s: RSA keys need 2048 bits", k.KeyID)
			}
		case *ecdsa.PublicKey, ed25519.PublicKey:
		default:
			return Bundle{}, fmt.Errorf("spiffe: bundle key %s: unsupported key type", k.KeyID)
		}
		b.Keys.Keys = append(b.Keys.Keys, k)
	}
	if len(b.Keys.Keys) == 0 {
		return Bundle{}, errors.New("spiffe: the bundle has no JWT-SVID keys")
	}
	return b, nil
}

// Fetch gets a trust domain's bundle from its SPIFFE bundle endpoint.
func Fetch(ctx context.Context, client *http.Client, endpoint string) (Bundle, error) {
	if u, err := url.Parse(endpoint); err != nil || u.Scheme != "https" {
		return Bundle{}, errors.New("spiffe: a bundle endpoint must be https")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Bundle{}, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return Bundle{}, fmt.Errorf("spiffe: bundle endpoint: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Bundle{}, fmt.Errorf("spiffe: bundle endpoint: %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Bundle{}, err
	}
	return ParseBundle(body)
}

// Identity is a verified JWT-SVID.
type Identity struct {
	ID, TrustDomain string
	// Enterprise is the enterprise whose bundle verified it: that of the
	// bot bound to ID, and only that one.
	Enterprise uuid.UUID
	// Kid is the key that signed it.
	Kid     string
	Expires time.Time
}

// Options configure a Verifier.
type Options struct {
	// Audience is what an SVID's aud must name: Hagane's (its base URL by
	// default).
	Audience string
	// MaxLifetime is the longest an SVID may live, from now (default 1h).
	MaxLifetime time.Duration
	// HTTP fetches bundles.
	HTTP *http.Client
	// Now is the clock.
	Now func() time.Time
}

// Verifier verifies JWT-SVIDs against the bundles in the store.
type Verifier struct {
	q   *db.Queries
	opt Options

	mu      sync.Mutex
	fetched map[string]time.Time // trust domain: last on-demand refresh
}

// New returns a verifier on pool (hagane_app, no principal).
func New(pool *pgxpool.Pool, opt Options) *Verifier {
	if opt.MaxLifetime <= 0 {
		opt.MaxLifetime = time.Hour
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.HTTP == nil {
		opt.HTTP = http.DefaultClient
	}
	return &Verifier{q: db.New(pool), opt: opt, fetched: map[string]time.Time{}}
}

// HTTP is the client the verifier fetches bundles with.
func (v *Verifier) HTTP() *http.Client { return v.opt.HTTP }

// LooksLikeJWT says whether a bearer token might be a JWT, so other
// tokens skip verification.
func LooksLikeJWT(tok string) bool {
	return strings.Count(tok, ".") == 2 && strings.HasPrefix(tok, "eyJ")
}

// Verify checks a JWT-SVID and returns whom it identifies.
func (v *Verifier) Verify(ctx context.Context, token string) (Identity, error) {
	tok, err := jwt.ParseSigned(token, algs)
	if err != nil {
		return Identity{}, fmt.Errorf("spiffe: %w", err)
	}
	if len(tok.Headers) != 1 {
		return Identity{}, errors.New("spiffe: one signature expected")
	}
	if typ, ok := tok.Headers[0].ExtraHeaders["typ"].(string); ok && typ != "JWT" && typ != "JOSE" {
		return Identity{}, fmt.Errorf("spiffe: typ %q", typ)
	}
	var unverified jwt.Claims
	if err := tok.UnsafeClaimsWithoutVerification(&unverified); err != nil {
		return Identity{}, fmt.Errorf("spiffe: %w", err)
	}
	td, err := TrustDomain(unverified.Subject)
	if err != nil {
		return Identity{}, err
	}
	kid := tok.Headers[0].KeyID
	sub := unverified.Subject
	id, found, err := v.verifyWith(ctx, tok, sub, td, kid)
	if err == nil && !found && v.refreshNow(td) {
		if _, rerr := v.refreshDomain(ctx, sub, td); rerr == nil {
			id, found, err = v.verifyWith(ctx, tok, sub, td, kid)
		}
	}
	if err != nil {
		return Identity{}, err
	}
	if !found {
		return Identity{}, errors.New("spiffe: no trusted key signed it")
	}
	return id, nil
}

// verifyWith tries trust domain td's bundle in the enterprise of the bot
// bound to sub, never another enterprise's: one that trusts a domain of
// the same name has keys of its own, which must neither sign for this
// enterprise's bots nor, under a kid both use, refuse its SVIDs. found
// says a key with kid was there.
func (v *Verifier) verifyWith(ctx context.Context, tok *jwt.JSONWebToken, sub, td, kid string) (Identity, bool, error) {
	rows, err := v.q.SpiffeBundlesFor(ctx, db.SpiffeBundlesForParams{SpiffeID: sub, TrustDomain: td})
	if err != nil {
		return Identity{}, false, err
	}
	for _, r := range rows {
		var set jose.JSONWebKeySet
		if err := json.Unmarshal(r.Jwks, &set); err != nil {
			continue
		}
		for _, k := range set.Key(kid) {
			var c jwt.Claims
			if err := tok.Claims(k.Key, &c); err != nil {
				return Identity{}, true, errors.New("spiffe: bad signature")
			}
			now := v.opt.Now()
			if err := c.ValidateWithLeeway(jwt.Expected{AnyAudience: jwt.Audience{v.opt.Audience}, Time: now}, 30*time.Second); err != nil {
				return Identity{}, true, fmt.Errorf("spiffe: %w", err)
			}
			if c.Expiry == nil {
				return Identity{}, true, errors.New("spiffe: an SVID must expire")
			}
			exp := c.Expiry.Time()
			if exp.Sub(now) > v.opt.MaxLifetime {
				return Identity{}, true, fmt.Errorf("spiffe: an SVID may live at most %s", v.opt.MaxLifetime)
			}
			return Identity{ID: c.Subject, TrustDomain: td, Enterprise: r.EnterpriseID, Kid: kid, Expires: exp}, true, nil
		}
	}
	return Identity{}, false, nil
}

// refreshNow rate-limits on-demand refreshes (an unknown kid, as when the
// domain has just rotated its keys) to one a minute per trust domain.
func (v *Verifier) refreshNow(td string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.opt.Now()
	if now.Sub(v.fetched[td]) < time.Minute {
		return false
	}
	v.fetched[td] = now
	return true
}

func (v *Verifier) store(ctx context.Context, id uuid.UUID, b Bundle, ferr error) error {
	now := v.opt.Now().UTC()
	if ferr != nil {
		return v.q.SpiffeStore(ctx, db.SpiffeStoreParams{ID: id, Err: ferr.Error(), At: now})
	}
	arg := db.SpiffeStoreParams{ID: id, Jwks: b.JSON(), At: now}
	if b.RefreshHint > 0 {
		h := int32(max(b.RefreshHint, time.Minute) / time.Second) // #nosec G115 -- a hint is capped at MaxInt32 seconds when the bundle is read
		arg.HintSeconds = &h
	}
	return v.q.SpiffeStore(ctx, arg)
}

func (v *Verifier) refreshDomain(ctx context.Context, sub, td string) (int, error) {
	rows, err := v.q.SpiffeBundlesFor(ctx, db.SpiffeBundlesForParams{SpiffeID: sub, TrustDomain: td})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range rows {
		if r.BundleEndpoint == "" {
			continue
		}
		b, ferr := Fetch(ctx, v.opt.HTTP, r.BundleEndpoint)
		if err := v.store(ctx, r.ID, b, ferr); err != nil {
			return n, err
		}
		if ferr == nil {
			n++
		}
	}
	return n, nil
}

// Refresh fetches the bundles that are due (by their refresh hint, or
// after a failure) and returns how many it updated. It also forgets SVID
// credentials a week past their expiry.
func (v *Verifier) Refresh(ctx context.Context) (int, error) {
	if _, err := v.q.SpiffeGC(ctx, v.opt.Now().UTC()); err != nil {
		return 0, err
	}
	rows, err := v.q.SpiffeDue(ctx, v.opt.Now().UTC())
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, r := range rows {
		b, ferr := Fetch(ctx, v.opt.HTTP, r.BundleEndpoint)
		if err := v.store(ctx, r.ID, b, ferr); err != nil {
			errs = append(errs, err)
		} else if ferr == nil {
			n++
		}
	}
	return n, errors.Join(errs...)
}
