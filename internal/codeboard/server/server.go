// Package server assembles the HTTP surface of `codeboard serve`: the MCP
// endpoint, health and readiness probes, and, when SSO is configured, the
// OAuth authorization server facade.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/hyperspike/hagane/internal/codeboard/agents"
	"github.com/hyperspike/hagane/internal/codeboard/auth"
	"github.com/hyperspike/hagane/internal/codeboard/auth/oauth"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
	"github.com/hyperspike/hagane/internal/codeboard/mcp"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/portal"
	"github.com/hyperspike/hagane/internal/codeboard/ratelimit"
	"github.com/hyperspike/hagane/internal/codeboard/rpc"
	"github.com/hyperspike/hagane/internal/codeboard/search"
	"github.com/hyperspike/hagane/internal/codeboard/signals"
	"github.com/hyperspike/hagane/internal/codeboard/sourcepolicy"
	"github.com/hyperspike/hagane/internal/codeboard/sourcestore"
	"github.com/hyperspike/hagane/internal/codeboard/telemetry"
	"github.com/hyperspike/hagane/internal/codeboard/todos"
	"github.com/hyperspike/hagane/internal/codeboard/version"
)

// Options configures the server.
type Options struct {
	// Pool must connect as a member of codeboard_app (see
	// postgres.CheckRuntimeRole): every request runs under RLS.
	Pool *pgxpool.Pool
	// DependencyPool, when set, serves reads of dependency graphs
	// (codegraph.Service.DependencyPool); it connects as Pool does.
	DependencyPool *pgxpool.Pool
	Search         *search.Service
	// CodeSearch configures semantic search over code graph symbols
	// (graph_search); the zero value disables it.
	CodeSearch codegraph.Semantic
	// Source is the deployment's source storage default and ceiling
	// (CODEBOARD_SOURCE_DEFAULT, CODEBOARD_SOURCE_MAX).
	Source       sourcepolicy.Deployment
	Logger       *slog.Logger
	DefaultScope string
	// SSOConfigPath enables SSO when set (CODEBOARD_SSO_CONFIG). PublicURL
	// is the default issuer (CODEBOARD_PUBLIC_URL).
	SSOConfigPath string
	PublicURL     string
	// OAuth overrides the facade's dependencies (tests).
	OAuth oauth.Options
	// RatePerSecond and RateBurst limit MCP requests per principal
	// (defaults 20/s, burst 60). A negative rate disables the limit.
	RatePerSecond float64
	RateBurst     int
	// MaxBodyBytes caps MCP request bodies (default mcp.DefaultMaxBodyBytes).
	MaxBodyBytes int64
	// MaxIngestBytes caps code graph ingest bodies after decompression
	// (default rpc.DefaultMaxIngestBytes).
	MaxIngestBytes int64
	// SignalHeartbeat is the signal stream's heartbeat interval (default
	// rpc.DefaultStreamHeartbeat; tests shorten it).
	SignalHeartbeat time.Duration
	// AgentRetireAfter is the agent retirement period (default
	// agents.DefaultRetireAfter, at least agents.MinRetireAfter). A
	// negative value turns the sweep off (tests that sweep by hand).
	AgentRetireAfter time.Duration
	// Portal configures the web portal. DisablePortal turns it off.
	Portal        portal.Config
	DisablePortal bool
	// Metrics, when set, records HTTP, MCP tool and readiness metrics.
	Metrics *telemetry.Metrics
	// TrustedProxies are the networks of reverse proxies (the ingress)
	// whose X-Forwarded-For is believed (CODEBOARD_TRUSTED_PROXIES).
	// Rate limits and audit events then see the real client address.
	TrustedProxies []netip.Prefix
}

// Server is the assembled handler.
type Server struct {
	handler http.Handler
	sso     *oauth.Server
	portal  *portal.Portal
	ready   *readiness
	hub     *signals.Hub

	agents      *agents.Service
	graphs      *codegraph.Service
	retireAfter time.Duration
	logger      *slog.Logger
}

// agentObserver feeds the agent retirement review metrics.
type agentObserver struct{ m *telemetry.Metrics }

func (o agentObserver) AgentReattached(d time.Duration)      { o.m.AgentReattached(d) }
func (o agentObserver) AgentReplacedRetired(d time.Duration) { o.m.AgentReplacedRetired(d) }
func (o agentObserver) AgentSweep(r agents.SweepResult, st agents.Stats) {
	if r.Skipped {
		return
	}
	o.m.AgentSweepCounts(r.SessionsEnded, r.EphemeralRetired, r.IdleRetired, st.LiveAgents,
		[3]int64{st.Idle7d, st.Idle30d, st.Idle60d}, [3]int64{st.Waiting7d, st.Waiting30d, st.Waiting60d})
}

