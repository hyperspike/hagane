package metrics

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/hyperspike/hagane/internal/codeboard/telemetry"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/store/pgtest"
	"github.com/hyperspike/hagane/internal/tracing"
)

// The tracing package's Tracer binds to the first provider set, so one
// provider serves every test, forwarding to the running test's recorder.
var current atomic.Pointer[tracetest.SpanRecorder]

type forward struct{}

func (forward) OnStart(ctx context.Context, s sdktrace.ReadWriteSpan) { current.Load().OnStart(ctx, s) }
func (forward) OnEnd(s sdktrace.ReadOnlySpan)                         { current.Load().OnEnd(s) }
func (forward) Shutdown(context.Context) error                        { return nil }
func (forward) ForceFlush(context.Context) error                      { return nil }

func TestMain(m *testing.M) {
	current.Store(tracetest.NewSpanRecorder())
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(forward{})))
	code := m.Run()
	pgtest.Close()
	os.Exit(code)
}

func record() *tracetest.SpanRecorder {
	rec := tracetest.NewSpanRecorder()
	current.Store(rec)
	return rec
}

// Requests are counted by kind and operation, never by path, and a
// client's made-up method is "other".
func TestHTTPLabels(t *testing.T) {
	h := HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/repos/acme/widgets":
			tracing.Operation(r.Context(), "getRepo")
		case "/api/v1/nope":
			w.WriteHeader(http.StatusNotFound)
		case "/acme/widgets.git/info/refs":
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	before := testutil.ToFloat64(httpRequests.WithLabelValues("api", "getRepo", "GET", "2xx"))
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/v1/repos/acme/widgets"}, {"GET", "/api/v1/repos/acme/widgets"},
		{"GET", "/api/v1/nope"}, {"BREW", "/acme/widgets.git/info/refs"}, {"GET", "/acme/widgets/issues/1"},
	} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(c.method, c.path, nil))
	}
	for _, c := range []struct {
		labels []string
		want   float64
	}{
		{[]string{"api", "getRepo", "GET", "2xx"}, before + 2},
		{[]string{"api", "", "GET", "4xx"}, 1},
		{[]string{"git", "", "other", "5xx"}, 1},
		{[]string{"web", "", "GET", "2xx"}, 1},
	} {
		if got := testutil.ToFloat64(httpRequests.WithLabelValues(c.labels...)); got != c.want {
			t.Errorf("%v: %v requests, want %v", c.labels, got, c.want)
		}
	}
	if n := testutil.CollectAndCount(httpDuration, ns+"_http_request_duration_seconds"); n < 4 {
		t.Errorf("%d latency series, want one per kind and operation", n)
	}
	if got := testutil.ToFloat64(httpInFlight.WithLabelValues("api")); got != 0 {
		t.Errorf("%v API requests in flight after they all ended", got)
	}
}

// A sampled request's latency carries its trace id as an exemplar.
func TestHTTPExemplar(t *testing.T) {
	rec := record()

	h := HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tracing.Operation(r.Context(), "exemplarTest")
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/v1/x", nil))
	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("%d spans, want 1", len(spans))
	}
	var m dto.Metric
	if err := httpDuration.WithLabelValues("api", "exemplarTest").(prometheus.Histogram).Write(&m); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, b := range m.GetHistogram().GetBucket() {
		if e := b.GetExemplar(); e != nil {
			for _, l := range e.GetLabel() {
				found = found || (l.GetName() == "trace_id" && l.GetValue() == spans[0].SpanContext().TraceID().String())
			}
		}
	}
	if !found {
		t.Errorf("no exemplar with the request's trace id %s", spans[0].SpanContext().TraceID())
	}
}

