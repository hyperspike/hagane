package security

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	portalpkg "github.com/hyperspike/hagane/internal/codeboard/portal"
	"github.com/hyperspike/hagane/internal/codeboard/portal/apigen"
	"github.com/hyperspike/hagane/internal/codeboard/server"
)

const (
	pbase = "/portal"
	// apiCSP is the policy every API response carries: JSON is never a
	// document, so it may load nothing.
	apiCSP = "default-src 'none'; frame-ancestors 'none'; base-uri 'none'"
)

// servePortal runs the full server with the portal and returns its URL.
func (w *world) servePortal(cfg portalpkg.Config) string {
	w.t.Helper()
	cfg.RatePerSecond = -1
	if cfg.LoginRatePerMinute == 0 {
		cfg.LoginRatePerMinute = -1
	}
	srv := httptest.NewServer(server.New(server.Options{Pool: w.db.App, Search: w.srch, RatePerSecond: -1, Portal: cfg, Logger: testLogger()}))
	w.t.Cleanup(srv.Close)
	return srv.URL
}

// pbrowser is a minimal browser: it keeps cookies, never follows redirects
// by itself (tests read the Location), remembers the latest CSRF token of a
// sign-in form, and after sign-in the session's CSRF token from the API.
// Every response from the JSON API is validated against api/openapi.yaml.
type pbrowser struct {
	t    *testing.T
	base string // server URL
	pb   string // portal base path: "/portal", or "" at the root
	c    *http.Client
	csrf string
}

type resp struct {
	Status int
	Body   string
	Header http.Header
}

func newPBrowser(t *testing.T, base string) *pbrowser {
	return newPBrowserAt(t, base, pbase)
}

// newPBrowserAt is a browser for a portal mounted at basePath ("/" or "").
func newPBrowserAt(t *testing.T, base, basePath string) *pbrowser {
	jar, _ := cookiejar.New(nil)
	return &pbrowser{t: t, base: base, pb: strings.TrimRight(basePath, "/"),
		c: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

var csrfField = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

func (b *pbrowser) apiRoot() string { return b.pb + portalpkg.APIPrefix }

func (b *pbrowser) do(req *http.Request) resp {
	b.t.Helper()
	r, err := b.c.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer func() { _ = r.Body.Close() }()
	body, _ := io.ReadAll(r.Body)
	if strings.HasPrefix(r.Header.Get("Content-Type"), "text/html") {
		if m := csrfField.FindSubmatch(body); m != nil {
			b.csrf = string(m[1])
		}
	}
	if strings.HasPrefix(req.URL.Path, b.apiRoot()+"/") {
		b.checkAPIResponse(req, r, body)
	}
	return resp{r.StatusCode, string(body), r.Header}
}

// storedReport says whether r is a stored graph report, the one API
// response a browser may keep: privately, revalidated by its ETag on each use
// (docs/decisions/code-graph-report.md, "Stored reports and caching").
func storedReport(path string, r *http.Response) bool {
	return (path == "/graph/report" || path == "/graph/report/markdown") && r.Header.Get("ETag") != "" &&
		(r.StatusCode == http.StatusOK || r.StatusCode == http.StatusNotModified)
}

// checkAPIResponse applies the checks every API response must pass: the
// contract, JSON (or a declared download), and the API's security headers.
func (b *pbrowser) checkAPIResponse(req *http.Request, r *http.Response, body []byte) {
	b.t.Helper()
	if csp := r.Header.Get("Content-Security-Policy"); csp != apiCSP {
		b.t.Errorf("%s %s: CSP %q, want %q", req.Method, req.URL.Path, csp, apiCSP)
	}
	cache := "no-store"
	if storedReport(strings.TrimPrefix(req.URL.Path, b.apiRoot()), r) {
		cache = "private, no-cache"
	}
	for h, want := range map[string]string{"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Cache-Control": cache} {
		if got := r.Header.Get(h); got != want {
			b.t.Errorf("%s %s: %s = %q, want %q", req.Method, req.URL.Path, h, got, want)
		}
	}
	validateContract(b.t, req, strings.TrimPrefix(req.URL.Path, b.apiRoot()), r.StatusCode, r.Header, body)
}

func (b *pbrowser) get(path string) resp {
	b.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, b.base+path, nil)
	return b.do(req)
}

// post submits a form. A "csrf" value is added from the last sign-in form
// or session unless the form sets one (use "-" to omit it).
func (b *pbrowser) post(path string, form url.Values, hdr ...string) resp {
	b.t.Helper()
	if form == nil {
		form = url.Values{}
	}
	switch form.Get("csrf") {
	case "":
		form.Set("csrf", b.csrf)
	case "-":
		form.Del("csrf")
	}
	req, _ := http.NewRequest(http.MethodPost, b.base+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	setHeaders(req, hdr)
	return b.do(req)
}

// setHeaders sets header name/value pairs; a value of "-" removes it.
func setHeaders(req *http.Request, hdr []string) {
	for i := 0; i+1 < len(hdr); i += 2 {
		if hdr[i+1] == "-" {
			req.Header.Del(hdr[i])
		} else {
			req.Header.Set(hdr[i], hdr[i+1])
		}
	}
}

// api calls the JSON API: path is below <base>/api/v1 ("/session"). A
// non-nil body is sent as JSON (a string or []byte is sent as is). A
// state-changing request carries the session's CSRF token in X-CSRF-Token;
// Origin is not set. hdr are name/value pairs that override these ("-"
// removes a header).
func (b *pbrowser) api(method, path string, body any, hdr ...string) resp {
	b.t.Helper()
	var rd io.Reader
	switch v := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(v)
	case []byte:
		rd = bytes.NewReader(v)
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			b.t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, b.base+b.apiRoot()+path, rd)
	if rd != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if method != http.MethodGet && method != http.MethodHead && b.csrf != "" {
		req.Header.Set("X-CSRF-Token", b.csrf)
	}
	setHeaders(req, hdr)
	return b.do(req)
}

func (b *pbrowser) apiGet(path string, hdr ...string) resp {
	b.t.Helper()
	return b.api(http.MethodGet, path, nil, hdr...)
}

// decode parses a JSON response, failing the test if it does not parse.
func decode[T any](t *testing.T, r resp) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(r.Body), &v); err != nil {
		t.Fatalf("decode %T from %d %q: %v", v, r.Status, clipBody(r.Body), err)
	}
	return v
}

