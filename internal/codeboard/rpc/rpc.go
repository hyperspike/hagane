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

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/agents"
	"github.com/hyperspike/hagane/internal/codeboard/auth"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/ratelimit"
	"github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1/codeboardv1connect"
	"github.com/hyperspike/hagane/internal/codeboard/signals"
	"github.com/hyperspike/hagane/internal/codeboard/sourcepolicy"
	"github.com/hyperspike/hagane/internal/codeboard/sourcestore"
	"github.com/hyperspike/hagane/internal/codeboard/telemetry"
)

// Prefix is where the RPC handlers are mounted. A client's base URL is the
// server URL followed by Prefix without its trailing slash.
const Prefix = "/rpc/"

// DefaultMaxIngestBytes bounds an ingest request after decompression. A full
// extraction at codegraph's limits is far larger; clients split such
// repositories.
const DefaultMaxIngestBytes = 64 << 20

// ingestDeadline bounds an ingest's read and write in place of the server's
// own timeouts, which a full ingest of a large repository outlasts: the
// graph committed but the response was cut off, so the client saw a 502
// and sent the whole ingest again.
const ingestDeadline = 15 * time.Minute

// Options configures the RPC handlers.
type Options struct {
	Logger *slog.Logger
	// MaxIngestBytes caps an ingest message after decompression (default
	// DefaultMaxIngestBytes). The request body on the wire is held to the
	// same cap.
	MaxIngestBytes int64
	// IngestLimiter rate-limits ingests per principal; nil means no limit.
	IngestLimiter *ratelimit.Limiter
	// StageLimiter rate-limits staged ingest parts per principal (a large
	// commit sends many); nil means no limit.
	StageLimiter *ratelimit.Limiter
	// AgentLimiter rate-limits AgentService calls per principal; nil means
	// no limit.
	AgentLimiter *ratelimit.Limiter
	// OnAuthFailure is called for every rejected credential (audit).
	OnAuthFailure func(r *http.Request, kind, reason string)
	// ServerVersion is recorded in client attribution.
	ServerVersion string
	// PortalPath reports where the portal is mounted ("" at the root) and
	// whether there is one, for DocumentLinks; nil means no portal.
	PortalPath func() (path string, ok bool)
	// StreamHeartbeat is the signal stream's heartbeat interval (default
	// DefaultStreamHeartbeat).
	StreamHeartbeat time.Duration
}

// Services are the domain services behind the RPCs.
type Services struct {
	Graphs *codegraph.Service
	// Memories, with Source, serves DocumentLinks and ImportDocuments
	// (docs/decisions/decision-record-memories.md).
	Memories *memory.Service
	// Source and Blobs, when set, serve SourcePolicy, MissingBlobs and
	// PutBlobs (docs/decisions/source-on-server.md).
	Source  *sourcepolicy.Service
	Blobs   *sourcestore.Store
	Agents  *agents.Service
	Signals *signals.Service
	// Hub wakes signal streams; nil makes Subscribe unavailable.
	Hub *signals.Hub
	// Findings serves UploadFindings; nil makes it unavailable.
	Findings *findings.Service
}

