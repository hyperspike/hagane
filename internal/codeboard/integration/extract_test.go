package integration

import (
	"bytes"
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph/export"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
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
	// A generated file over the per-file limits (client/client.gen.go) is
	// graphed in part, as expected; anything else is a warning to fix.
	var warnings []string
	for _, w := range res.Warnings {
		if !strings.Contains(w, extract.GeneratedCapWarning) {
			warnings = append(warnings, w)
		}
	}
	if len(warnings) != 0 {
		t.Fatalf("warnings extracting this repository: %v", warnings)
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
	// The reads below cover the whole of this repository (130k nodes), which
	// on a busy four-CPU CI runner can pass DefaultQueryTimeout. This test is
	// about what they answer, not how fast.
	f.graphs.QueryTimeout = 10 * time.Minute
	r := f.ingest(t, f.writer, codegraph.IngestInput{Repo: "codeboard", Ref: "main", Extractor: extract.Version,
		Commit: c1, Full: true, Files: res.Files})
	if r.EdgesUnresolved != 0 || r.FieldsRedacted != 0 || r.NodesWritten < 1000 {
		t.Fatalf("ingest of this repository: %+v", r)
	}
	start := time.Now()
	// Until graph.maintenance() folds the ingest in, every read replays it,
	// and replaying this repository's edges overfills pgGraph's mutation
	// buffer (SQLSTATE 54000, "Graph is in read-only mode"). A pass defers
	// maintenance while a writer holds the tables, so pass until one folds.
	worker := codegraph.NewMaintainer(f.db.Graph)
	t.Cleanup(worker.Close)
	for pass := 1; ; pass++ {
		res, err := worker.RunOnce(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if res.Maintained {
			break
		}
		if pass == 60 || !res.Deferred {
			t.Fatalf("pass %d didn't maintain the graph: %+v", pass, res)
		}
		t.Logf("pass %d: maintenance deferred (%s)", pass, res.DeferredFor)
		time.Sleep(time.Second)
	}
	t.Logf("analytics of %d nodes in %s", r.NodesWritten, time.Since(start))
	ref := codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments")}

	// The worker laid the graph out, and it draws as SVG. Set
	// CODEBOARD_LAYOUT_SVG to a path to look at the drawing. This repository
	// has outgrown MaxLayoutNodes, so the layout read is the first that many.
	_, lay, err := f.graphs.Layout(context.Background(), f.writer, ref, codegraph.MaxLayoutNodes)
	if err != nil || lay.Total < 1000 || int64(len(lay.Nodes)) != min(lay.Total, int64(codegraph.MaxLayoutNodes)) ||
		(lay.Total > int64(codegraph.MaxLayoutNodes) && !lay.Truncated) || len(lay.Edges) == 0 || len(lay.Communities) == 0 {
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
	_, path, err := f.graphs.ShortestPath(context.Background(), f.writer, ref, "internal/codeboard/codegraph::Service.Ingest", "internal/codeboard/codegraph::validateRepo", 0, []string{"calls"}, true)
	if err != nil || !path.Found || path.Direction != "forward" || len(path.Steps) < 2 {
		t.Fatalf("an ingest should reach validateRepo through validate: %+v %v", path, err)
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

	// The graph worker's collector and the alert on a stalled worker are
	// joined only at the metric: the collector reaches it through the
	// descriptor it sends, and the alert references it.
	const collect, alert = "internal/codeboard/telemetry::graphCollector.Collect", "deploy/observability/codeboard-rules.yaml::alert:CodeboardGraphWorkerStalled"
	const metric = "metric:codeboard_graph_last_pass_timestamp_seconds"
	codeKinds := []string{"calls", "invokes", "indirect_call", "middleware", "defines", "references"}
	if _, path, err = f.graphs.ShortestPath(context.Background(), f.writer, ref, collect, alert, 0, codeKinds, true); err != nil || path.Found {
		t.Fatalf("a directed path from the collector to the alert: %+v %v", path, err)
	}
	_, path, err = f.graphs.ShortestPath(context.Background(), f.writer, ref, collect, alert, 0, codeKinds, false)
	if err != nil || !path.Found || path.Direction != "converging" || path.Meet != metric {
		t.Fatalf("collector to alert: %+v %v", path, err)
	}
	var keys []string
	for _, st := range path.Steps {
		keys = append(keys, st.Node.Key)
	}
	last := path.Steps[len(path.Steps)-1]
	if !slices.Contains(keys, "internal/codeboard/telemetry::graphLastPass") || !last.Reverse || last.Via != "references" || path.Steps[1].Reverse {
		t.Fatalf("collector to alert steps: %+v", path.Steps)
	}

	// The alert's tests are those of the code defining its metric, and the
	// test asserting on the metric's name comes first.
	const sampleTest = "internal/codeboard/telemetry::TestGraphCollector"
	_, onAlert, err := f.graphs.Affected(context.Background(), f.writer, ref, alert, 3, 100)
	if err != nil {
		t.Fatal(err)
	}
	var sources []string
	for _, v := range onAlert.MetricSources {
		sources = append(sources, v.Key)
	}
	if !slices.Contains(sources, "internal/codeboard/telemetry::graphLastPass") {
		t.Fatalf("alert metric sources: %v", sources)
	}
	if len(onAlert.Tests) == 0 || onAlert.Tests[0].Key != sampleTest {
		t.Fatalf("alert tests, nearest first: %+v", onAlert.Tests[:min(len(onAlert.Tests), 3)])
	}
	_, onMetric, err := f.graphs.Affected(context.Background(), f.writer, ref, metric, 3, 100)
	if err != nil || len(onMetric.Tests) == 0 || onMetric.Tests[0].Key != sampleTest {
		t.Fatalf("metric tests: %+v %v", onMetric.Tests[:min(len(onMetric.Tests), 3)], err)
	}

	// The collector exports the metric, so the alert watches it; so does a
	// change to the file defining the metrics.
	hasAlert := func(ms []codegraph.Monitor) bool {
		for _, m := range ms {
			if m.Key == alert && slices.Contains(m.Metrics, metric) {
				return true
			}
		}
		return false
	}
	_, onCollect, err := f.graphs.Affected(context.Background(), f.writer, ref, collect, 3, 100)
	if err != nil || !hasAlert(onCollect.Monitors) {
		t.Fatalf("collector monitors: %+v %v", onCollect.Monitors, err)
	}
	change, err := f.graphs.Impact(context.Background(), f.writer, codegraph.ImpactInput{RepoID: ref.RepoID,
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
	// completes.)
	_, path, err = f.graphs.ShortestPath(context.Background(), f.writer, ref, sampleTest, alert, 0, codeKinds, false)
	if err != nil || !path.Found || path.Meet != metric {
		t.Fatalf("test to alert: %+v %v", path, err)
	}
	t.Logf("test to alert: %d steps, limited %v", len(path.Steps), path.Limited)
}
