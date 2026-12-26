// Package wag verifies workload authorization grants (docs/design/wag.md):
// JWTs an agent platform, such as Claude Managed Agents, signs for one of
// its agents so the agent can trade it at Hagane's token endpoint for a
// short-lived token of its own.
//
// An enterprise trusts a platform's issuer (00187). Its keys are
// discovered from {issuer}/.well-known/openid-configuration, whose issuer
// must match exactly, and its jwks_uri, both through the caller's HTTP
// client (internal/egress in production), unless they were pasted. Key
// sets are refreshed every 5 minutes, and again when a grant names an
// unknown kid, at most once a minute per issuer.
//
// Verify makes the design's checks 1 to 5 and 7: issuer and tenant,
// signature, typ, aud, times and aud_tenant. The token endpoint makes the
// rest (resource, binding, scope, jti).
package wag

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/store/db"
)

// Type is a grant's typ header.
const Type = "oauth-wag+jwt"

// AnthropicPrefix starts every Claude Managed Agents issuer URL.
const AnthropicPrefix = "https://identity.anthropic.com/issuers/"

const (
	// Skew is the clock skew allowed on nbf and exp.
	Skew = 5 * time.Second
	// MaxLifetime is the most a grant's exp may be after its iat.
	MaxLifetime = 60 * time.Second
	// KeyTTL is how long a fetched key set is used before it's refreshed.
	KeyTTL = 5 * time.Minute
)

// algs are the signature algorithms a grant may use: never none or HMAC.
var algs = []jose.SignatureAlgorithm{jose.ES256, jose.ES384, jose.ES512, jose.RS256}

// Error is a refused grant: Code is the OAuth error (invalid_grant,
// invalid_scope, invalid_request), Check the design's check it failed.
type Error struct {
	Code, Check, Detail string
}

func (e *Error) Error() string { return "wag: " + e.Check + ": " + e.Detail }

func refuse(check, format string, args ...any) *Error {
	return &Error{Code: "invalid_grant", Check: check, Detail: fmt.Sprintf(format, args...)}
}

// ParseKeys parses a JWK set of an issuer's signing keys. It refuses a
// private key, an unsupported or weak one, or one for another algorithm,
// and needs at least one key with a key id.
func ParseKeys(data []byte) (jose.JSONWebKeySet, error) {
	var raw struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return jose.JSONWebKeySet{}, fmt.Errorf("wag: keys: %w", err)
	}
	var out jose.JSONWebKeySet
	for i, r := range raw.Keys {
		var k jose.JSONWebKey
		if err := k.UnmarshalJSON(r); err != nil {
			return jose.JSONWebKeySet{}, fmt.Errorf("wag: key %d: %w", i, err)
		}
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		if !k.IsPublic() {
			return jose.JSONWebKeySet{}, fmt.Errorf("wag: key %d is a private key", i)
		}
		if k.KeyID == "" {
			return jose.JSONWebKeySet{}, fmt.Errorf("wag: key %d has no kid", i)
		}
		if k.Algorithm != "" && keyAlg(k) != jose.SignatureAlgorithm(k.Algorithm) {
			return jose.JSONWebKeySet{}, fmt.Errorf("wag: key %s: alg %q isn't one Hagane accepts for it", k.KeyID, k.Algorithm)
		}
		if keyAlg(k) == "" {
			return jose.JSONWebKeySet{}, fmt.Errorf("wag: key %s: unsupported key type (ES256, ES384, ES512 or RS256)", k.KeyID)
		}
		out.Keys = append(out.Keys, k)
	}
	if len(out.Keys) == 0 {
		return jose.JSONWebKeySet{}, errors.New("wag: the issuer has no signing keys")
	}
	return out, nil
}