// A worker's run is counted by outcome; one that ctx cut short isn't.
func TestRun(t *testing.T) {
	ctx := context.Background()
	if err := Run(ctx, "test_ok", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	if err := Run(ctx, "test_err", func(context.Context) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("Run returned %v, want f's error", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	_ = Run(cctx, "test_cancel", func(ctx context.Context) error { return ctx.Err() })

	for _, c := range []struct {
		worker, outcome string
		want            float64
	}{{"test_ok", "ok", 1}, {"test_err", "error", 1}, {"test_err", "ok", 0}, {"test_cancel", "ok", 0}, {"test_cancel", "error", 0}} {
		if got := testutil.ToFloat64(workerRuns.WithLabelValues(c.worker, c.outcome)); got != c.want {
			t.Errorf("%s %s: %v runs, want %v", c.worker, c.outcome, got, c.want)
		}
	}
	if got := testutil.ToFloat64(workerLastOK.WithLabelValues("test_ok")); time.Since(time.Unix(int64(got), 0)) > time.Minute {
		t.Errorf("last success %v, want now", got)
	}
}

// With worker tracing on, each run is its own trace, even inside a
// request's; off, a run records nothing and leaves ctx's span alone.
func TestRunTraces(t *testing.T) {
	rec := record()
	t.Cleanup(func() { tracing.TraceWorkers(false) })

	ctx, parent := otel.Tracer("test").Start(context.Background(), "parent")
	_ = Run(ctx, "traced_off", func(ctx context.Context) error { return nil })
	if n := len(rec.Ended()); n != 0 {
		t.Fatalf("%d spans ended with worker tracing off (the parent's ended too?)", n)
	}
	tracing.TraceWorkers(true)
	_ = Run(ctx, "traced_on", func(context.Context) error { return errors.New("boom") })
	parent.End()
	var w sdktrace.ReadOnlySpan
	for _, s := range rec.Ended() {
		if s.Name() == "worker traced_on" {
			w = s
		}
	}
	if w == nil {
		t.Fatal("no span for the run")
	}
	if w.Parent().IsValid() || w.SpanContext().TraceID() == parent.SpanContext().TraceID() {
		t.Error("the run's span is in the caller's trace, want a trace of its own")
	}
	if w.Status().Code.String() != "Error" {
		t.Errorf("status %v, want Error", w.Status())
	}
}

func TestGRPCInterceptors(t *testing.T) {
	ctx := context.Background()
	m := "/gitdb.v1.RepoService/GetRef"
	_ = UnaryClient(ctx, m, nil, nil, nil, func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error {
		return status.Error(codes.NotFound, "no")
	})
	_, _ = UnaryServer(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/gitdb.authz.v1.AuthzProvider/Check"},
		func(context.Context, any) (any, error) { return nil, nil })
	if got := testutil.ToFloat64(grpcCalls.WithLabelValues("client", m, "NotFound")); got != 1 {
		t.Errorf("%v client calls, want 1", got)
	}
	if got := testutil.ToFloat64(grpcCalls.WithLabelValues("server", "/gitdb.authz.v1.AuthzProvider/Check", "OK")); got != 1 {
		t.Errorf("%v server calls, want 1", got)
	}
}

// Every metric is Hagane's, and the registry gathers without error.
func TestRegistry(t *testing.T) {
	mfs, err := Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		n := mf.GetName()
		if !strings.HasPrefix(n, "hagane_") && !strings.HasPrefix(n, "go_") && !strings.HasPrefix(n, "process_") {
			t.Errorf("metric %s isn't Hagane's", n)
		}
	}
}

func TestOps(t *testing.T) {
	ready := errors.New("no database")
	srv := httptest.NewServer(Ops(func(context.Context) error { return ready }))
	defer srv.Close()
	get := func(p string) (int, string) {
		t.Helper()
		resp, err := http.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if c, _ := get("/healthz"); c != 200 {
		t.Errorf("/healthz %d", c)
	}
	if c, _ := get("/readyz"); c != 503 {
		t.Errorf("/readyz %d while not ready", c)
	}
	ready = nil
	if c, _ := get("/readyz"); c != 200 {
		t.Errorf("/readyz %d when ready", c)
	}
	if c, body := get("/metrics"); c != 200 || !strings.Contains(body, "hagane_build_info") {
		t.Errorf("/metrics %d, without hagane_build_info", c)
	}
}

// The queues are read as hagane_app across enterprises, a class with no
// work still reported.
func TestBacklogs(t *testing.T) {
	ctx := context.Background()
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(ctx, d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	// Two standard runners, one seen just now; an agent runner long gone.
	for _, r := range []struct {
		name, class string
		seen        time.Duration
		deleted     bool
	}{{"fresh", "standard", 0, false}, {"stale", "standard", time.Hour, false}, {"gone", "standard", 0, true}} {
		_, err := d.Super.Exec(ctx, `INSERT INTO runners (enterprise_id, class, name, token_hash, created_at, last_seen_at, deleted_at)
			VALUES ($1, $2, $3, $4, $5, $6, CASE WHEN $7 THEN $5::timestamptz END)`,
			fixture.EnterpriseAcme, r.class, r.name, make([]byte, 32), now.Add(-2*time.Hour), now.Add(-r.seen), r.deleted)
		if err != nil {
			t.Fatal(err)
		}
	}
	var issue string
	if err := d.Super.QueryRow(ctx, `INSERT INTO issues (repo_id, number, title, author_id, created_at, updated_at)
		VALUES ($1, 9001, 'queued mail', $2, $3, $3) RETURNING id::text`, fixture.RepoWidgets, fixture.Alice, now).Scan(&issue); err != nil {
		t.Fatalf("an issue: %v", err)
	}
	if _, err := d.Super.Exec(ctx, `INSERT INTO email_queue (principal_id, issue_id, reason, event, part, due_at)
		VALUES ($1, $2, 'mention', 'comment', 'comment', $3), ($1, $2, 'mention', 'comment', 'comment', $4)`,
		fixture.Alice, issue, now.Add(-time.Minute), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	reg := prometheus.NewRegistry()
	reg.MustRegister(&backlogCollector{q: db.New(d.App), fresh: time.Hour, now: func() time.Time { return now }})
	got := gather(t, reg)
	for k, want := range map[string]float64{
		"hagane_queue_scrape_ok":                     1,
		"hagane_queue_waiting//emails":               1,
		"hagane_queue_waiting//webhook_deliveries":   0,
		"hagane_queue_waiting/standard/actions_jobs": 0,
		"hagane_queue_waiting/agent/actions_jobs":    0,
		"hagane_actions_runners_online/standard":     1,
		"hagane_actions_runners_registered/standard": 2,
		"hagane_actions_runners_online/agent":        0,
	} {
		if v, ok := got[k]; !ok || v != want {
			t.Errorf("%s = %v (present %v), want %v", k, v, ok, want)
		}
	}
	if v := got["hagane_queue_oldest_waiting_seconds//emails"]; v < 59 || v > 61 {
		t.Errorf("oldest email waited %vs, want 60", v)
	}
	// A second scrape inside fresh is the first read's, though the queue
	// has changed.
	if _, err := d.Super.Exec(ctx, `DELETE FROM email_queue`); err != nil {
		t.Fatal(err)
	}
	if v := gather(t, reg)["hagane_queue_waiting//emails"]; v != 1 {
		t.Errorf("the second scrape read again: %v emails waiting", v)
	}
}

// gather is reg's gauges by name and label values, in the labels' order
// of name (class, then queue).
func gather(t *testing.T, reg *prometheus.Registry) map[string]float64 {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, mf := range mfs {
		for _, m := range mf.GetMetric() {
			k := mf.GetName()
			for _, l := range m.GetLabel() {
				k += "/" + l.GetValue()
			}
			got[k] = m.GetGauge().GetValue()
		}
	}
	return got
}

// The code graph's metrics are served with Hagane's: the two registries
// gather together, with Go's and the process's metrics once.
func TestIncludeCodeboard(t *testing.T) {
	cb := telemetry.NewEmbedded("v1")
	cb.Running("graph")
	cb.Lookup("find", "exact", time.Millisecond)
	Include(cb.Registry)
	mfs, err := gatherers{}.Gather()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, mf := range mfs {
		seen[mf.GetName()]++
	}
	for _, n := range []string{"hagane_build_info", "codeboard_build_info", "codeboard_lookup_duration_seconds", "go_goroutines"} {
		if seen[n] != 1 {
			t.Errorf("%s gathered %d times, want once", n, seen[n])
		}
	}
	if seen["codeboard_ready"] != 0 {
		t.Error("codeboard_ready served by Hagane, whose readiness is /readyz")
	}
}

// Runner autoscaling's metrics: jobs by class and runs-on label set
// (sorted, whatever order runs-on named them), and busy runners.
func TestRunnerDemandMetrics(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(ctx, d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	var run int64
	if err := d.Super.QueryRow(ctx, `INSERT INTO workflow_runs (enterprise_id, repo_id, number, workflow, event, sha, source_sha, trust, created_at)
		VALUES ($1, $2, 1, 'ci.yml', 'push', 'a', 'a', 'trusted', $3) RETURNING id`, fixture.EnterpriseAcme, fixture.RepoWidgets, now).Scan(&run); err != nil {
		t.Fatal(err)
	}
	var runner int64
	if err := d.Super.QueryRow(ctx, `INSERT INTO runners (enterprise_id, class, name, token_hash, created_at, last_seen_at)
		VALUES ($1, 'standard', 'r', $2, $3, $3) RETURNING id`, fixture.EnterpriseAcme, make([]byte, 32), now).Scan(&runner); err != nil {
		t.Fatal(err)
	}
	for i, j := range []struct {
		runsOn []string
		status string
		ago    time.Duration
	}{
		{[]string{"linux", "big"}, "queued", time.Minute},
		{[]string{"big", "linux"}, "queued", 2 * time.Minute},
		{[]string{"linux"}, "running", 0},
	} {
		var job int64
		if err := d.Super.QueryRow(ctx, `INSERT INTO workflow_jobs (run_id, enterprise_id, repo_id, job_key, name, payload, runs_on, class, status, created_at, queued_at)
			VALUES ($1, $2, $3, $4, $4, '', $5, 'standard', $6, $7, $7) RETURNING id`,
			run, fixture.EnterpriseAcme, fixture.RepoWidgets, fmt.Sprint("j", i), j.runsOn, j.status, now.Add(-j.ago)).Scan(&job); err != nil {
			t.Fatal(err)
		}
		if j.status == "running" {
			if _, err := d.Super.Exec(ctx, `INSERT INTO job_tasks (job_id, enterprise_id, repo_id, attempt, runner_id, started_at, updated_at)
				VALUES ($1, $2, $3, 1, $4, $5, $5)`, job, fixture.EnterpriseAcme, fixture.RepoWidgets, runner, now); err != nil {
				t.Fatal(err)
			}
		}
	}
	reg := prometheus.NewRegistry()
	reg.MustRegister(&backlogCollector{q: db.New(d.App), fresh: time.Hour, now: func() time.Time { return now }})
	got := gather(t, reg)
	for k, want := range map[string]float64{
		"hagane_actions_jobs_queued/standard/big,linux":  2,
		"hagane_actions_jobs_running/standard/big,linux": 0,
		"hagane_actions_jobs_running/standard/linux":     1,
		"hagane_actions_jobs_queued/standard/linux":      0,
		"hagane_actions_runners_busy/standard":           1,
		"hagane_actions_runners_busy/agent":              0,
	} {
		if v, ok := got[k]; !ok || v != want {
			t.Errorf("%s = %v (present %v), want %v", k, v, ok, want)
		}
	}
	if v := got["hagane_actions_jobs_oldest_queued_seconds/standard/big,linux"]; v < 119 || v > 121 {
		t.Errorf("the oldest big,linux job waited %vs, want 120", v)
	}
}
