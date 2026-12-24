// Package tracing is Hagane's OpenTelemetry tracing: a server span per
// HTTP request, named by the API operation it serves, child spans for the
// databases' statements, gitdb's calls and outgoing HTTP (Codeboard's
// telemetry package, which the graph's workers already used), and the
// trace id on the log lines written with a request's context.
//
// Background workers' runs are traced too, each its own trace, when
// HAGANE_TRACE_WORKERS=1: most runs find nothing to do, so they're off by
// default.
//
// Spans are exported over OTLP/HTTP when the standard variables ask for it
// (OTEL_EXPORTER_OTLP_ENDPOINT or OTEL_EXPORTER_OTLP_TRACES_ENDPOINT, with
// OTEL_TRACES_SAMPLER and OTEL_RESOURCE_ATTRIBUTES); otherwise they are
// made, so trace ids reach logs, but sent nowhere.
package tracing

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/hyperspike/hagane/internal/codeboard/telemetry"
)

// Tracer is the instrumentation scope of Hagane's own spans.
var Tracer = otel.Tracer("github.com/hyperspike/hagane")

// Setup installs the tracer provider and the W3C propagator, and makes
// the default logger add trace ids when spans are exported. The returned function flushes and
// stops the exporter.
func Setup(ctx context.Context) (func(context.Context) error, error) {
	shutdown, err := telemetry.SetupTracing(ctx, "hagane", version(), slog.Default())
	if err != nil {
		return nil, err
	}
	workers.Store(os.Getenv("HAGANE_TRACE_WORKERS") == "1")
	// Trace ids in logs are for finding a request's trace, so they're
	// added only when traces go somewhere. Not by wrapping the default
	// handler: it writes through the log package, which SetDefault points
	// back at the new handler.
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != "" {
		slog.SetDefault(slog.New(LogHandler{slog.NewTextHandler(os.Stderr, nil)}))
	}
	return shutdown, nil
}

// workers is whether background workers' runs are traced.
var workers atomic.Bool

// TraceWorkers turns tracing of workers' runs on or off (Setup reads
// HAGANE_TRACE_WORKERS).
func TraceWorkers(on bool) { workers.Store(on) }

// Worker starts the span of one run of a background worker, as a new
// trace, when workers are traced; otherwise ctx is unchanged and the span
// records nothing (ending it ends nothing else).
func Worker(ctx context.Context, name string) (context.Context, trace.Span) {
	if !workers.Load() {
		return ctx, trace.SpanFromContext(context.Background())
	}
	return Tracer.Start(ctx, "worker "+name, trace.WithNewRoot(), trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(attribute.String("hagane.worker", name)))
}

// Version is the binary's VCS revision, or its module version.
func Version() string { return version() }

// version is the binary's VCS revision, or its module version.
func version() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, s := range bi.Settings {
		if s.Key == "vcs.revision" {
			return s.Value
		}
	}
	return bi.Main.Version
}

// Queries makes a client span per statement inside a traced request or
// job, named by its sqlc query; parameters are never recorded.
var Queries pgx.QueryTracer = telemetry.PGXTracer{}

// Transport wraps base with client spans and trace context, for outgoing
// HTTP (nil: http.DefaultTransport).
func Transport(base http.RoundTripper) http.RoundTripper { return telemetry.Transport(base) }

// Handler starts a server span per request, continuing an incoming W3C
// traceparent. The span is named by the request's kind of path (api, git,
// actions, mcp, registry, web), and an API operation renames it to its operation
// id (Operation), so names stay few: never a path.
func Handler(next http.Handler) http.Handler { return Observed(next, nil) }

// Served is what Observed tells its observer of each request once it is
// answered. Operation is the API operation's id, or "" outside the API.
type Served struct {
	Request   *http.Request
	Kind      string
	Operation string
	Code      int
	Duration  time.Duration
	// TraceID is the request's trace, when it was sampled; "" otherwise.
	TraceID string
}