// keyAlg is the one algorithm k may sign with, or "" for a key Hagane
// doesn't accept.
func keyAlg(k jose.JSONWebKey) jose.SignatureAlgorithm {
	switch pub := k.Key.(type) {
	case *ecdsa.PublicKey:
		switch pub.Curve {
		case elliptic.P256():
			return jose.ES256
		case elliptic.P384():
			return jose.ES384
		case elliptic.P521():
			return jose.ES512
		}
	case *rsa.PublicKey:
		if pub.N.BitLen() >= 2048 {
			return jose.RS256
		}
	}
	return ""
}

func getJSON(ctx context.Context, client *http.Client, u string, v any) error {
	if p, err := url.Parse(u); err != nil || p.Scheme != "https" || p.Host == "" {
		return fmt.Errorf("%s isn't an https URL", u)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", u, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if raw, ok := v.(*[]byte); ok {
		*raw = body
		return nil
	}
	return json.Unmarshal(body, v)
}

// Fetch discovers issuer's signing keys: its OpenID configuration, whose
// issuer must equal it exactly, then the key set at its jwks_uri.
func Fetch(ctx context.Context, client *http.Client, issuer string) (jose.JSONWebKeySet, error) {
	var conf struct {
		Issuer  string `json:"issuer"`
		JWKSURI string `json:"jwks_uri"`
	}
	if err := getJSON(ctx, client, strings.TrimRight(issuer, "/")+"/.well-known/openid-configuration", &conf); err != nil {
		return jose.JSONWebKeySet{}, fmt.Errorf("wag: discovery: %w", err)
	}
	if conf.Issuer != issuer {
		return jose.JSONWebKeySet{}, fmt.Errorf("wag: discovery: the configuration is for issuer %q", conf.Issuer)
	}
	if conf.JWKSURI == "" {
		return jose.JSONWebKeySet{}, errors.New("wag: discovery: the configuration has no jwks_uri")
	}
	var raw []byte
	if err := getJSON(ctx, client, conf.JWKSURI, &raw); err != nil {
		return jose.JSONWebKeySet{}, fmt.Errorf("wag: keys: %w", err)
	}
	return ParseKeys(raw)
}

// Issuer is a trusted issuer a grant was verified against.
type Issuer struct {
	ID, EnterpriseID uuid.UUID
	URL              string
	EnterpriseSlug   string
	Platform         string
}

// Grant is a verified grant.
type Grant struct {
	Issuer    Issuer
	AgentID   string
	Subject   string
	Workspace string
	Nickname  string
	// Scope is the grant's own scope claim (the customer's), "" for none.
	Scope   string
	JTI     string
	Expires time.Time
}

type claims struct {
	jwt.Claims
	Tenant    string `json:"tenant"`
	AudTenant string `json:"aud_tenant"`
	Workspace string `json:"workspace"`
	AgentID   string `json:"agent_id"`
	Nickname  string `json:"nickname"`
	Scope     string `json:"scope"`
}

// Options configure a Verifier.
type Options struct {
	// Audience is what a grant's aud must be: Hagane's issuer URL.
	Audience string
	// HTTP discovers and fetches keys.
	HTTP *http.Client
	// Now is the clock.
	Now func() time.Time
}

// Verifier verifies grants against the issuers in the store.
type Verifier struct {
	q   *db.Queries
	opt Options

	mu      sync.Mutex
	fetched map[uuid.UUID]time.Time // issuer: last on-demand refresh
}

// New returns a verifier on pool (hagane_app, no principal).
func New(pool *pgxpool.Pool, opt Options) *Verifier {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.HTTP == nil {
		opt.HTTP = http.DefaultClient
	}
	return &Verifier{q: db.New(pool), opt: opt, fetched: map[uuid.UUID]time.Time{}}
}

// HTTP is the client the verifier fetches keys with.
func (v *Verifier) HTTP() *http.Client { return v.opt.HTTP }

// Audience is what a grant's aud must be.
func (v *Verifier) Audience() string { return v.opt.Audience }

