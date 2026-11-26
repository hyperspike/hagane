// Package rpc serves Codeboard's client-to-server RPCs with Connect-RPC
// under /rpc/ (docs/decisions/client-transport.md). It accepts the Connect,
// gRPC and gRPC-Web protocols.
//
// Authentication, rate limiting and body limits are HTTP middleware around
// the Connect handlers, not Connect interceptors, so an unauthenticated or
// rate-limited caller never reaches decompression or decoding. Protobuf
// types stay in this package: services convert to and from the domain
// packages' Go types.
package rpc

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/connect/v2/connectproto"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/protobuf/types/known/durationpb"

	"vouchersecurity.com/codeboard/internal/auth"
	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/memory"
	"vouchersecurity.com/codeboard/internal/ratelimit"
	"vouchersecurity.com/codeboard/internal/rpc/gen/codeboard/v1/codeboardv1connect"
	"vouchersecurity.com/codeboard/internal/telemetry"
)

// Prefix is where the RPC handlers are mounted. A client's base URL is the
// server URL followed by Prefix without its trailing slash.
const Prefix = "/rpc/"

// DefaultMaxIngestBytes bounds an ingest request after decompression. A full
// extraction at codegraph's limits is far larger; clients split such
// repositories.
const DefaultMaxIngestBytes = 64 << 20

// Options configures the RPC handlers.
type Options struct {
	Logger *slog.Logger
	// MaxIngestBytes caps an ingest message after decompression (default
	// DefaultMaxIngestBytes). The request body on the wire is held to the
	// same cap.
	MaxIngestBytes int64
	// IngestLimiter rate-limits ingests per principal; nil means no limit.
	IngestLimiter *ratelimit.Limiter
	// OnAuthFailure is called for every rejected credential (audit).
	OnAuthFailure func(r *http.Request, kind, reason string)
	// ServerVersion is recorded in client attribution.
	ServerVersion string
}

// Handler returns the RPC handler to mount at Prefix. There is no
// unauthenticated mode.
func Handler(graphs *codegraph.Service, authn auth.Authenticator, opts Options) http.Handler {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.MaxIngestBytes <= 0 {
		opts.MaxIngestBytes = DefaultMaxIngestBytes
	}
	server := connect.NewServer()
	codeboardv1connect.RegisterGraphServiceHandler(server, &graphService{graphs: graphs, logger: opts.Logger})

	inner := http.NewServeMux()
	connecthttp.Mount(inner, server, connecthttp.WithReadMaxBytes(int(opts.MaxIngestBytes)))

	m := &middleware{
		next:   http.StripPrefix(strings.TrimSuffix(Prefix, "/"), inner),
		authn:  authn,
		opts:   opts,
		errors: connecthttp.NewErrorWriter(),
		procedures: map[string]procedure{
			codeboardv1connect.GraphServiceIngestProcedure: {
				tool: "graph_ingest", maxBytes: opts.MaxIngestBytes, limiter: opts.IngestLimiter,
			},
		},
	}
	return m
}

// procedure holds the per-procedure policy the middleware applies.
type procedure struct {
	tool     string // attribution tool name
	maxBytes int64  // cap on the request body as sent
	limiter  *ratelimit.Limiter
}

type middleware struct {
	next       http.Handler
	authn      auth.Authenticator
	opts       Options
	errors     *connecthttp.ErrorWriter
	procedures map[string]procedure
}