// Observed is Handler, telling observe (when not nil) of each request.
func Observed(next http.Handler, observe func(Served)) http.Handler {
	prop := otel.GetTextMapPropagator()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		k := kind(r.URL.Path)
		ctx := prop.Extract(r.Context(), propagation.HeaderCarrier(r.Header))
		ctx, span := Tracer.Start(ctx, r.Method+" "+k, trace.WithSpanKind(trace.SpanKindServer),
			trace.WithAttributes(semconv.HTTPRequestMethodKey.String(r.Method)))
		defer span.End()
		info := &request{}
		ctx = context.WithValue(ctx, requestKey{}, info)
		rec := &recorder{ResponseWriter: w, code: http.StatusOK}
		next.ServeHTTP(rec, r.WithContext(ctx))
		span.SetAttributes(semconv.HTTPResponseStatusCode(rec.code))
		if rec.code >= 500 {
			span.SetStatus(codes.Error, http.StatusText(rec.code))
		}
		if observe != nil {
			sv := Served{Request: r, Kind: k, Operation: info.op.Load(), Code: rec.code, Duration: time.Since(start)}
			if sc := span.SpanContext(); sc.IsSampled() {
				sv.TraceID = sc.TraceID().String()
			}
			observe(sv)
		}
	})
}

// request is what a request's handlers tell Observed.
type request struct{ op atomicString }

type requestKey struct{}

// atomicString is a string set once by the handler and read after it.
type atomicString struct{ v atomic.Pointer[string] }

func (a *atomicString) Store(s string) { a.v.Store(&s) }
func (a *atomicString) Load() string {
	if p := a.v.Load(); p != nil {
		return *p
	}
	return ""
}

// Kind is the path's part of Hagane: api, git, actions, mcp, registry or
// web.
func Kind(path string) string { return kind(path) }

// kind is the path's part of Hagane.
func kind(p string) string {
	switch {
	case strings.HasPrefix(p, "/api/actions/") || strings.HasPrefix(p, "/twirp/"):
		return "actions"
	case strings.HasPrefix(p, "/api/"):
		return "api"
	case p == "/mcp" || strings.HasPrefix(p, "/mcp/"):
		return "mcp"
	case p == "/v2" || strings.HasPrefix(p, "/v2/"):
		return "registry"
	case strings.Contains(p, ".git/"):
		return "git"
	}
	return "web"
}

// Operation names the request's span, and its metrics, by the API
// operation serving it.
func Operation(ctx context.Context, id string) {
	if info, ok := ctx.Value(requestKey{}).(*request); ok {
		info.op.Store(id)
	}
	span := trace.SpanFromContext(ctx)
	if !span.IsRecording() {
		return
	}
	span.SetName(id)
	span.SetAttributes(attribute.String("hagane.operation", id))
}

// Failed marks the request's span failed with err, which stays out of the
// response.
func Failed(ctx context.Context, err error) {
	span := trace.SpanFromContext(ctx)
	span.RecordError(err)
	span.SetStatus(codes.Error, "internal error")
}

// Sampled is whether ctx's span is sampled, so its trace is exported.
func Sampled(ctx context.Context) bool { return trace.SpanContextFromContext(ctx).IsSampled() }

// TraceID is ctx's trace id, or "".
func TraceID(ctx context.Context) string {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.HasTraceID() {
		return ""
	}
	return sc.TraceID().String()
}

type recorder struct {
	http.ResponseWriter
	code    int
	written bool
}

func (r *recorder) WriteHeader(code int) {
	if !r.written {
		r.code, r.written = code, true
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	r.written = true
	return r.ResponseWriter.Write(b)
}

// Flush passes a flush through, for streamed responses (logs, MCP, SSE).
func (r *recorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the connection beneath.
func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// LogHandler adds the trace and span ids of a record's context, when it
// has a span, to every record.
type LogHandler struct{ slog.Handler }

// Handle implements slog.Handler.
func (h LogHandler) Handle(ctx context.Context, r slog.Record) error {
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		r.AddAttrs(slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
	}
	return h.Handler.Handle(ctx, r)
}

// WithAttrs implements slog.Handler.
func (h LogHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return LogHandler{h.Handler.WithAttrs(as)}
}

// WithGroup implements slog.Handler.
func (h LogHandler) WithGroup(name string) slog.Handler { return LogHandler{h.Handler.WithGroup(name)} }