// UnverifiedIssuer is the iss a grant claims, to rate-limit by before
// verifying it; "" if it isn't a JWT.
func UnverifiedIssuer(assertion string) string {
	tok, err := jwt.ParseSigned(assertion, algs)
	if err != nil {
		return ""
	}
	var c jwt.Claims
	if tok.UnsafeClaimsWithoutVerification(&c) != nil {
		return ""
	}
	return c.Issuer
}

// Verify checks a grant's issuer and tenant, signature, typ, aud, times
// and aud_tenant, in that order. Refused once its issuer is known, the
// Grant it returns has the Issuer and the claims as the grant made them,
// unverified, for the refusal's signal; else it's zero.
func (v *Verifier) Verify(ctx context.Context, assertion string) (Grant, error) {
	tok, err := jwt.ParseSigned(assertion, algs)
	if err != nil {
		return Grant{}, &Error{Code: "invalid_grant", Check: "signature", Detail: "the assertion isn't a JWT Hagane accepts"}
	}
	if len(tok.Headers) != 1 {
		return Grant{}, refuse("signature", "one signature expected")
	}
	var un claims
	if err := tok.UnsafeClaimsWithoutVerification(&un); err != nil {
		return Grant{}, refuse("signature", "the claims aren't JSON")
	}

	// 1. The issuer, and its tenant.
	rows, err := v.q.AgentIssuerKeys(ctx, un.Issuer)
	if err != nil {
		return Grant{}, err
	}
	rows = trusting(rows, un.Tenant)
	if len(rows) == 0 {
		return Grant{}, refuse("issuer", "no enterprise trusts issuer %q", un.Issuer)
	}
	// 7, early, as it picks the issuer row: aud_tenant names the enterprise.
	// Several enterprises trusting one issuer need it; given, it must match.
	var row *db.AgentIssuerKeysRow
	for i := range rows {
		if un.AudTenant == "" && len(rows) == 1 || un.AudTenant != "" && strings.EqualFold(rows[i].EnterpriseSlug, un.AudTenant) {
			row = &rows[i]
		}
	}
	if row == nil {
		if un.AudTenant == "" {
			return Grant{}, refuse("aud_tenant", "several enterprises trust the issuer: aud_tenant must name one")
		}
		return Grant{}, refuse("aud_tenant", "no enterprise %q trusts the issuer", un.AudTenant)
	}

	// From here a refusal says which issuer's grant it was, and what the
	// grant claims (unverified until the signature is), for its signal.
	part := Grant{Issuer: Issuer{ID: row.ID, EnterpriseID: row.EnterpriseID, URL: un.Issuer, EnterpriseSlug: row.EnterpriseSlug,
		Platform: row.Platform}, AgentID: un.AgentID, Subject: un.Subject, Workspace: un.Workspace, Scope: un.Scope}

	// 2. The signature, by the key kid names, with its own alg.
	h := tok.Headers[0]
	c, found, err := verifyWith(tok, row.Jwks, h)
	if err == nil && !found && !row.Pasted && v.refreshNow(row.ID) {
		if keys, ferr := v.refresh(ctx, row.ID, un.Issuer); ferr == nil {
			c, found, err = verifyWith(tok, keys, h)
		}
	}
	if err != nil {
		return part, err
	}
	if !found {
		return part, refuse("signature", "no key %q of the issuer's", h.KeyID)
	}

	// 3. typ.
	if typ, _ := h.ExtraHeaders["typ"].(string); typ != Type {
		return part, refuse("typ", "typ must be %s", Type)
	}
	// 4. aud: exactly Hagane's issuer, alone.
	if len(c.Audience) != 1 || c.Audience[0] != v.opt.Audience {
		return part, refuse("aud", "aud must be %s alone", v.opt.Audience)
	}
	// 5. Times.
	now := v.opt.Now()
	if c.Expiry == nil || c.IssuedAt == nil {
		return part, refuse("time", "a grant needs iat and exp")
	}
	exp, iat := c.Expiry.Time(), c.IssuedAt.Time()
	if c.NotBefore != nil && now.Add(Skew).Before(c.NotBefore.Time()) {
		return part, refuse("time", "the grant isn't valid yet")
	}
	if now.Add(-Skew).After(exp) {
		return part, refuse("time", "the grant has expired")
	}
	if exp.Sub(iat) > MaxLifetime {
		return part, refuse("time", "a grant may live at most %s", MaxLifetime)
	}
	if c.AgentID == "" || len(c.AgentID) > 255 {
		return part, refuse("binding", "the grant names no agent_id")
	}
	if c.ID == "" || len(c.ID) > 255 {
		return part, refuse("jti", "the grant has no jti")
	}
	return Grant{
		Issuer:  Issuer{ID: row.ID, EnterpriseID: row.EnterpriseID, URL: un.Issuer, EnterpriseSlug: row.EnterpriseSlug, Platform: row.Platform},
		AgentID: c.AgentID, Subject: c.Subject, Workspace: c.Workspace, Nickname: c.Nickname, Scope: c.Scope,
		JTI: c.ID, Expires: exp,
	}, nil
}

