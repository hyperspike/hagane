// Package metrics is Hagane's Prometheus metrics: HTTP requests by API
// operation, gitdb calls and gitdb's calls to Hagane by gRPC method, each
// background worker's runs, the database pools, and the work queues'
// backlogs. They are served by Handler on the operations listener
// (HAGANE_METRICS_LISTEN), which the ingress never exposes.
//
// Every label is bounded: operation ids come from the spec, methods from
// the gRPC services, workers from the code. Nothing names a repo, a user
// or a path. Latency histograms carry the trace id as an exemplar when the
// request was sampled, so a slow bucket leads to a trace.
package metrics

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	dto "github.com/prometheus/client_model/go"
	"go.opentelemetry.io/otel/codes"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"

	"github.com/hyperspike/hagane/internal/tracing"
)

const ns = "hagane"

// latency are the buckets of every latency histogram, in seconds.
var latency = []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30}

// Registry holds every Hagane metric of this process.
var Registry = prometheus.NewRegistry()

var (
	httpRequests = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "http_requests_total",
		Help: "HTTP requests by kind of path (api, git, actions, mcp, registry, web), API operation, method and status class."},
		[]string{"kind", "operation", "method", "code"})
	httpDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: ns, Name: "http_request_duration_seconds",
		Help: "HTTP request latency by kind of path and API operation, to the end of the response (streams included).", Buckets: latency},
		[]string{"kind", "operation"})
	httpInFlight = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "http_requests_in_flight",
		Help: "HTTP requests being served, by kind of path."}, []string{"kind"})

	grpcCalls = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "grpc_calls_total",
		Help: "gRPC calls by direction (client: Hagane to gitdb; server: gitdb to Hagane's AuthzProvider and policy hook), method and code."},
		[]string{"direction", "method", "code"})
	grpcDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: ns, Name: "grpc_call_duration_seconds",
		Help: "gRPC unary call latency, and a stream's time to open, by direction and method.", Buckets: latency},
		[]string{"direction", "method"})

	workerRuns = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "worker_runs_total",
		Help: "Runs of each background worker, by outcome (ok, error)."}, []string{"worker", "outcome"})
	workerDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: ns, Name: "worker_run_duration_seconds",
		Help: "Time one run of a background worker took.", Buckets: latency}, []string{"worker"})
	workerLastOK = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "worker_last_success_timestamp_seconds",
		Help: "Unix time a background worker's last run ended without an error."}, []string{"worker"})
)

func init() {
	build := prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "build_info",
		Help: "1, labelled with the binary's version."}, []string{"version"})
	build.WithLabelValues(tracing.Version()).Set(1)
	Registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		build, httpRequests, httpDuration, httpInFlight, grpcCalls, grpcDuration, workerRuns, workerDuration, workerLastOK)
}

// included are other registries served with Registry: the code graph's
// (codeboard_ metrics), when hagane serve runs its parts.
var (
	includedMu sync.Mutex
	included   []prometheus.Gatherer
)

// Include serves g's metrics with Hagane's. g must have no Go or process
// collectors of its own, which Registry has.
func Include(g prometheus.Gatherer) {
	includedMu.Lock()
	defer includedMu.Unlock()
	included = append(included, g)
}

type gatherers struct{}

func (gatherers) Gather() ([]*dto.MetricFamily, error) {
	includedMu.Lock()
	gs := append(prometheus.Gatherers{Registry}, included...)
	includedMu.Unlock()
	return gs.Gather()
}

// Handler serves the registry, and those included, in OpenMetrics when the
// scraper asks for it (which carries the exemplars).
func Handler() http.Handler {
	return promhttp.HandlerFor(gatherers{}, promhttp.HandlerOpts{Registry: Registry, EnableOpenMetrics: true})
}

// Runner is Run for a worker that takes its runs as a hook, such as the
// code graph's maintainer and reference worker.
func Runner(name string) func(context.Context, func(context.Context) error) error {
	return func(ctx context.Context, f func(context.Context) error) error { return Run(ctx, name, f) }
}

// HTTP wraps next with tracing.Observed, counting and timing each request.
func HTTP(next http.Handler) http.Handler {
	inner := tracing.Observed(next, observeHTTP)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g := httpInFlight.WithLabelValues(tracing.Kind(r.URL.Path))
		g.Inc()
		defer g.Dec()
		inner.ServeHTTP(w, r)
	})
}

