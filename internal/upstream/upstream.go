// Package upstream reaches the registries a package proxy pulls through:
// Docker Hub, GHCR or any OCI registry, and npm, PyPI and Maven
// registries (docs/design/dependency-proxy.md §3, §11).
//
// Every request goes through an egress client (internal/egress), which
// refuses private addresses on the address actually dialled and follows no
// redirects. This client follows a few itself, as registries serve blobs
// from a CDN, each hop through the same checks: never from https to http,
// and without the Authorization header once the host changes. It answers
// a 401 once, with Basic credentials or a bearer token from the realm the
// upstream names, as Docker Hub's token auth has it. Tokens are kept in
// memory, never in Valkey (docs/design/caching.md, rule 5).
package upstream

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/hyperspike/hagane/internal/metrics"
)

const (
	maxRedirects = 5
	maxToken     = 64 << 10
	tokenMargin  = 30 * time.Second
	maxTokens    = 4096
)

// Remote is an upstream as configured: its address and its credentials, in
// the clear.
type Remote struct {
	// ID keys the token cache: the upstream's row.
	ID       string
	URL      *url.URL
	Username string
	Password string
	// Preemptive sends the credentials with the first request, as npm,
	// pip and Maven do with theirs: Basic with a username, or the password
	// as a bearer token without one. To the upstream's own host only.
	Preemptive bool
}

// Client reaches upstreams.
type Client struct {
	// HTTP is an egress client: it must follow no redirects, and refuse the
	// addresses it shouldn't reach.
	HTTP *http.Client
	// Insecure takes http addresses too, for tests.
	Insecure bool
	// Format labels the metrics: oci, npm, …
	Format string
	// Now is the clock tokens expire by; time.Now by default.
	Now func() time.Time

	mu     sync.Mutex
	tokens map[string]token
}

type token struct {
	value   string
	expires time.Time
}

// RefusedError is a request this client wouldn't make: an address the
// egress rules refuse, a redirect to http, a realm that isn't https.
type RefusedError struct{ Why string }

func (e *RefusedError) Error() string { return "upstream: refused: " + e.Why }