// trusting keeps the rows whose tenant the grant's matches: an issuer
// with a tenant needs the grant to carry it.
func trusting(rows []db.AgentIssuerKeysRow, tenant string) []db.AgentIssuerKeysRow {
	out := rows[:0:0]
	for _, r := range rows {
		if r.Tenant == "" || r.Tenant == tenant {
			out = append(out, r)
		}
	}
	return out
}

// verifyWith verifies tok with keys' key named by h's kid; found says
// there was one.
func verifyWith(tok *jwt.JSONWebToken, keys []byte, h jose.Header) (claims, bool, error) {
	var set jose.JSONWebKeySet
	if err := json.Unmarshal(keys, &set); err != nil {
		return claims{}, false, nil
	}
	for _, k := range set.Key(h.KeyID) {
		if keyAlg(k) == "" || jose.SignatureAlgorithm(h.Algorithm) != keyAlg(k) {
			return claims{}, true, refuse("signature", "alg %s isn't the key's", h.Algorithm)
		}
		var c claims
		if err := tok.Claims(k.Key, &c); err != nil {
			return claims{}, true, refuse("signature", "bad signature")
		}
		return c, true, nil
	}
	return claims{}, false, nil
}

// refreshNow rate-limits on-demand refreshes (an unknown kid, as when the
// issuer has just rotated its keys) to one a minute per issuer.
func (v *Verifier) refreshNow(id uuid.UUID) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.opt.Now()
	if now.Sub(v.fetched[id]) < time.Minute {
		return false
	}
	v.fetched[id] = now
	return true
}

// refresh fetches issuer id's keys and stores them, or why it couldn't.
func (v *Verifier) refresh(ctx context.Context, id uuid.UUID, issuer string) ([]byte, error) {
	fctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	keys, ferr := Fetch(fctx, v.opt.HTTP, issuer)
	arg := db.AgentIssuerStoreParams{ID: id, At: v.opt.Now().UTC()}
	if ferr != nil {
		arg.Err = ferr.Error()
	} else {
		arg.Jwks, _ = json.Marshal(keys)
	}
	if err := v.q.AgentIssuerStore(ctx, arg); err != nil {
		return nil, err
	}
	return arg.Jwks, ferr
}

// Refresh fetches the keys that are due (every KeyTTL, or after a
// failure) and returns how many issuers it updated. It also forgets jtis
// past their grant's expiry and wag credentials a week past theirs.
func (v *Verifier) Refresh(ctx context.Context) (int, error) {
	now := v.opt.Now().UTC()
	if _, err := v.q.WagGC(ctx, now); err != nil {
		return 0, err
	}
	rows, err := v.q.AgentIssuersDue(ctx, now)
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, r := range rows {
		if _, err := v.refresh(ctx, r.ID, r.Issuer); err == nil {
			n++
		} else if !strings.HasPrefix(err.Error(), "wag:") {
			errs = append(errs, err)
		}
	}
	return n, errors.Join(errs...)
}