func clipBody(s string) string {
	if len(s) > 400 {
		return s[:400] + "…"
	}
	return s
}

// apiErrorOf decodes an Error body.
func apiErrorOf(t *testing.T, r resp) apigen.Error {
	t.Helper()
	return decode[apigen.Error](t, r)
}

// wantAPIError checks the status and the stable error code.
func wantAPIError(t *testing.T, what string, r resp, status int, code apigen.ErrorError) {
	t.Helper()
	if r.Status != status {
		t.Errorf("%s: status %d, want %d (%s)", what, r.Status, status, clipBody(r.Body))
		return
	}
	if e := apiErrorOf(t, r); e.Error != code {
		t.Errorf("%s: error %q, want %q (%s)", what, e.Error, code, e.Message)
	}
}

// login signs in with a personal access token through the real form.
func (b *pbrowser) login(token string) resp {
	b.t.Helper()
	b.get(b.pb + "/login")
	return b.post(b.pb+"/login/token", url.Values{"token": {token}})
}

// loadSession reads the session (and its CSRF token) from the API.
func (b *pbrowser) loadSession() apigen.SessionInfo {
	b.t.Helper()
	r := b.apiGet("/session")
	if r.Status != http.StatusOK {
		b.t.Fatalf("GET session: %d %s", r.Status, r.Body)
	}
	s := decode[apigen.SessionInfo](b.t, r)
	b.csrf = s.Csrf
	return s
}

func (w *world) browser(url string, p memory.Principal) *pbrowser {
	w.t.Helper()
	return w.browserAt(url, pbase, p)
}

func (w *world) browserAt(url, basePath string, p memory.Principal) *pbrowser {
	w.t.Helper()
	b := newPBrowserAt(w.t, url, basePath)
	r := b.login(w.token(p))
	if r.Status != http.StatusSeeOther {
		w.t.Fatalf("sign-in as %s: %d %s", p.DisplayName, r.Status, r.Body)
	}
	if s := b.loadSession(); s.Csrf == "" || s.AuthMethod != apigen.Session || s.Principal.Id != p.ID {
		w.t.Fatalf("session after sign-in as %s: %+v", p.DisplayName, s)
	}
	return b
}

// --- JSON views ---------------------------------------------------------------

// scopePage loads GET /scope/memories, failing unless it answers 200.
func (b *pbrowser) scopePage(scope string, query ...string) apigen.ScopePage {
	b.t.Helper()
	r := b.apiGet("/scope/memories?" + scopeQuery(scope, query...))
	if r.Status != http.StatusOK {
		b.t.Fatalf("scope page %s: %d %s", scope, r.Status, r.Body)
	}
	return decode[apigen.ScopePage](b.t, r)
}

// scopeQuery builds "scope=<scope>&k=v...".
func scopeQuery(scope string, kv ...string) string {
	v := url.Values{"scope": {scope}}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	return v.Encode()
}

func (b *pbrowser) memoryPage(id string) apigen.MemoryPage {
	b.t.Helper()
	r := b.apiGet("/memories/" + id)
	if r.Status != http.StatusOK {
		b.t.Fatalf("memory %s: %d %s", id, r.Status, r.Body)
	}
	return decode[apigen.MemoryPage](b.t, r)
}

// action posts a review action and decodes its result, failing unless 200.
func (b *pbrowser) action(path string, body any) apigen.ActionResult {
	b.t.Helper()
	r := b.api(http.MethodPost, path, body)
	if r.Status != http.StatusOK {
		b.t.Fatalf("POST %s: %d %s", path, r.Status, r.Body)
	}
	return decode[apigen.ActionResult](b.t, r)
}

func cardTitles(cs []apigen.MemoryCard) []string {
	out := []string{}
	for _, c := range cs {
		out = append(out, c.Title)
	}
	sort.Strings(out)
	return out
}

// ownTitles and inheritedTitles are the memory titles a scope page lists
// on each tab, sorted.
func ownTitles(pg apigen.ScopePage) []string { return cardTitles(pg.Own) }

func inheritedTitles(pg apigen.ScopePage) []string {
	var all []apigen.MemoryCard
	for _, g := range pg.Inherited {
		all = append(all, g.Memories...)
	}
	return cardTitles(all)
}

func hitTitles(s apigen.SearchPage) []string {
	out := []string{}
	for _, h := range s.Results {
		out = append(out, h.Title)
	}
	sort.Strings(out)
	return out
}

func (r resp) has(s string) bool { return strings.Contains(r.Body, s) }

func testLogger() *slog.Logger {
	if os.Getenv("CODEBOARD_E2E") != "" {
		return slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	return slog.New(slog.DiscardHandler)
}
