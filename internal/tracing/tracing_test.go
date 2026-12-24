package tracing

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// The package's Tracer binds to the first provider set, so one provider
// serves every test, and it forwards to the running test's recorder.
var current atomic.Pointer[tracetest.SpanRecorder]

type forward struct{}

func (forward) OnStart(ctx context.Context, s sdktrace.ReadWriteSpan) { current.Load().OnStart(ctx, s) }
func (forward) OnEnd(s sdktrace.ReadOnlySpan)                         { current.Load().OnEnd(s) }
func (forward) Shutdown(context.Context) error                        { return nil }
func (forward) ForceFlush(context.Context) error                      { return nil }

func TestMain(m *testing.M) {
	current.Store(tracetest.NewSpanRecorder())
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(forward{})))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	os.Exit(m.Run())
}

func record(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	current.Store(rec)
	return rec
}

// A request's span is named by its kind of path, or by the API operation
// that served it; never by the path itself.
func TestHandlerNamesSpans(t *testing.T) {
	rec := record(t)
	h := Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/repos/acme/widgets" {
			Operation(r.Context(), "getRepo")
		}
		if r.URL.Path == "/boom" {
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	for _, p := range []string{"/api/v1/repos/acme/widgets", "/api/actions/x", "/acme/widgets.git/info/refs", "/mcp", "/v2/acme/widgets/manifests/latest", "/acme/widgets/issues/1", "/boom"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, p, nil))
	}
	var names []string
	for _, s := range rec.Ended() {
		names = append(names, s.Name())
	}
	want := "getRepo|GET actions|GET git|GET mcp|GET registry|GET web|GET web"
	if got := strings.Join(names, "|"); got != want {
		t.Fatalf("span names %s, want %s", got, want)
	}
	if last := rec.Ended()[6]; last.Status().Code != codes.Error {
		t.Errorf("a 502's span: %v", last.Status())
	}
	if first := rec.Ended()[0]; first.Status().Code == codes.Error {
		t.Errorf("a 200's span failed: %v", first.Status())
	}
}

// An incoming traceparent is continued, so a caller's trace includes
// Hagane's part.
func TestHandlerContinuesTrace(t *testing.T) {
	rec := record(t)
	const parent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	var inside string
	h := Handler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { inside = TraceID(r.Context()) }))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("traceparent", parent)
	h.ServeHTTP(httptest.NewRecorder(), req)
	if inside != "4bf92f3577b34da6a3ce929d0e0e4736" || rec.Ended()[0].Parent().SpanID().String() != "00f067aa0ba902b7" {
		t.Fatalf("trace %q, parent %v", inside, rec.Ended()[0].Parent().SpanID())
	}
}

// Log records written with a traced context carry its ids; others don't.
func TestLogHandler(t *testing.T) {
	record(t)
	var b bytes.Buffer
	l := slog.New(LogHandler{slog.NewTextHandler(&b, nil)})
	ctx, span := Tracer.Start(context.Background(), "x")
	l.InfoContext(ctx, "traced")
	span.End()
	l.Info("untraced")
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	if !strings.Contains(lines[0], "trace_id="+span.SpanContext().TraceID().String()) || strings.Contains(lines[1], "trace_id") {
		t.Fatalf("log lines:\n%s", b.String())
	}
}

// A streamed response can still be flushed through the recorder.
func TestRecorderFlushes(t *testing.T) {
	record(t)
	w := httptest.NewRecorder()
	Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("a"))
		http.NewResponseController(w).Flush()
	})).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if !w.Flushed {
		t.Fatal("not flushed")
	}
}