// New builds the server. It does not fail on SSO problems: a missing or
// invalid SSO configuration or secret leaves the server not ready, and
// every MCP and OAuth request is refused with 503 until it is fixed. There
// is no fallback to PAT-only or unauthenticated operation once SSO is
// configured.
func New(opts Options) *Server {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	s := &Server{}
	pats := auth.NewPATs(opts.Pool)
	chain := auth.Chain{PATs: pats}
	failures := auth.NewFailureAuditor(opts.Pool, opts.Logger)
	rate, burst := opts.RatePerSecond, opts.RateBurst
	switch {
	case rate == 0:
		rate = 20
	case rate < 0:
		rate = 0
	}
	if burst == 0 {
		burst = 60
	}
	mcpOpts := mcp.Options{DefaultScope: opts.DefaultScope, Logger: opts.Logger, MaxBodyBytes: opts.MaxBodyBytes,
		Limiter: ratelimit.New(rate, burst), OnAuthFailure: failures.Record}
	if opts.Metrics != nil {
		mcpOpts.Observer = opts.Metrics
	}

	var ssoErr error
	if opts.SSOConfigPath != "" {
		s.sso, ssoErr = buildSSO(opts)
		if ssoErr != nil {
			opts.Logger.Error("SSO is configured but not usable; the server stays not ready", "err", ssoErr)
		} else {
			chain.OAuth = s.sso.Verifier()
			mcpOpts.ResourceMetadataURL = s.sso.ResourceMetadataURL()
		}
	}
	s.ready = &readiness{pool: opts.Pool, sso: s.sso, ssoConfigured: opts.SSOConfigPath != "", ssoErr: ssoErr, metrics: opts.Metrics}

	mux := http.NewServeMux()
	svc := memory.NewService(opts.Pool)
	svc.Logger = opts.Logger
	graphs := codegraph.NewService(opts.Pool, svc)
	graphs.DependencyPool = opts.DependencyPool
	graphs.Semantic = opts.CodeSearch
	agentSvc := agents.New(opts.Pool)
	if opts.Metrics != nil {
		agentSvc.Observer = agentObserver{opts.Metrics}
		graphs.Observer = opts.Metrics
	}
	s.agents, s.graphs, s.retireAfter, s.logger = agentSvc, graphs, opts.AgentRetireAfter, opts.Logger
	if s.retireAfter == 0 {
		s.retireAfter = agents.DefaultRetireAfter
	}
	mcpOpts.Graph = graphs
	mcpOpts.Agents = agentSvc
	signalSvc := signals.New(opts.Pool)
	mcpOpts.Signals = signalSvc
	todoSvc := todos.New(opts.Pool, graphs)
	todoSvc.Signals, todoSvc.Logger = signalSvc, opts.Logger
	mcpOpts.Todos = todoSvc
	// A sync, or a findings upload, re-checks the todos citing the branch
	// and tells their claimants what changed (docs/decisions/todos.md).
	// It also tells the syncer which architecture rules it broke
	// (docs/decisions/code-graph-rules.md, "A signal on introduction").
	rules := signalRules(signalSvc, opts.Logger)
	graphs.AfterIngest = func(ctx context.Context, p memory.Principal, scope string, res codegraph.IngestResult) {
		rules(ctx, p, scope, res)
		todoSvc.AfterIngest(ctx, p, scope, res)
	}
	findingSvc := findings.New(opts.Pool, graphs)
	findingSvc.AfterUpload = todoSvc.Recheck
	mcpOpts.Findings = findingSvc
	sourcePolicy := sourcepolicy.New(opts.Pool, opts.Source)
	mcpOpts.Source = sourcePolicy
	graphs.Policy = sourcePolicy
	s.hub = signals.NewHub(opts.Pool, opts.Logger)
	mux.Handle("/mcp", s.ready.gate(mcp.Handler(svc, opts.Search, chain, mcpOpts)))
	// Clients post one extraction per commit; a low steady rate with room
	// for a burst of catch-up commits.
	mux.Handle(rpc.Prefix, s.ready.gate(rpc.Handler(rpc.Services{Graphs: graphs, Memories: svc, Agents: agentSvc, Signals: signalSvc, Hub: s.hub,
		Findings: findingSvc, Source: sourcePolicy, Blobs: sourcestore.New(opts.Pool, sourcePolicy)}, chain, rpc.Options{
		Logger: opts.Logger, MaxIngestBytes: opts.MaxIngestBytes, IngestLimiter: ratelimit.New(2, 30),
		// A staged commit sends one part per 32 MiB or so: a burst covers a
		// large first sync.
		StageLimiter: ratelimit.New(5, 200),
		// Registration and heartbeats: one client start or one heartbeat
		// a minute per session, with room for many sessions.
		AgentLimiter:    ratelimit.New(2, 60),
		StreamHeartbeat: opts.SignalHeartbeat,
		ServerVersion:   version.Version,
		// Read per call: the portal is built below.
		PortalPath: func() (string, bool) {
			if s.portal == nil {
				return "", false
			}
			return s.portal.BasePath(), true
		},
		OnAuthFailure: func(r *http.Request, kind, reason string) { failures.Record(r.Context(), kind, reason) },
	})))
	if s.sso != nil {
		oauthMux := http.NewServeMux()
		s.sso.Register(oauthMux)
		mux.Handle("/oauth/", s.ready.gate(oauthMux))
		mux.Handle("/.well-known/", s.ready.gate(oauthMux))
	} else if opts.SSOConfigPath != "" {
		mux.Handle("/oauth/", s.ready.gate(http.NotFoundHandler()))
		mux.Handle("/.well-known/", s.ready.gate(http.NotFoundHandler()))
	}
	if !opts.DisablePortal {
		pcfg := opts.Portal
		if pcfg.PublicURL == "" {
			pcfg.PublicURL = opts.PublicURL
		}
		popts := portal.Options{ServerVersion: version.Version, Config: pcfg, Pool: opts.Pool, Memory: svc, Search: opts.Search,
			Graphs: graphs, Source: sourcePolicy, Findings: findingSvc, Agents: agentSvc, Signals: signalSvc, Hub: s.hub,
			Identities: auth.NewIdentities(opts.Pool), PATs: pats, Failures: failures, Logger: opts.Logger}
		if popts.Config.StreamHeartbeat == 0 {
			popts.Config.StreamHeartbeat = opts.SignalHeartbeat
		}
		if s.sso != nil {
			popts.SSO = s.sso
		}
		pt, err := portal.New(popts)
		if err != nil {
			opts.Logger.Error("portal disabled: invalid configuration", "err", err)
		} else {
			pm := http.NewServeMux()
			pt.Register(pm)
			prefix := pt.BasePath() + "/"
			mux.Handle(prefix, s.ready.gate(pm))
			if pt.BasePath() != "" {
				mux.Handle(pt.BasePath(), s.ready.gate(pm))
			}
			s.portal = pt
			if s.sso != nil {
				s.sso.SetPortal(pt)
			}
		}
	}
	portalPath := ""
	if s.portal != nil {
		portalPath = s.portal.BasePath() + "/"
	}
	portal.RegisterPublic(mux, opts.PublicURL, portalPath, opts.SSOConfigPath != "")
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", s.ready.serve)
	base := ""
	if s.portal != nil {
		base = s.portal.BasePath()
		if base == "" {
			base = "/"
		}
	}
	h := withRequestContext(opts.TrustedProxies, mux)
	if opts.Metrics != nil {
		h = opts.Metrics.HTTPMiddleware(base, h)
	}
	s.handler = telemetry.HTTPMiddleware(base, h)
	return s
}

