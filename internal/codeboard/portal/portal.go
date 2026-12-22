// Package portal is the Codeboard web portal: the Vue web UI
// (internal/webui), the JSON API it calls (api/openapi.yaml, mounted at
// <base>/api/v1), and the server-rendered sign-in pages. It is an adapter
// over internal/memory, internal/search and internal/codegraph, like the
// MCP adapter: every request runs in the signed-in principal's transaction
// (so row-level security decides what exists), and the portal never reads
// tables itself except its own session tables. See docs/decisions/portal.md
// and docs/decisions/web-ui.md.
package portal

import (
	"context"
	"crypto/subtle"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/agents"
	"github.com/hyperspike/hagane/internal/codeboard/auth"
	"github.com/hyperspike/hagane/internal/codeboard/auth/oauth"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/ratelimit"
	"github.com/hyperspike/hagane/internal/codeboard/search"
	"github.com/hyperspike/hagane/internal/codeboard/signals"
	"github.com/hyperspike/hagane/internal/codeboard/sourcepolicy"
	"github.com/hyperspike/hagane/internal/codeboard/telemetry"
)

//go:embed templates/*.html static/* public/*.html
var assets embed.FS

// SSO is the part of the OAuth facade the portal uses to sign people in and
// to connect SSO. Nil means solo mode (token sign-in only).
type SSO interface {
	Providers() []oauth.ProviderInfo
	PortalAuthURL(provider, state, nonce, verifier string, forceLogin bool) (string, error)
	PortalExchange(ctx context.Context, provider, code, verifier, nonce string) (auth.ExternalIdentity, error)
	PortalResolve(ctx context.Context, provider string, id auth.ExternalIdentity) (auth.ExternalIdentityResult, error)
	Origins() []string
	Ready() error
}

// Config is the portal's deployment configuration.
type Config struct {
	// BasePath is where the portal is mounted: "/portal" by default, "/"
	// for the root of its own hostname.
	BasePath string
	// PublicURL is the origin people use (https://memory.example.com). It
	// sets the Secure cookie attribute and the Origin check. Empty (local
	// development) trusts the request's Host header and uses insecure
	// cookies.
	PublicURL string
	// IdleTimeout ends a session unused for this long (default 30m);
	// AbsoluteTimeout ends it regardless (default 12h).
	IdleTimeout, AbsoluteTimeout time.Duration
	// SourceSchemes are extra URL schemes allowed in links, beside https,
	// http and mailto (for example "jira").
	SourceSchemes []string
	// FormActionOrigins and CSPExtra extend the Content-Security-Policy.
	// Upstream identity provider origins are added automatically.
	FormActionOrigins []string
	CSPExtra          string
	// RatePerSecond and Burst limit requests per session (defaults 10/s,
	// burst 40); a negative rate disables the limit.
	RatePerSecond float64
	Burst         int
	// LoginRatePerMinute limits sign-in attempts per client address (default
	// 12, burst 10); negative disables the limit.
	LoginRatePerMinute int
	// TokenSignIn selects who may sign in with a personal access token:
	//   "auto" (default): solo mode only (no SSO configured). With SSO,
	//     nobody: SSO policy (MFA, domain and group rules, deprovisioning)
	//     cannot be bypassed.
	//   "owner": additionally, with SSO, the organization owner while they
	//     have no linked SSO identity. This is how the owner reaches
	//     Connect SSO; it closes by itself once they have linked one.
	//   "all": with SSO, any human without a linked identity (discouraged).
	//   "off": never.
	TokenSignIn string
	// ExportMaxNodes bounds graph exports (codegraph.DefaultExportMaxNodes
	// when zero).
	ExportMaxNodes int
	// The live activity stream (GET <base>/api/v1/signals/stream):
	// StreamHeartbeat is its heartbeat and session re-check interval
	// (default 25 s, under common proxy idle timeouts); StreamLifetime ends
	// each stream so the browser reconnects (default 10 minutes);
	// MaxStreamsPerSession bounds the streams one session holds at once
	// (default 4).
	StreamHeartbeat      time.Duration
	StreamLifetime       time.Duration
	MaxStreamsPerSession int
}