// Handler returns the RPC handler to mount at Prefix. There is no
// unauthenticated mode.
func Handler(svc Services, authn auth.Authenticator, opts Options) http.Handler {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.MaxIngestBytes <= 0 {
		opts.MaxIngestBytes = DefaultMaxIngestBytes
	}
	server := connect.NewServer()
	codeboardv1connect.RegisterGraphServiceHandler(server, &graphService{graphs: svc.Graphs, memories: svc.Memories, source: svc.Source, blobs: svc.Blobs,
		findings: svc.Findings, portalPath: opts.PortalPath,
		logger: opts.Logger})
	codeboardv1connect.RegisterAgentServiceHandler(server, &agentService{agents: svc.Agents})
	if opts.StreamHeartbeat <= 0 {
		opts.StreamHeartbeat = DefaultStreamHeartbeat
	}
	codeboardv1connect.RegisterSignalServiceHandler(server, &signalService{signals: svc.Signals, agents: svc.Agents,
		hub: svc.Hub, heartbeat: opts.StreamHeartbeat})

	inner := http.NewServeMux()
	connecthttp.Mount(inner, server, connecthttp.WithReadMaxBytes(int(opts.MaxIngestBytes)))

	m := &middleware{
		next:   http.StripPrefix(strings.TrimSuffix(Prefix, "/"), inner),
		authn:  authn,
		agents: svc.Agents,
		opts:   opts,
		errors: connecthttp.NewErrorWriter(),
		procedures: map[string]procedure{
			codeboardv1connect.GraphServiceIngestProcedure: {
				tool: "graph_ingest", maxBytes: opts.MaxIngestBytes, limiter: opts.IngestLimiter, agent: agentOptional,
				deadline: ingestDeadline,
			},
			codeboardv1connect.GraphServiceStageIngestProcedure: {
				tool: "graph_stage_ingest", maxBytes: opts.MaxIngestBytes, limiter: opts.StageLimiter, agent: agentOptional,
				deadline: ingestDeadline,
			},
			codeboardv1connect.GraphServiceSourcePolicyProcedure: {
				tool: "source_policy", maxBytes: smallBody, limiter: opts.StageLimiter, agent: agentOptional,
			},
			// 10,000 hashes of 32 bytes, with framing.
			codeboardv1connect.GraphServiceMissingBlobsProcedure: {
				tool: "source_missing", maxBytes: 1 << 20, limiter: opts.StageLimiter, agent: agentOptional,
			},
			codeboardv1connect.GraphServicePutBlobsProcedure: {
				tool: "source_put", maxBytes: sourcestore.MaxPutBytes + (1 << 20), limiter: opts.StageLimiter, agent: agentOptional,
			},
			codeboardv1connect.GraphServiceDocumentLinksProcedure: {
				tool: "doc_links", maxBytes: smallBody, limiter: opts.StageLimiter, agent: agentOptional,
			},
			// Up to 200 documents of at most about 31,000 characters each.
			codeboardv1connect.GraphServiceImportDocumentsProcedure: {
				tool: "doc_import", maxBytes: 16 << 20, limiter: opts.StageLimiter, agent: agentOptional,
				deadline: ingestDeadline,
			},
			codeboardv1connect.GraphServiceReportProcedure: {
				tool: "graph_report", maxBytes: smallBody, limiter: opts.StageLimiter, agent: agentOptional,
			},
			// 50,000 findings with messages of at most about 1,000 bytes.
			codeboardv1connect.GraphServiceUploadFindingsProcedure: {
				tool: "findings_upload", maxBytes: 64 << 20, limiter: opts.StageLimiter, agent: agentOptional,
				deadline: ingestDeadline,
			},
			codeboardv1connect.GraphServiceNodeStatsProcedure: {
				tool: "graph_node_stats", maxBytes: smallBody, limiter: opts.StageLimiter, agent: agentOptional,
			},
			codeboardv1connect.GraphServiceCheckProcedure: {
				tool: "graph_check", maxBytes: smallBody, limiter: opts.StageLimiter, agent: agentOptional,
			},
			// Register reads the agent credential itself: a stale one is
			// the service's answer to give, not the middleware's.
			codeboardv1connect.AgentServiceRegisterProcedure: {
				tool: "agent_register", maxBytes: smallBody, limiter: opts.AgentLimiter, agent: agentPassThrough,
			},
			codeboardv1connect.AgentServiceHeartbeatProcedure: {
				tool: "agent_heartbeat", maxBytes: smallBody, limiter: opts.AgentLimiter, agent: agentSession,
			},
			codeboardv1connect.AgentServiceEndSessionProcedure: {
				tool: "agent_end_session", maxBytes: smallBody, limiter: opts.AgentLimiter, agent: agentSession,
			},
			codeboardv1connect.AgentServiceRotateCredentialProcedure: {
				tool: "agent_rotate_credential", maxBytes: smallBody, limiter: opts.AgentLimiter, agent: agentRequired,
			},
			codeboardv1connect.AgentServiceListAgentsProcedure: {
				tool: "agent_list_own", maxBytes: smallBody, limiter: opts.AgentLimiter, agent: agentOptional,
			},
			codeboardv1connect.AgentServiceRetireAgentProcedure: {
				tool: "agent_retire", maxBytes: smallBody, limiter: opts.AgentLimiter, agent: agentOptional,
			},
			codeboardv1connect.SignalServiceSubscribeProcedure: {
				tool: "signal_subscribe", maxBytes: smallBody, limiter: opts.AgentLimiter, agent: agentSession, stream: true,
			},
			codeboardv1connect.SignalServiceAckProcedure: {
				tool: "signal_ack", maxBytes: smallBody, limiter: opts.AgentLimiter, agent: agentRequired,
			},
		},
	}
	return m
}

// smallBody caps the requests of procedures with small messages.
const smallBody = 64 << 10

// agentPolicy says what a procedure does with the agent headers.
type agentPolicy int