func observeHTTP(s tracing.Served) {
	httpRequests.WithLabelValues(s.Kind, s.Operation, method(s.Request.Method), codeClass(s.Code)).Inc()
	observe(httpDuration.WithLabelValues(s.Kind, s.Operation), s.Duration, s.TraceID)
}

// observe records d, with traceID as its exemplar when there is one.
func observe(o prometheus.Observer, d time.Duration, traceID string) {
	if e, ok := o.(prometheus.ExemplarObserver); ok && traceID != "" {
		e.ObserveWithExemplar(d.Seconds(), prometheus.Labels{"trace_id": traceID})
		return
	}
	o.Observe(d.Seconds())
}

// method bounds the method label: a client may send any token.
func method(m string) string {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodOptions:
		return m
	}
	return "other"
}

func codeClass(c int) string {
	if c < 100 || c > 599 {
		return "other"
	}
	return strconv.Itoa(c/100) + "xx"
}

// workerGate, when set, says whether worker name may run a pass now.
var workerGate atomic.Pointer[func(name string) bool]

// SetWorkerGate makes Run skip, and count as paused, each pass gate
// refuses: the maintenance mode pauses workers so (maintenance.WorkerMay).
func SetWorkerGate(gate func(name string) bool) { workerGate.Store(&gate) }

// WorkerMay says whether the gate lets worker name run now: true with no
// gate. A pass asks it of a part of its work the mode pauses apart from
// the rest, as housekeeping does of deployment_rule_timeouts.
func WorkerMay(name string) bool {
	g := workerGate.Load()
	return g == nil || (*g)(name)
}

// Run runs one pass of the background worker name: timed, counted by
// outcome, and traced when workers are (tracing.Worker). It returns f's
// error. A pass cut short by ctx ending counts for nothing.
func Run(ctx context.Context, name string, f func(context.Context) error) error {
	if g := workerGate.Load(); g != nil && !(*g)(name) {
		workerRuns.WithLabelValues(name, "paused").Inc()
		return nil
	}
	ctx, span := tracing.Worker(ctx, name)
	defer span.End()
	start := time.Now()
	err := f(ctx)
	if ctx.Err() != nil && (err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return err
	}
	tid := ""
	if sc := span.SpanContext(); sc.IsSampled() {
		tid = sc.TraceID().String()
	}
	observe(workerDuration.WithLabelValues(name), time.Since(start), tid)
	if err != nil {
		workerRuns.WithLabelValues(name, "error").Inc()
		RecordError(name, "a pass failed", err)
		span.RecordError(err)
		span.SetStatus(codes.Error, "worker failed")
		return err
	}
	workerRuns.WithLabelValues(name, "ok").Inc()
	workerLastOK.WithLabelValues(name).SetToCurrentTime()
	return nil
}

// UnaryClient and StreamClient count and time Hagane's calls to gitdb.
func UnaryClient(ctx context.Context, m string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	start := time.Now()
	err := invoker(ctx, m, req, reply, cc, opts...)
	grpcObserve(ctx, "client", m, err, time.Since(start))
	return err
}

// StreamClient: see UnaryClient. A stream is timed to its opening.
func StreamClient(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, m string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	start := time.Now()
	s, err := streamer(ctx, desc, cc, m, opts...)
	grpcObserve(ctx, "client", m, err, time.Since(start))
	return s, err
}

// UnaryServer counts and times gitdb's calls to Hagane.
func UnaryServer(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	start := time.Now()
	resp, err := handler(ctx, req)
	grpcObserve(ctx, "server", info.FullMethod, err, time.Since(start))
	return resp, err
}

// StreamServer counts gitdb's streams to Hagane, when they end.
func StreamServer(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	err := handler(srv, ss)
	grpcCalls.WithLabelValues("server", info.FullMethod, status.Code(err).String()).Inc()
	return err
}

func grpcObserve(ctx context.Context, dir, m string, err error, d time.Duration) {
	grpcCalls.WithLabelValues(dir, m, status.Code(err).String()).Inc()
	tid := tracing.TraceID(ctx)
	if !tracing.Sampled(ctx) {
		tid = ""
	}
	observe(grpcDuration.WithLabelValues(dir, m), d, tid)
}
