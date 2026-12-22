package integration

import (
	"bytes"
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph/export"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
)

// TestExtractAndIngestThisRepository: the extractors' output for a real
// codebase (this one: Go, plus the TypeScript end-to-end tests, Python
// tooling and Markdown documentation) passes ingest validation, resolves every edge, and answers graph
// queries.
func TestExtractAndIngestThisRepository(t *testing.T) {
	// Leave out what git ignores (the built web UI, node_modules), as a sync
	// of a commit's tree and codeboard graph extract do.
	opts := extract.Options{Root: "../../.."}
	repo, err := client.OpenRepo("../../..")
	if err != nil {
		t.Fatal(err)
	}
	ignored, err := repo.Ignored("../../..")
	if err != nil {
		t.Fatal(err)
	}
	opts.Include = func(rel string) bool { return !ignored(rel) }
	res, err := extract.Extract(context.Background(), opts, languages.All()...)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("warnings extracting this repository: %v", res.Warnings)
	}
	langs := map[string]bool{}
	for _, file := range res.Files {
		langs[file.Language] = true
	}
	for _, l := range []string{"go", "typescript", "python", "markdown", "html", "css", "sql", "protobuf", "yaml"} {
		if !langs[l] {
			t.Errorf("no %s files extracted from this repository", l)
		}
	}
	f := newGraphFixture(t)
	r := f.ingest(t, f.writer, codegraph.IngestInput{Repo: "codeboard", Ref: "main", Extractor: extract.Version,
		Commit: c1, Full: true, Files: res.Files})
	if r.EdgesUnresolved != 0 || r.FieldsRedacted != 0 || r.NodesWritten < 1000 {
		t.Fatalf("ingest of this repository: %+v", r)
	}
	start := time.Now()
	if _, err := codegraph.NewMaintainer(f.db.Graph).RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Logf("analytics of %d nodes in %s", r.NodesWritten, time.Since(start))
	ref := codegraph.GraphRef{Scope: "acme/platform/payments", Repo: "codeboard"}

	// The worker laid the graph out, and it draws as SVG. Set
	// CODEBOARD_LAYOUT_SVG to a path to look at the drawing.
	_, lay, err := f.graphs.Layout(context.Background(), f.writer, ref, codegraph.MaxLayoutNodes)
	if err != nil || lay.Total < 1000 || int64(len(lay.Nodes)) != lay.Total || len(lay.Edges) == 0 || len(lay.Communities) == 0 {
		t.Fatalf("layout: %d of %d nodes, %d edges, %v", len(lay.Nodes), lay.Total, len(lay.Edges), err)
	}
	var drawn bytes.Buffer
	if _, err := f.graphs.Export(context.Background(), f.writer, ref, codegraph.ExportOptions{}, export.New(export.SVG, &drawn)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(drawn.Bytes(), []byte("<circle")) {
		t.Fatalf("SVG export draws nothing: %.300s", drawn.String())
	}
	if out := os.Getenv("CODEBOARD_LAYOUT_SVG"); out != "" {
		if err := os.WriteFile(out, drawn.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, im, err := f.graphs.Affected(context.Background(), f.writer, ref, "internal/codeboard/codegraph::validate", 2, 50)
	if err != nil {
		t.Fatal(err)
	}
	var callers []string
	for _, d := range im.Dependents {
		callers = append(callers, d.Key)
	}
	if !slices.Contains(callers, "internal/codeboard/codegraph::Service.Ingest") {
		t.Fatalf("callers of validate: %v", callers)
	}
	_, path, err := f.graphs.ShortestPath(context.Background(), f.writer, ref, "internal/codeboard/rpc::graphService.Ingest", "internal/codeboard/codegraph::validate", 0, []string{"calls"}, true)
	if err != nil || !path.Found || path.Direction != "forward" {
		t.Fatalf("the Ingest RPC should reach validate through calls: %+v %v", path, err)
	}

	// The worker scored every node; the top hub is well above average.
	_, hubs, err := f.graphs.Hubs(context.Background(), f.writer, ref, 10, false, false, false)
	if err != nil || len(hubs) == 0 || hubs[0].HubScore == nil || *hubs[0].HubScore < 5 {
		t.Fatalf("hubs: %+v %v", hubs, err)
	}
	for _, h := range hubs {
		t.Logf("hub %s score %.2f degree %d", h.Key, *h.HubScore, h.Degree)
	}
	_, byDeg, err := f.graphs.Hubs(context.Background(), f.writer, ref, 10, false, false, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range byDeg {
		t.Logf("by degree %s degree %d", h.Key, h.Degree)
	}

	// A portal route and the alert on request errors are joined only at the
	// metric: the route reaches it through its middleware, and the alert
	// references it. Along code edges, that is: through containment and
	// methods there is a directed 12-hop path by way of the decision record
	// that names the alert (code-graph-monitors.md), which pgGraph finds
	// once nothing cuts the search short (migration 00051).
	const route, alert = "internal/codeboard/portal::route:GET /login", "deploy/observability/codeboard-rules.yaml::alert:CodeboardHighErrorRate"
	codeKinds := []string{"calls", "invokes", "indirect_call", "middleware", "defines", "references"}
	if _, path, err = f.graphs.ShortestPath(context.Background(), f.writer, ref, route, alert, 0, codeKinds, true); err != nil || path.Found {
		t.Fatalf("a directed path from the route to the alert: %+v %v", path, err)
	}
	_, path, err = f.graphs.ShortestPath(context.Background(), f.writer, ref, route, alert, 0, codeKinds, false)
	if err != nil || !path.Found || path.Direction != "converging" || path.Meet != "metric:codeboard_http_requests_total" {
		t.Fatalf("route to alert: %+v %v", path, err)
	}
	var keys []string
	for _, st := range path.Steps {
		keys = append(keys, st.Node.Key)
	}
	last := path.Steps[len(path.Steps)-1]
	if !slices.Contains(keys, "internal/codeboard/telemetry::Metrics.HTTPMiddleware") || !last.Reverse || last.Via != "references" || path.Steps[1].Reverse {
		t.Fatalf("route to alert steps: %+v", path.Steps)
	}

	// The alert's tests are those of the code defining its metric, and the
	// test asserting on the metric's name comes first.
	const sampleTest = "internal/codeboard/integration/security::TestTelemetrySampleWorkload"
	_, onAlert, err := f.graphs.Affected(context.Background(), f.writer, ref, alert, 3, 100)
	if err != nil {
		t.Fatal(err)
	}
	var sources []string
	for _, v := range onAlert.MetricSources {
		sources = append(sources, v.Key)
	}
	if !slices.Contains(sources, "internal/codeboard/telemetry::Metrics.httpRequests") {
		t.Fatalf("alert metric sources: %v", sources)
	}
	if len(onAlert.Tests) == 0 || onAlert.Tests[0].Key != sampleTest {
		t.Fatalf("alert tests, nearest first: %+v", onAlert.Tests[:min(len(onAlert.Tests), 3)])
	}
	_, onMetric, err := f.graphs.Affected(context.Background(), f.writer, ref, "metric:codeboard_http_requests_total", 3, 100)
	if err != nil || len(onMetric.Tests) == 0 || onMetric.Tests[0].Key != sampleTest {
		t.Fatalf("metric tests: %+v %v", onMetric.Tests[:min(len(onMetric.Tests), 3)], err)
	}

	// The route records the metric through its middleware, so the alert
	// watches it; so does a change to the file defining the metrics.
	hasAlert := func(ms []codegraph.Monitor) bool {
		for _, m := range ms {
			if m.Key == alert && slices.Contains(m.Metrics, "metric:codeboard_http_requests_total") {
				return true
			}
		}
		return false
	}
	_, onRoute, err := f.graphs.Affected(context.Background(), f.writer, ref, route, 3, 100)
	if err != nil || !hasAlert(onRoute.Monitors) {
		t.Fatalf("route monitors: %+v %v", onRoute.Monitors, err)
	}
	change, err := f.graphs.Impact(context.Background(), f.writer, codegraph.ImpactInput{Scope: ref.Scope, Repo: ref.Repo,
		Files: []string{"internal/codeboard/telemetry/metrics.go"}})
	if err != nil || !hasAlert(change.Monitors) {
		t.Fatalf("impact monitors: %+v %v", change.Monitors, err)
	}
	_, onValidate, err := f.graphs.Affected(context.Background(), f.writer, ref, "internal/codeboard/codegraph::validate", 3, 100)
	if err != nil || len(onValidate.Monitors) != 0 {
		t.Fatalf("validate records no metric: %+v %v", onValidate.Monitors, err)
	}

	// The test reaches the alert, along code edges, only by turning at the
	// metric. (Before migration 00051 the forward search ran into pgGraph's
	// per-query memory limit under RLS; through the reader functions it
	// completes, and with containment it finds a directed path by way of
	// a document, as from the route above.)
	_, path, err = f.graphs.ShortestPath(context.Background(), f.writer, ref, sampleTest, alert, 0, codeKinds, false)
	if err != nil || !path.Found || path.Meet != "metric:codeboard_http_requests_total" {
		t.Fatalf("test to alert: %+v %v", path, err)
	}
	t.Logf("test to alert: %d steps, limited %v", len(path.Steps), path.Limited)
}