// Drain makes readiness fail from now on, so load balancers stop sending
// new requests before the listener shuts down.
func (s *Server) Drain() {
	s.ready.draining.Store(true)
	// Signal streams end with UNAVAILABLE so clients move to another
	// replica before the listener closes.
	s.hub.Drain()
}

// withRequestContext gives every request an ID (a valid incoming
// X-Request-Id, else the trace id, else a random one), echoes it in the
// response, and attaches it and the client address to the context for logs
// and audit events. Using the trace id ties audit rows, logs and traces
// together without a lookup.
func withRequestContext(trusted []netip.Prefix, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-Id")
		traceID := telemetry.TraceID(r.Context())
		if traceID != "" {
			w.Header().Set("X-Trace-Id", traceID)
		}
		if !validRequestID(id) {
			id = traceID
		}
		if id == "" {
			id = uuid.NewString()
		}
		trace.SpanFromContext(r.Context()).SetAttributes(attribute.String("request.id", id))
		w.Header().Set("X-Request-Id", id)
		addr := ClientAddr(r, trusted)
		ctx := memory.WithRequestID(r.Context(), id)
		ctx = auth.WithClientAddr(ctx, addr)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// ClientAddr returns the request's client address: the TCP peer, or, when
// the peer is a trusted proxy, the rightmost X-Forwarded-For address that is
// not itself a trusted proxy. Addresses a client wrote further left are
// never believed.
func ClientAddr(r *http.Request, trusted []netip.Prefix) string {
	peer := r.RemoteAddr
	if host, _, err := net.SplitHostPort(peer); err == nil {
		peer = host
	}
	isTrusted := func(s string) bool {
		a, err := netip.ParseAddr(strings.TrimSpace(s))
		if err != nil {
			return false
		}
		for _, p := range trusted {
			if p.Contains(a.Unmap()) {
				return true
			}
		}
		return false
	}
	if len(trusted) == 0 || !isTrusted(peer) {
		return peer
	}
	var hops []string
	for _, h := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(h, ",")...)
	}
	for i := len(hops) - 1; i >= 0; i-- {
		h := strings.TrimSpace(hops[i])
		a, err := netip.ParseAddr(h)
		if err != nil {
			return peer // malformed chain: fall back to the proxy itself
		}
		if !isTrusted(h) {
			return a.Unmap().String()
		}
	}
	return peer
}

