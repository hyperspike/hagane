package security

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	portalpkg "github.com/hyperspike/hagane/internal/codeboard/portal"
	"github.com/hyperspike/hagane/internal/codeboard/portal/apigen"
)

// TestPortalGraphReportCache: a stored report is revalidated with its ETag,
// but only after the caller's access is checked, so an If-None-Match from
// someone who cannot read the graph gets 404, never 304; a report built
// per request (analytics pending) is not cacheable at all.
func TestPortalGraphReportCache(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	gs := codegraph.NewService(w.db.App, w.svc)
	scope := "acme/platform/payments"
	ingestSmallGraph(t, gs, w.paymentsWriter, scope, "main", strings.Repeat("a", 40), nil)
	maint := codegraph.NewMaintainer(w.db.Graph)
	if res, err := maint.RunOnce(ctx); err != nil || res.Reports != 1 || len(res.ReportFailures) != 0 {
		t.Fatalf("pass: %+v %v", res, err)
	}
	url := w.servePortal(portalpkg.Config{})
	reader := w.browser(url, w.paymentsReader)
	report := "/graph/report?" + scopeQuery(scope, "repo", "api")
	markdown := "/graph/report/markdown?" + scopeQuery(scope, "repo", "api")

	r := reader.apiGet(report)
	etag := r.Header.Get("ETag")
	if r.Status != 200 || !strings.HasPrefix(etag, `W/"`) || r.Header.Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("stored report: %d etag %q cache %q", r.Status, etag, r.Header.Get("Cache-Control"))
	}
	if r := reader.apiGet(report, "If-None-Match", etag); r.Status != http.StatusNotModified || r.Body != "" || r.Header.Get("ETag") != etag {
		t.Errorf("revalidation: %d %q etag %q", r.Status, clipBody(r.Body), r.Header.Get("ETag"))
	}
	if r := reader.apiGet(report, "If-None-Match", `"other", `+strings.TrimPrefix(etag, "W/")); r.Status != http.StatusNotModified {
		t.Errorf("revalidation in a list, strong form: %d", r.Status)
	}
	if r := reader.apiGet(report, "If-None-Match", `W/"other"`); r.Status != 200 {
		t.Errorf("another tag: %d", r.Status)
	}

	// The Markdown has a tag of its own.
	md := reader.apiGet(markdown)
	mdTag := md.Header.Get("ETag")
	if md.Status != 200 || mdTag == "" || mdTag == etag {
		t.Fatalf("markdown: %d etag %q (json %q)", md.Status, mdTag, etag)
	}
	if r := reader.apiGet(markdown, "If-None-Match", mdTag); r.Status != http.StatusNotModified {
		t.Errorf("markdown revalidation: %d", r.Status)
	}
	if r := reader.apiGet(markdown, "If-None-Match", etag); r.Status != 200 {
		t.Errorf("json tag revalidated the markdown: %d", r.Status)
	}

	// Outsiders get what they would without the header.
	for name, p := range map[string]memory.Principal{"sibling project": w.billingWriter, "other tenant": w.globexOwner} {
		b := w.browser(url, p)
		for _, path := range []string{report, markdown} {
			for _, inm := range []string{etag, mdTag, "*"} {
				wantAPIError(t, name+" revalidating "+path, b.apiGet(path, "If-None-Match", inm), http.StatusNotFound, apigen.ErrorErrorNotFound)
			}
		}
	}

	// A new ingest: built per request, not cacheable, until the worker stores it.
	if _, err := gs.Ingest(ctx, w.paymentsWriter, codegraph.IngestInput{Scope: scope, Repo: "api", Ref: "main",
		Commit: strings.Repeat("b", 40), BaseCommit: strings.Repeat("a", 40), Extractor: "codeboard/1",
		Files: []codegraph.File{{Path: "added.go", Language: "go", Nodes: []codegraph.Node{{Key: "added.go", Kind: "file", Name: "added.go"},
			{Key: "added.go::Added", Kind: "function", Name: "Added", StartLine: 1, EndLine: 2}},
			Edges: []codegraph.Edge{{Src: "added.go", Dst: "added.go::Added", Kind: "contains", Provenance: "extracted", Confidence: 100}}}}}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{report, markdown} {
		r := reader.apiGet(path, "If-None-Match", etag+", "+mdTag)
		if r.Status != 200 || r.Header.Get("ETag") != "" || r.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s while pending: %d etag %q cache %q", path, r.Status, r.Header.Get("ETag"), r.Header.Get("Cache-Control"))
		}
	}
	if _, err := maint.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	r = reader.apiGet(report, "If-None-Match", etag)
	if next := r.Header.Get("ETag"); r.Status != 200 || next == "" || next == etag || !strings.Contains(r.Body, "Added") {
		t.Errorf("after the next pass: %d etag %q (was %q)", r.Status, next, etag)
	}
}

// TestCodeGraphReportBoundaries: stored reports are read with their graph
// and written only by the graph role, which cannot file one under another
// scope.
func TestCodeGraphReportBoundaries(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	billing := w.scopes["acme/platform/billing"]
	payments := w.scopes["acme/platform/payments"]
	ingestSmallGraph(t, codegraph.NewService(w.db.App, w.svc), w.billingWriter, "acme/platform/billing", "main", strings.Repeat("a", 40), nil)
	if _, err := codegraph.NewMaintainer(w.db.Graph).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var graph uuid.UUID
	if err := w.db.Admin.QueryRow(ctx, `SELECT id FROM code_graphs WHERE scope_id = $1`, billing.ID).Scan(&graph); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := w.db.Admin.QueryRow(ctx, `SELECT count(*) FROM code_graph_reports WHERE graph_id = $1`, graph).Scan(&n); err != nil || n != 1 {
		t.Fatalf("stored reports: %d %v", n, err)
	}
	if _, err := w.db.Graph.Exec(ctx, `UPDATE code_graph_reports SET scope_id = '`+payments.ID.String()+`'`); err == nil {
		t.Error("graph role filed a report under another scope")
	}

	visible := func(p memory.Principal) int {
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
	for name, p := range map[string]memory.Principal{"sibling project": w.paymentsWriter, "other tenant": w.globexOwner} {
		if c := visible(p); c != 0 {
			t.Errorf("%s sees %d reports", name, c)
		}
	}
	// The app role cannot plant or change a report its readers would trust.
	for _, stmt := range []string{
		`UPDATE code_graph_reports SET report = '{}'`,
		`DELETE FROM code_graph_reports`,
		`INSERT INTO code_graph_reports (graph_id, org_id, scope_id, format, state_version, report) VALUES ('` + graph.String() + `', '` +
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