// Validate rejects settings that would otherwise silently fall back.
func (c Config) Validate() error {
	switch c.TokenSignIn {
	case "", "auto", "owner", "all", "off":
	default:
		return fmt.Errorf("portal token sign-in %q must be auto, owner, all or off", c.TokenSignIn)
	}
	if c.BasePath != "" && c.BasePath != "/" && (!strings.HasPrefix(c.BasePath, "/") || strings.ContainsAny(c.BasePath, "?#\"'<> ")) {
		return fmt.Errorf("portal base path %q must start with / and contain no special characters", c.BasePath)
	}
	return nil
}

// Options carries the portal's dependencies.
type Options struct {
	Config Config
	Pool   *pgxpool.Pool
	Memory *memory.Service
	Search *search.Service
	Graphs *codegraph.Service // nil: no graph endpoints
	// Source serves the decision-import switch; nil: no switch.
	Source *sourcepolicy.Service
	// Findings serves the style-findings switch; nil: no switch.
	Findings      *findings.Service
	Agents        *agents.Service  // nil: no agent endpoints
	Signals       *signals.Service // nil: no delivery status
	Hub           *signals.Hub     // nil: no live stream
	Identities    *auth.Identities
	PATs          *auth.PATs
	Failures      *auth.FailureAuditor
	SSO           SSO
	Logger        *slog.Logger
	Now           func() time.Time
	ServerVersion string
}

// Portal serves the web UI.
type Portal struct {
	cfg      Config
	base     string
	secure   bool
	origin   string
	o        Options
	sess     *sessions
	render   *renderer
	pages    map[string]*template.Template
	limiter  *ratelimit.Limiter
	loginLim *ratelimit.Limiter
	log      *slog.Logger
	csp      string
	spaCSP   string
	spa      *spa
	api      http.Handler
	streams  *liveStreams
}

// New builds the portal.
func New(o Options) (*Portal, error) {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	c := o.Config
	if err := c.Validate(); err != nil {
		return nil, err
	}
	switch c.BasePath {
	case "":
		c.BasePath = "/portal"
	case "/":
		c.BasePath = ""
	}
	c.BasePath = strings.TrimRight(c.BasePath, "/")
	if c.BasePath != "" && (!strings.HasPrefix(c.BasePath, "/") || strings.ContainsAny(c.BasePath, "?#\"'<> ")) {
		return nil, fmt.Errorf("portal base path %q must start with / and contain no special characters", c.BasePath)
	}
	if c.IdleTimeout <= 0 {
		c.IdleTimeout = 30 * time.Minute
	}
	if c.AbsoluteTimeout <= 0 {
		c.AbsoluteTimeout = 12 * time.Hour
	}
	if c.StreamHeartbeat <= 0 {
		c.StreamHeartbeat = 25 * time.Second
	}
	if c.StreamLifetime <= 0 {
		c.StreamLifetime = 10 * time.Minute
	}
	if c.MaxStreamsPerSession <= 0 {
		c.MaxStreamsPerSession = 4
	}
	rate, burst := c.RatePerSecond, c.Burst
	switch {
	case rate == 0:
		rate = 10
	case rate < 0:
		rate = 0
	}
	if burst == 0 {
		burst = 40
	}
	loginRate := float64(c.LoginRatePerMinute) / 60
	switch {
	case c.LoginRatePerMinute == 0:
		loginRate = 0.2
	case c.LoginRatePerMinute < 0:
		loginRate = 0
	}
	p := &Portal{cfg: c, base: c.BasePath, o: o, log: o.Logger, render: newRenderer(c.SourceSchemes),
		limiter: ratelimit.New(rate, burst), loginLim: ratelimit.New(loginRate, 10), streams: newLiveStreams(),
		sess: &sessions{pool: o.Pool, idle: c.IdleTimeout, absolute: c.AbsoluteTimeout, now: o.Now}}
	if c.PublicURL != "" {
		u, err := url.Parse(c.PublicURL)
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
			return nil, fmt.Errorf("portal public URL %q is not a valid origin", c.PublicURL)
		}
		p.origin = u.Scheme + "://" + u.Host
		p.secure = u.Scheme == "https"
	}
	p.csp, p.spaCSP = p.buildCSP(), p.buildSPACSP()
	if err := p.parseTemplates(); err != nil {
		return nil, err
	}
	ui, err := newSPA(p.base)
	if err != nil {
		return nil, err
	}
	p.spa, p.api = ui, p.apiHandler()
	return p, nil
}