const (
	// agentOptional verifies an agent credential when one is sent (for
	// attribution) and refuses a stale one; none is a principal-only call.
	agentOptional agentPolicy = iota
	// agentRequired needs a valid agent credential.
	agentRequired
	// agentSession needs a valid agent credential and a live session.
	agentSession
	// agentPassThrough leaves the credential to the handler (Register).
	agentPassThrough
)

// procedure holds the per-procedure policy the middleware applies.
type procedure struct {
	tool     string // attribution tool name
	maxBytes int64  // cap on the request body as sent
	limiter  *ratelimit.Limiter
	agent    agentPolicy
	// stream marks a long-lived server stream: the server's read and
	// write timeouts are lifted for it once the caller is authenticated.
	stream bool
	// deadline, when set, replaces the server's read and write timeouts
	// for a slow unary call once the caller is authenticated.
	deadline time.Duration
}

type middleware struct {
	next       http.Handler
	authn      auth.Authenticator
	agents     *agents.Service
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
	var agentToken string
	p, agentToken, ok = m.agent(w, r, proc, p)
	if !ok {
		return
	}
	if r.ContentLength > proc.maxBytes {
		m.fail(w, r, connect.NewError(connect.CodeResourceExhausted, "request body too large"), http.StatusRequestEntityTooLarge)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, proc.maxBytes)
	switch {
	case proc.stream:
		setDeadline(w, time.Time{})
	case proc.deadline > 0:
		setDeadline(w, time.Now().Add(proc.deadline))
	}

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
	if agentToken != "" {
		ctx = context.WithValue(ctx, agentTokenKey{}, agentToken)
	}
	m.next.ServeHTTP(w, r.WithContext(ctx))
}

// agent applies the procedure's agent policy. It returns the principal,
// with its agent and session when verified, the raw agent credential for a
// pass-through procedure, and false when it has already answered.
func (m *middleware) agent(w http.ResponseWriter, r *http.Request, proc procedure, p memory.Principal) (memory.Principal, string, bool) {
	token := strings.TrimSpace(r.Header.Get(agents.HeaderAgentToken))
	session := strings.TrimSpace(r.Header.Get(agents.HeaderSession))
	if proc.agent == agentPassThrough {
		return p, token, true
	}
	if token == "" {
		if proc.agent == agentOptional && session == "" {
			return p, "", true
		}
		m.fail(w, r, agentError(agents.ReasonUnknown), http.StatusUnauthorized)
		return p, "", false
	}
	var sid uuid.UUID
	if session != "" {
		parsed, err := uuid.Parse(session)
		if err != nil {
			m.fail(w, r, agentError(agents.ReasonSessionOther), http.StatusUnauthorized)
			return p, "", false
		}
		sid = parsed
	} else if proc.agent == agentSession {
		m.fail(w, r, agentError(agents.ReasonSessionOther), http.StatusUnauthorized)
		return p, "", false
	}
	verified, _, err := m.agents.Authenticate(r.Context(), p, token, sid)
	var ae *agents.Error
	switch {
	case errors.As(err, &ae):
		m.fail(w, r, agentError(ae.Reason), http.StatusUnauthorized)
		return p, "", false
	case err != nil:
		m.opts.Logger.Error("agent authentication failed", "err", err)
		m.fail(w, r, connect.NewError(connect.CodeInternal, "internal error"), http.StatusInternalServerError)
		return p, "", false
	}
	return verified, "", true
}

// agentError is a refused agent credential or session, with the reason as
// a google.rpc.ErrorInfo detail so the client knows to register again.
func agentError(reason string) *connect.Error {
	e := connect.NewError(connect.CodeUnauthenticated, "agent credential or session refused: "+reason)
	if d, err := connectproto.NewErrorDetail(&errdetails.ErrorInfo{Reason: reason, Domain: ErrorDomain}); err == nil {
		e = e.WithDetail(d)
	}
	return e
}

// ErrorDomain is the google.rpc.ErrorInfo domain of Codeboard's errors.
const ErrorDomain = "codeboard.dev"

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

type agentTokenKey struct{}

// agentToken is the agent credential a pass-through procedure received.
func agentToken(ctx context.Context) string {
	t, _ := ctx.Value(agentTokenKey{}).(string)
	return t
}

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

// setDeadline replaces the connection's read and write deadlines for this
// request; the zero time lifts them.
func setDeadline(w http.ResponseWriter, t time.Time) {
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(t)
	_ = rc.SetReadDeadline(t)
}