// ParseTrustedProxies parses a comma-separated list of CIDRs or addresses.
func ParseTrustedProxies(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if !strings.Contains(f, "/") {
			a, err := netip.ParseAddr(f)
			if err != nil {
				return nil, fmt.Errorf("trusted proxy %q: %w", f, err)
			}
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
			continue
		}
		p, err := netip.ParsePrefix(f)
		if err != nil {
			return nil, fmt.Errorf("trusted proxy %q: %w", f, err)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

func validRequestID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, c := range id {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

func buildSSO(opts Options) (*oauth.Server, error) {
	cfg, err := oauth.LoadConfig(opts.SSOConfigPath, opts.PublicURL)
	if err != nil {
		return nil, err
	}
	o := opts.OAuth
	if o.Identities == nil {
		o.Identities = auth.NewIdentities(opts.Pool)
	}
	if o.Pool == nil {
		o.Pool = opts.Pool
	}
	if o.Audit == nil {
		o.Audit = auth.NewFailureAuditor(opts.Pool, opts.Logger)
	}
	if o.Logger == nil {
		o.Logger = opts.Logger
	}
	return oauth.New(cfg, o)
}

// Start begins background work (upstream discovery).
func (s *Server) Start(ctx context.Context) {
	s.hub.Start(ctx)
	if s.retireAfter > 0 {
		go s.agents.RunSweeps(ctx, s.retireAfter, agents.SweepEvery, s.logger)
	}
	// Abandoned staged ingests expire after an hour.
	go s.graphs.RunPurges(ctx, 15*time.Minute)
	if s.sso != nil {
		s.sso.Start(ctx)
	}
	if s.portal != nil {
		s.portal.Start(ctx)
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.handler.ServeHTTP(w, r) }

// Ready reports readiness, as /readyz does.
func (s *Server) Ready(ctx context.Context) error { return s.ready.check(ctx) }

// readiness combines the database and SSO checks. The SSO result is cached
// briefly because the gate consults it on every request.
type readiness struct {
	pool          *pgxpool.Pool
	sso           *oauth.Server
	ssoConfigured bool
	ssoErr        error

	metrics  *telemetry.Metrics
	draining atomic.Bool

	mu      sync.Mutex
	checked time.Time // last successful SSO check
}

func (r *readiness) ssoStatus() error {
	if !r.ssoConfigured {
		return nil
	}
	if r.ssoErr != nil {
		return r.ssoErr
	}
	// Only success is cached, so a server becomes ready as soon as it can
	// and a failure is never hidden by a stale success for more than 2s.
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.checked.IsZero() && time.Since(r.checked) < 2*time.Second {
		return nil
	}
	r.checked = time.Time{}
	if err := r.sso.Ready(); err != nil {
		return err
	}
	r.checked = time.Now()
	return nil
}

func (r *readiness) check(ctx context.Context) (err error) {
	if r.metrics != nil {
		defer func() { r.metrics.SetReady(err == nil) }()
	}
	if r.draining.Load() {
		return errors.New("shutting down")
	}
	var errs []error
	if err := r.pool.Ping(ctx); err != nil {
		errs = append(errs, errors.New("database unavailable"))
	}
	if err := r.ssoStatus(); err != nil {
		errs = append(errs, fmt.Errorf("sso: %w", err))
	}
	return errors.Join(errs...)
}

func (r *readiness) serve(w http.ResponseWriter, req *http.Request) {
	if err := r.check(req.Context()); err != nil {
		http.Error(w, "not ready: "+err.Error(), http.StatusServiceUnavailable)
		return
	}
	_, _ = w.Write([]byte("ok\n"))
}

// gate refuses requests while SSO is configured but not usable, so a broken
// SSO setup can never serve requests with weaker authentication.
func (r *readiness) gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if err := r.ssoStatus(); err != nil {
			http.Error(w, "service not ready: SSO configuration is incomplete; see /readyz and the server log", http.StatusServiceUnavailable)
			return
		}
		next.ServeHTTP(w, req)
	})
}