func (m *middleware) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx, span := telemetry.Tracer.Start(r.Context(), "rpc")
	defer span.End()
	r = r.WithContext(ctx)

	proc, known := m.procedures[strings.TrimPrefix(r.URL.Path, strings.TrimSuffix(Prefix, "/"))]
	if !known {
		// Unknown procedures are refused before authentication; there is
		// nothing behind them to protect, and no credential is checked.
		m.fail(w, r, connect.NewError(connect.CodeUnimplemented, "unknown procedure"), http.StatusNotFound)
		return
	}

	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	token = strings.TrimSpace(token)
	if !ok || token == "" {
		w.Header().Set("WWW-Authenticate", `Bearer`)
		m.fail(w, r, connect.NewError(connect.CodeUnauthenticated, "missing bearer credential"), http.StatusUnauthorized)
		return
	}
	p, _, err := m.authn.Authenticate(ctx, token)
	switch {
	case errors.Is(err, auth.ErrInsufficientScope):
		m.authFailure(r, token, "insufficient_scope")
		m.fail(w, r, connect.NewError(connect.CodePermissionDenied, "the credential lacks the required scope"), http.StatusForbidden)
		return
	case errors.Is(err, auth.ErrInvalidCredential):
		m.authFailure(r, token, "invalid_credential")
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		m.fail(w, r, connect.NewError(connect.CodeUnauthenticated, "missing or invalid credentials"), http.StatusUnauthorized)
		return
	case err != nil:
		m.opts.Logger.Error("authentication failed", "err", err)
		m.fail(w, r, connect.NewError(connect.CodeInternal, "internal error"), http.StatusInternalServerError)
		return
	}

	if proc.limiter != nil {
		if ok, wait := proc.limiter.Allow(p.ID.String()); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
			m.fail(w, r, retryLater(wait), http.StatusTooManyRequests)
			return
		}
	}
	if r.ContentLength > proc.maxBytes {
		m.fail(w, r, connect.NewError(connect.CodeResourceExhausted, "request body too large"), http.StatusRequestEntityTooLarge)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, proc.maxBytes)

	a := p.Attribution
	a.Channel = "api"
	a.AuthMethod = p.AuthMethod
	a.Tool = proc.tool
	a.ServerVersion = m.opts.ServerVersion
	a.RequestID = memory.RequestID(ctx)
	a.TraceID = telemetry.TraceID(ctx)
	if ua := strings.TrimSpace(r.Header.Get("User-Agent")); ua != "" && a.ClientName == "" {
		a.ClientName, a.ClientSource = ua, memory.ClientSourceUserAgent
	}
	ctx = memory.WithAttribution(ctx, a)
	ctx = withPrincipal(ctx, p)
	m.next.ServeHTTP(w, r.WithContext(ctx))
}

// fail writes err in the caller's RPC protocol, or as a plain HTTP status
// when the request is not an RPC at all.
func (m *middleware) fail(w http.ResponseWriter, r *http.Request, err *connect.Error, status int) {
	if m.errors.IsSupported(r) {
		_ = m.errors.Write(w, r, err)
		return
	}
	http.Error(w, err.Message(), status)
}

func (m *middleware) authFailure(r *http.Request, token, reason string) {
	if m.opts.OnAuthFailure == nil {
		return
	}
	kind := "jwt"
	if strings.HasPrefix(token, auth.TokenPrefix) {
		kind = "pat"
	}
	m.opts.OnAuthFailure(r, kind, reason)
}

// retryLater is the rate-limit refusal, with the delay as a
// google.rpc.RetryInfo detail.
func retryLater(wait time.Duration) *connect.Error {
	e := connect.NewError(connect.CodeResourceExhausted, "too many requests; retry later")
	if d, err := connectproto.NewErrorDetail(&errdetails.RetryInfo{RetryDelay: durationpb.New(wait)}); err == nil {
		e = e.WithDetail(d)
	}
	return e
}

type principalKey struct{}

func withPrincipal(ctx context.Context, p memory.Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// principal returns the caller the middleware authenticated. Every
// registered procedure runs behind the middleware, so a missing principal
// is a wiring bug and fails closed.
func principal(ctx context.Context) (memory.Principal, error) {
	p, ok := ctx.Value(principalKey{}).(memory.Principal)
	if !ok {
		return memory.Principal{}, connect.NewError(connect.CodeUnauthenticated, "missing credentials")
	}
	return p, nil
}
