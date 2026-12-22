package security

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// TestCodeGraphReportBoundaries: stored reports are read with their graph
// and written only by the graph role, which cannot file one under another
// scope.
func TestCodeGraphReportBoundaries(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	billing := w.scopes["acme/platform/billing"]
	payments := w.scopes["acme/platform/payments"]
	ingestSmallGraph(t, codegraph.NewService(w.db.App), w.billingWriter, "acme/platform/billing", "main", strings.Repeat("a", 40), nil)
	if _, err := codegraph.NewMaintainer(w.db.Graph).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var graph uuid.UUID
	if err := w.db.Admin.QueryRow(ctx, `SELECT id FROM code_graphs WHERE repo_id = $1`, billing.ID).Scan(&graph); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := w.db.Admin.QueryRow(ctx, `SELECT count(*) FROM code_graph_reports WHERE graph_id = $1`, graph).Scan(&n); err != nil || n != 1 {
		t.Fatalf("stored reports: %d %v", n, err)
	}
	if _, err := w.db.Graph.Exec(ctx, `UPDATE code_graph_reports SET repo_id = '`+payments.ID.String()+`'`); err == nil {
		t.Error("graph role filed a report under another scope")
	}

	visible := func(p access.Caller) int {
		t.Helper()
		var c int
		if err := w.asApp(p, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM code_graph_reports`).Scan(&c)
		}); err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c := visible(w.billingWriter); c != 1 {
		t.Errorf("billing writer sees %d reports, want 1", c)
	}
	for name, p := range map[string]access.Caller{"sibling project": w.paymentsWriter, "other tenant": w.globexOwner} {
		if c := visible(p); c != 0 {
			t.Errorf("%s sees %d reports", name, c)
		}
	}
	// The app role cannot plant or change a report its readers would trust.
	for _, stmt := range []string{
		`UPDATE code_graph_reports SET report = '{}'`,
		`DELETE FROM code_graph_reports`,
		`INSERT INTO code_graph_reports (graph_id, org_id, repo_id, format, state_version, report) VALUES ('` + graph.String() + `', '` +
			billing.OrgID.String() + `', '` + billing.ID.String() + `', 1, 1, '{}')`,
	} {
		if err := w.asApp(w.billingWriter, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, stmt); return err }); err == nil {
			t.Errorf("app role: %s accepted", stmt)
		}
	}
	// Dropping deletes the report only of a graph that has been emptied.
	if err := w.asApp(w.billingWriter, func(tx pgx.Tx) error {
		var dropped int64
		if err := tx.QueryRow(ctx, `SELECT cb_drop_code_graph_report($1)`, graph).Scan(&dropped); err != nil || dropped != 0 {
			t.Errorf("report of a live graph dropped: %d %v", dropped, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.db.Admin.QueryRow(ctx, `SELECT count(*) FROM code_graph_reports WHERE graph_id = $1`, graph).Scan(&n); err != nil || n != 1 {
		t.Fatalf("stored reports after the app role's attempts: %d %v", n, err)
	}
}

// ingestSmallGraph writes a three-node graph: a file, Run and helper, with
// Run calling helper. extra adds functions (a different branch's changes).
func ingestSmallGraph(t *testing.T, gs *codegraph.Service, p access.Caller, scope, ref, commit string, extra []string) {
	t.Helper()
	nodes := []codegraph.Node{{Key: "main.go", Kind: "file", Name: "main.go"},
		{Key: "main.go::Run", Kind: "function", Name: "Run", StartLine: 3, EndLine: 5},
		{Key: "main.go::helper", Kind: "function", Name: "helper", StartLine: 7, EndLine: 9}}
	edges := []codegraph.Edge{{Src: "main.go", Dst: "main.go::Run", Kind: "contains", Provenance: "extracted", Confidence: 100},
		{Src: "main.go", Dst: "main.go::helper", Kind: "contains", Provenance: "extracted", Confidence: 100},
		{Src: "main.go::Run", Dst: "main.go::helper", Kind: "calls", Provenance: "extracted", Confidence: 100, Line: 4}}
	for i, name := range extra {
		key := "main.go::" + name
		nodes = append(nodes, codegraph.Node{Key: key, Kind: "function", Name: name, StartLine: 20 + i, EndLine: 20 + i})
		edges = append(edges, codegraph.Edge{Src: "main.go", Dst: key, Kind: "contains", Provenance: "extracted", Confidence: 100},
			codegraph.Edge{Src: key, Dst: "main.go::helper", Kind: "calls", Provenance: "extracted", Confidence: 100, Line: 20 + i})
	}
	if _, err := gs.Ingest(context.Background(), p, codegraph.IngestInput{RepoID: testdb.RepoID(scope), OrgID: testdb.OrgID(scope), Repo: "api", Ref: ref, Commit: commit, Full: true,
		Extractor: "codeboard/1", Files: []codegraph.File{{Path: "main.go", Language: "go", Nodes: nodes, Edges: edges}}}); err != nil {
		t.Fatalf("ingest %s@%s: %v", scope, ref, err)
	}
}
