package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
)

// TestCodeGraphReportStored: the graph worker stores the report once a
// graph's analytics are current, readers get it while it still describes
// the graph, and whatever changes the graph (an ingest, similarity edges,
// a new report format, a drop) stops it being served until the worker
// stores a new one. Analytics due again with the same state serve it
// marked refreshing.
func TestCodeGraphReportStored(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	scope := "acme/platform/payments"
	ref := codegraph.GraphRef{Scope: scope}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: communityRepo()})
	m := codegraph.NewMaintainer(f.db.Graph)

	report := func() (codegraph.Graph, codegraph.Report) {
		t.Helper()
		g, r, err := f.graphs.GraphReport(ctx, f.writer, ref)
		if err != nil {
			t.Fatal(err)
		}
		return g, r
	}
	pass := func(wantReports int) {
		t.Helper()
		res, err := m.RunOnce(ctx)
		if err != nil || res.Reports != wantReports || len(res.ReportFailures) != 0 {
			t.Fatalf("pass: %d reports (want %d), failures %v, %v", res.Reports, wantReports, res.ReportFailures, err)
		}
	}
	if g, r := report(); !g.AnalyticsPending || r.Tag() != "" {
		t.Fatalf("pending report tagged %q", r.Tag())
	}
	pass(1)
	g, stored := report()
	if stored.Tag() == "" || len(stored.Communities) == 0 {
		t.Fatalf("stored report: tag %q, %d communities", stored.Tag(), len(stored.Communities))
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := f.db.Admin.Exec(ctx, sql, g.ID); err != nil {
			t.Fatal(err)
		}
	}

	// A report of another format is not served; the one built instead is
	// what was stored.
	exec(`UPDATE code_graph_reports SET format = 0 WHERE graph_id = $1`)
	_, fresh := report()
	if fresh.Tag() != "" {
		t.Errorf("report of an old format served: %q", fresh.Tag())
	}
	a, _ := json.Marshal(stored)
	b, _ := json.Marshal(fresh)
	if string(a) != string(b) {
		t.Errorf("stored report differs from a fresh one:\nstored %s\nfresh  %s", a, b)
	}
	pass(1)
	pass(0) // nothing stale
	_, r := report()
	tag := r.Tag()
	if tag == "" || tag == stored.Tag() {
		t.Fatalf("rebuilt report tag %q (was %q)", tag, stored.Tag())
	}

	// Similarity edges change the graph without a new state version: the
	// stored report is not served until the worker stores a new one.
	exec(`UPDATE code_graphs SET similarity_at = now() WHERE id = $1`)
	if _, r := report(); r.Tag() != "" {
		t.Error("after new similarity edges: stale report served")
	}
	pass(1)
	if _, r = report(); r.Tag() == "" || r.Tag() == tag || r.Refreshing {
		t.Errorf("after new similarity edges: tag %q (was %q), refreshing %v", r.Tag(), tag, r.Refreshing)
	}
	tag = r.Tag()

	// Resolved dependency uses make analytics due again, with the same
	// state: the stored report is still served, marked refreshing and
	// tagged apart, until the worker refreshes the analytics and stores a
	// new one.
	exec(`UPDATE code_graphs SET analytics_due = true WHERE id = $1`)
	g, r = report()
	if !g.AnalyticsPending || !r.Refreshing || r.Tag() == "" || r.Tag() == tag || len(r.Communities) == 0 {
		t.Errorf("while analytics are due again: pending %v, refreshing %v, tag %q (was %q), %d communities",
			g.AnalyticsPending, r.Refreshing, r.Tag(), tag, len(r.Communities))
	}
	pass(1)
	if _, r = report(); r.Tag() == "" || r.Tag() == tag || r.Refreshing {
		t.Errorf("after the refresh: tag %q (was %q), refreshing %v", r.Tag(), tag, r.Refreshing)
	}
	tag = r.Tag()

	// An ingest.
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c2, BaseCommit: c1, Full: true, Files: communityRepo()})
	if _, r := report(); r.Tag() != "" {
		t.Error("report of the previous commit served")
	}
	pass(1)
	if _, r := report(); r.Tag() == "" || r.Tag() == tag {
		t.Errorf("after an ingest: tag %q (was %q)", r.Tag(), tag)
	}

	// Dropping the graph deletes its report: it names the graph's code.
	maintainer := f.member(t, "Payments maintainer", scope, memory.RoleMaintainer, false)
	if _, err := f.graphs.DropGraphs(ctx, maintainer, scope, "payments-api", "main"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.db.Admin.QueryRow(ctx, `SELECT count(*) FROM code_graph_reports WHERE graph_id = $1`, g.ID).Scan(&n); err != nil || n != 0 {
		t.Errorf("reports after the drop: %d %v", n, err)
	}
	pass(0) // a dropped graph gets none
}

// TestCodeGraphReportRepositoriesFirst: while the reference worker ingests
// dependency graphs faster than the graph worker stores reports, a
// repository's graph still gets its report in the next pass. The queue
// once took the most recently changed graphs first, and the dependency
// graphs, always newer, filled every batch.
func TestCodeGraphReportRepositoriesFirst(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	tier, _, err := reference.InitTier(ctx, f.db.Operator, "public-deps", "Public dependencies")
	if err != nil {
		t.Fatal(err)
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: communityRepo()})
	deps := codegraph.NewService(f.db.Reference, nil)
	for i := range 12 { // more than a pass stores
		if _, err := deps.IngestReference(ctx, tier.PrincipalID, tier.OrgID, codegraph.IngestInput{Scope: tier.OrgID.String(),
			Repo: fmt.Sprintf("go:example.com/m%d", i), Ref: "v1.0.0", Commit: strings.Repeat(fmt.Sprintf("%x", i%16), 40),
			Full: true, Extractor: extract.Version, Files: communityRepo()}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := codegraph.NewMaintainer(f.db.Graph).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if _, r, err := f.graphs.GraphReport(ctx, f.writer, codegraph.GraphRef{Scope: "acme/platform/payments"}); err != nil || r.Tag() == "" {
		t.Errorf("the repository's report was not stored in the first pass: tag %q, %v", r.Tag(), err)
	}
}