func (p *Portal) buildCSP() string {
	form := []string{"'self'"}
	form = append(form, p.cfg.FormActionOrigins...)
	if p.o.SSO != nil {
		// Browsers apply form-action to the redirect that follows a form
		// submission, and sign-in redirects to the identity provider.
		form = append(form, p.o.SSO.Origins()...)
	}
	csp := "default-src 'none'; style-src 'self'; img-src 'self'; font-src 'self'; frame-ancestors 'none'; base-uri 'none'; " +
		"form-action " + strings.Join(form, " ")
	if p.cfg.CSPExtra != "" {
		csp += "; " + p.cfg.CSPExtra
	}
	return csp
}

// Start launches the periodic cleanup of expired sessions.
func (p *Portal) Start(ctx context.Context) {
	go func() {
		t := time.NewTicker(10 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				p.sess.sweep(ctx)
			}
		}
	}()
}

// BasePath returns the mount path ("" for the root).
func (p *Portal) BasePath() string { return p.base }

// Register mounts the portal on mux.
func (p *Portal) Register(mux *http.ServeMux) {
	h := func(pattern string, fn http.HandlerFunc) { mux.Handle(pattern, p.wrap(fn)) }
	b := p.base
	h("GET "+b+"/static/{file}", p.static)
	h("GET "+b+"/login", p.loginPage)
	h("POST "+b+"/login/token", p.loginToken)
	h("POST "+b+"/login/sso/{provider}", p.loginSSO)
	h("POST "+b+"/logout", p.authed(p.logout))
	h("POST "+b+"/account/link/{provider}", p.authed(p.linkSSO))
	// By method, so these patterns are more specific than the UI's "GET /".
	for _, m := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
		mux.Handle(m+" "+b+APIPrefix+"/", p.api)
	}
	if b != "" {
		h("GET "+b, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, b+"/", http.StatusFound) })
	}
	// Everything else under the base path: the web UI for GET, and the same
	// not-found page as hidden things for any other method.
	h("GET "+b+"/", p.serveSPA)
	h(b+"/", func(w http.ResponseWriter, r *http.Request) { p.notFound(w, r) })
}

// --- request plumbing ----------------------------------------------------

// wrap applies headers, panic recovery and the global per-client limit.
func (p *Portal) wrap(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				p.log.Error("portal panic", "panic", fmt.Sprint(rec), "request_id", memory.RequestID(r.Context()))
				p.errorPage(w, r, http.StatusInternalServerError, "Something went wrong", "The request failed. Quote the request ID if you report it.")
			}
		}()
		p.securityHeaders(w)
		next(w, r)
	})
}

func (p *Portal) securityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Security-Policy", p.csp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	// not no-referrer: browsers send "Origin: null" on same-origin form posts
	// under that policy, which the Origin check would have to accept.
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	h.Set("Cache-Control", "no-store")
	if p.secure {
		h.Set("Strict-Transport-Security", "max-age=31536000")
	}
}

func (p *Portal) cookieName() string {
	if p.secure {
		return "__Secure-cb_portal"
	}
	return "cb_portal"
}

func (p *Portal) cookiePath() string {
	if p.base == "" {
		return "/"
	}
	return p.base
}

func (p *Portal) setCookie(w http.ResponseWriter, name, value, path string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: path, MaxAge: maxAge, //nolint:gosec // G124: Secure is configurable for plain-HTTP development
		HttpOnly: true, Secure: p.secure, SameSite: http.SameSiteLaxMode})
}

func (p *Portal) clearSessionCookie(w http.ResponseWriter) {
	p.setCookie(w, p.cookieName(), "", p.cookiePath(), -1)
}