// Refused says err is a RefusedError.
func Refused(err error) bool {
	var r *RefusedError
	return errors.As(err, &r)
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Count counts a request of kind's result where the caller decides it, such
// as bytes that didn't match their digest.
func (c *Client) Count(kind, result string) { metrics.UpstreamRequest(c.Format, kind, result) }

// Do makes the request method of path, below rm's address, with head. kind
// labels it in the metrics (manifest, blob, …); scope is what to ask a
// token for, if the upstream asks for one. The answer is the upstream's
// last, whatever its status; the caller closes it.
func (c *Client) Do(ctx context.Context, rm Remote, kind, method, path string, head http.Header, scope string) (*http.Response, error) {
	u := *rm.URL
	u.Path, u.RawPath = strings.TrimSuffix(u.Path, "/")+path, ""
	return c.DoURL(ctx, rm, kind, method, &u, head, scope)
}

// DoURL is Do of an address the upstream gave, such as a PyPI file's on
// another host: the same rules apply, and the credentials go only to rm's
// own host.
func (c *Client) DoURL(ctx context.Context, rm Remote, kind, method string, u *url.URL, head http.Header, scope string) (*http.Response, error) {
	var res *http.Response
	var err error
	if u.Scheme != "https" && !(c.Insecure && u.Scheme == "http") {
		err = &RefusedError{Why: "an address that isn't https: " + u.Scheme + "://" + u.Host}
	} else {
		res, err = c.do(ctx, rm, kind, method, u, head, scope)
	}
	switch {
	case Refused(err):
		c.Count(kind, "refused")
	case err != nil:
		c.Count(kind, "error")
	case res.StatusCode == http.StatusNotFound:
		c.Count(kind, "not_found")
	case res.StatusCode >= 400:
		c.Count(kind, "error")
	default:
		c.Count(kind, "ok")
	}
	return res, err
}

func (c *Client) do(ctx context.Context, rm Remote, kind, method string, u *url.URL, head http.Header, scope string) (*http.Response, error) {
	key := tokenKey(rm, scope)
	auth := c.cached(key)
	switch {
	case !rm.Preemptive || rm.Password == "" && rm.Username == "":
	case rm.Username != "":
		auth = basic(rm)
	default:
		auth = "Bearer " + rm.Password
	}
	res, err := c.follow(ctx, rm.URL, method, u, head, auth)
	if err != nil || res.StatusCode != http.StatusUnauthorized {
		return res, err
	}
	scheme, params := challenge(res.Header.Get("WWW-Authenticate"))
	switch {
	case scheme == "bearer":
		tok, err := c.token(ctx, rm, kind, params, scope)
		if err != nil {
			_ = res.Body.Close()
			return nil, err
		}
		c.keep(key, tok)
		auth = "Bearer " + tok.value
	case scheme == "basic" && rm.Username != "":
		auth = basic(rm)
	default:
		return res, nil
	}
	_ = res.Body.Close()
	return c.follow(ctx, rm.URL, method, u, head, auth)
}

// follow makes the request, following redirects by the rules above.
func (c *Client) follow(ctx context.Context, origin *url.URL, method string, u *url.URL, head http.Header, auth string) (*http.Response, error) {
	for hop := 0; ; hop++ {
		req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
		if err != nil {
			return nil, err
		}
		if head != nil {
			req.Header = head.Clone()
		}
		if auth != "" && strings.EqualFold(u.Host, origin.Host) {
			req.Header.Set("Authorization", auth)
		}
		res, err := c.HTTP.Do(req)
		if err != nil {
			if strings.Contains(err.Error(), "egress:") {
				return nil, &RefusedError{Why: err.Error()}
			}
			return nil, err
		}
		switch res.StatusCode {
		case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		default:
			return res, nil
		}
		loc := res.Header.Get("Location")
		_ = res.Body.Close()
		if hop >= maxRedirects {
			return nil, &RefusedError{Why: "too many redirects"}
		}
		next, err := u.Parse(loc)
		if err != nil || loc == "" {
			return nil, fmt.Errorf("upstream: a redirect to %q", loc)
		}
		if next.Scheme != "https" && !(next.Scheme == "http" && c.Insecure && u.Scheme == "http") {
			return nil, &RefusedError{Why: "a redirect to " + next.Scheme + "://" + next.Host + " from " + u.Scheme}
		}
		u = next
	}
}

// token is a bearer token for scope from the realm the upstream named.
func (c *Client) token(ctx context.Context, rm Remote, kind string, params map[string]string, scope string) (token, error) {
	realm, err := url.Parse(params["realm"])
	if err != nil || realm.Host == "" {
		c.Count("token", "error")
		return token{}, fmt.Errorf("upstream: a token realm of %q", params["realm"])
	}
	if realm.Scheme != "https" && !(c.Insecure && realm.Scheme == "http") {
		c.Count("token", "refused")
		return token{}, &RefusedError{Why: "a token realm that isn't https"}
	}
	q := realm.Query()
	if s := params["service"]; s != "" {
		q.Set("service", s)
	}
	if s := params["scope"]; s != "" {
		scope = s
	}
	if scope != "" {
		q.Set("scope", scope)
	}
	realm.RawQuery = q.Encode()
	head := http.Header{}
	if rm.Username != "" {
		head.Set("Authorization", basic(rm))
	}
	// The realm is its own origin: the credentials go to it, as the
	// upstream asked, and not on to where it may redirect.
	res, err := c.follow(ctx, realm, http.MethodGet, realm, nil, head.Get("Authorization"))
	if err != nil {
		c.Count("token", map[bool]string{true: "refused", false: "error"}[Refused(err)])
		return token{}, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		c.Count("token", "error")
		return token{}, fmt.Errorf("upstream: the token realm answered %s", res.Status)
	}
	var out struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxToken)).Decode(&out); err != nil {
		c.Count("token", "error")
		return token{}, fmt.Errorf("upstream: the token realm's answer: %w", err)
	}
	t := token{value: out.Token}
	if t.value == "" {
		t.value = out.AccessToken
	}
	if t.value == "" {
		c.Count("token", "error")
		return token{}, errors.New("upstream: the token realm gave no token")
	}
	if out.ExpiresIn <= 0 {
		out.ExpiresIn = 60 // the protocol's default
	}
	t.expires = c.now().Add(time.Duration(out.ExpiresIn)*time.Second - tokenMargin)
	c.Count("token", "ok")
	return t, nil
}

func (c *Client) cached(key string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t, ok := c.tokens[key]; ok && c.now().Before(t.expires) {
		return "Bearer " + t.value
	}
	return ""
}

func (c *Client) keep(key string, t token) {
	if !c.now().Before(t.expires) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tokens == nil || len(c.tokens) >= maxTokens {
		c.tokens = map[string]token{}
	}
	c.tokens[key] = t
}

// tokenKey is a token's key: the upstream, its credentials as they are
// now, and the scope.
func tokenKey(rm Remote, scope string) string {
	h := sha256.Sum256([]byte(rm.ID + "\x00" + rm.URL.String() + "\x00" + rm.Username + "\x00" + rm.Password + "\x00" + scope))
	return hex.EncodeToString(h[:])
}

func basic(rm Remote) string {
	r := http.Request{Header: http.Header{}}
	r.SetBasicAuth(rm.Username, rm.Password)
	return r.Header.Get("Authorization")
}

// challenge parses a WWW-Authenticate header: its scheme, lower case, and
// its parameters.
func challenge(h string) (string, map[string]string) {
	scheme, rest, _ := strings.Cut(strings.TrimSpace(h), " ")
	params := map[string]string{}
	for rest = strings.TrimSpace(rest); rest != ""; {
		k, v, ok := strings.Cut(rest, "=")
		if !ok {
			break
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		if strings.HasPrefix(v, `"`) {
			end := strings.Index(v[1:], `"`)
			if end < 0 {
				break
			}
			params[k], rest = v[1:1+end], v[2+end:]
		} else {
			val, after, _ := strings.Cut(v, ",")
			params[k], rest = strings.TrimSpace(val), after
		}
		rest = strings.TrimLeft(strings.TrimSpace(rest), ",")
		rest = strings.TrimSpace(rest)
	}
	return strings.ToLower(scheme), params
}