// authed requires a live session and a principal that is still enabled,
// then enforces CSRF on state-changing methods.
func (p *Portal) authed(next func(http.ResponseWriter, *http.Request, *req) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ck, err := r.Cookie(p.cookieName())
		if err != nil {
			p.toLogin(w, r)
			return
		}
		sess, err := p.sess.lookup(r.Context(), ck.Value)
		if err != nil {
			if !errors.Is(err, ErrNoSession) {
				p.log.Error("session lookup", "err", err)
			}
			p.clearSessionCookie(w)
			p.toLogin(w, r)
			return
		}
		if ok, wait := p.limiter.Allow(sess.Hash); !ok {
			w.Header().Set("Retry-After", fmt.Sprint(int(wait.Seconds())+1))
			p.errorPage(w, r, http.StatusTooManyRequests, "Slow down", "Too many requests. Wait a moment and try again.")
			return
		}
		pr, err := p.o.Identities.Principal(r.Context(), sess.Principal)
		if err != nil {
			// Disabled or removed principal: end the session.
			_ = p.sess.revoke(r.Context(), sess.Hash)
			p.clearSessionCookie(w)
			p.toLogin(w, r)
			return
		}
		pr.AuthMethod = memory.AuthPortal
		pr.OrgID = p.sessionOrg(r.Context(), sess)
		sess.OrgID = pr.OrgID
		r = r.WithContext(memory.WithAttribution(r.Context(), memory.Attribution{Channel: "portal", AuthMethod: memory.AuthPortal, RequestID: memory.RequestID(r.Context()), ServerVersion: p.o.ServerVersion, TraceID: telemetry.TraceID(r.Context())}))
		rq := &req{r: r, w: w, sess: sess, p: pr}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if err := p.checkOrigin(r); err != nil || !csrfOK(r, sess.CSRF) {
				p.log.Warn("csrf rejected", "path", r.URL.Path, "request_id", memory.RequestID(r.Context()))
				p.errorPage(w, r, http.StatusForbidden, "Request not accepted", "This form was not submitted from a page we served to you, or it expired. Go back, reload the page and try again.")
				return
			}
		}
		if err := next(w, r, rq); err != nil {
			p.fail(w, r, err)
		}
	}
}

func csrfOK(r *http.Request, want string) bool {
	if err := r.ParseForm(); err != nil {
		return false
	}
	got := r.PostForm.Get("csrf")
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// checkOrigin rejects cross-origin form submissions. The CSRF token is the
// primary defense; this is the second layer.
func (p *Portal) checkOrigin(r *http.Request) error {
	if sf := r.Header.Get("Sec-Fetch-Site"); sf != "" && sf != "same-origin" && sf != "none" {
		return errors.New("cross-site request")
	}
	o := r.Header.Get("Origin")
	if o == "" {
		return nil
	}
	if p.origin != "" {
		if o != p.origin {
			return errors.New("origin mismatch")
		}
		return nil
	}
	u, err := url.Parse(o)
	if err != nil || u.Host != r.Host {
		return errors.New("origin mismatch")
	}
	return nil
}

func (p *Portal) toLogin(w http.ResponseWriter, r *http.Request) {
	target := p.base + "/login"
	if r.Method == http.MethodGet && r.URL.Path != p.base+"/login" {
		if next := r.URL.RequestURI(); strings.HasPrefix(next, p.base+"/") || p.base == "" {
			target += "?next=" + url.QueryEscape(next)
		}
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// safeNext accepts only plain paths inside the portal: no control
// characters (browsers strip tabs and newlines inside URLs, so "/\t/host"
// would become "//host"), no scheme or host, no dot segments.
func (p *Portal) safeNext(next string) string {
	fallback := p.base + "/"
	if next == "" || len(next) > 2048 || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.Contains(next, "\\") {
		return fallback
	}
	for _, c := range next {
		if c < 0x20 || c == 0x7f {
			return fallback
		}
	}
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || path.Clean(u.Path) != strings.TrimSuffix(u.Path, "/") && u.Path != "/" {
		return fallback
	}
	if p.base != "" && !strings.HasPrefix(u.Path, p.base+"/") {
		return fallback
	}
	return next
}

// req is an authenticated request.
type req struct {
	r    *http.Request
	w    http.ResponseWriter
	sess Session
	p    memory.Principal
}
