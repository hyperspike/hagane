package security

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/sourcepolicy"
)

// TestStoredSourceBoundaries: stored source is read only with a role on
// its scope (not inherited reading), written only by writers in their own
// name and only under its own hash, never updated or deleted by the app;
// lowering a mode purges scopes below even when the maintainer cannot see
// them; the graph worker removes only unreferenced blobs.
func TestStoredSourceBoundaries(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	team, payments := w.scopes["acme/platform"], w.scopes["acme/platform/payments"]
	put := func(p memory.Principal, sc memory.Scope, content string) error {
		return w.asAppCommit(p, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO code_blobs (scope_id, org_id, sha256, content, created_by)
				VALUES ($1, $2, sha256($3::bytea), $3::bytea, cb_principal())`, sc.ID, sc.OrgID, []byte(content))
			return err
		})
	}
	if err := put(w.teamMaintainer, team, "team file"); err != nil {
		t.Fatalf("team maintainer stores a file: %v", err)
	}
	if err := put(w.paymentsWriter, payments, "payments file"); err != nil {
		t.Fatalf("payments writer stores a file: %v", err)
	}
	refused := func(name string, p memory.Principal, sql string, args ...any) {
		t.Helper()
		if err := w.asApp(p, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, sql, args...); return err }); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	refused("reader stores a file", w.paymentsReader,
		`INSERT INTO code_blobs (scope_id, org_id, sha256, content, created_by) VALUES ($1, $2, sha256('x'::bytea), 'x', cb_principal())`,
		payments.ID, payments.OrgID)
	refused("file stored under another hash", w.paymentsWriter,
		`INSERT INTO code_blobs (scope_id, org_id, sha256, content, created_by) VALUES ($1, $2, sha256('y'::bytea), 'x', cb_principal())`,
		payments.ID, payments.OrgID)
	refused("file stored in another's name", w.paymentsWriter,
		`INSERT INTO code_blobs (scope_id, org_id, sha256, content, created_by) VALUES ($1, $2, sha256('z'::bytea), 'z', $3)`,
		payments.ID, payments.OrgID, w.owner.ID)
	refused("app updates a file", w.paymentsWriter, `UPDATE code_blobs SET content = content`)
	refused("app deletes a file", w.paymentsWriter, `DELETE FROM code_blobs`)
	refused("writer purges", w.paymentsWriter, `SELECT cb_purge_scope_blobs($1, 'off', 'off')`, payments.ID)

	visible := func(p memory.Principal, sc memory.Scope) int {
		var n int
		if err := w.asApp(p, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM code_blobs WHERE scope_id = $1`, sc.ID).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// Source does not inherit: payments' reader reads platform's graph, not
	// its files; the team's reader does.
	if n := visible(w.paymentsReader, team); n != 0 {
		t.Errorf("inherited reader sees %d of the team's files", n)
	}
	if n := visible(w.teamReader, team); n != 1 {
		t.Errorf("team reader sees %d of the team's files, want 1", n)
	}
	if n := visible(w.paymentsReader, payments); n != 1 {
		t.Errorf("payments reader sees %d of its files, want 1", n)
	}

	// The SQL mode function agrees with the service.
	pol := sourcepolicy.New(w.db.App, sourcepolicy.Deployment{})
	if _, err := pol.SetMode(ctx, w.paymentsMaint, "acme/platform/payments", "index"); err != nil {
		t.Fatal(err)
	}
	for _, sc := range []memory.Scope{w.scopes["acme"], team, payments} {
		var sqlMode string
		if err := w.db.Operator.QueryRow(ctx, `SELECT cb_source_mode($1, 'full', 'full')`, sc.ID).Scan(&sqlMode); err != nil {
			t.Fatal(err)
		}
		goMode, err := pol.Effective(ctx, w.owner, sc.Path)
		if err != nil || goMode.Mode != sqlMode {
			t.Errorf("%s: SQL %s, service %+v %v", sc.Path, sqlMode, goMode, err)
		}
	}
	// Setting payments to index purged its file.
	var left int
	if err := w.db.Operator.QueryRow(ctx, `SELECT count(*) FROM code_blobs WHERE scope_id = $1`, payments.ID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("payments files after index: %d, %v", left, err)
	}
	if _, err := pol.SetMode(ctx, w.paymentsMaint, "acme/platform/payments", "inherit"); err != nil {
		t.Fatal(err)
	}
	if err := put(w.paymentsWriter, payments, "payments file"); err != nil {
		t.Fatal(err)
	}
	// The team's maintainer (not cascading: payments is invisible to them)
	// turns the team off; payments inherits off and is purged too.
	if n := visible(w.teamMaintainer, payments); n != 0 {
		t.Fatalf("team maintainer should not see payments' files (%d)", n)
	}
	if _, err := pol.SetMode(ctx, w.teamMaintainer, "acme/platform", "off"); err != nil {
		t.Fatal(err)
	}
	if err := w.db.Operator.QueryRow(ctx, `SELECT count(*) FROM code_blobs`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("files left after the team turned source off: %d, %v", left, err)
	}

	// graph_grep's function checks access itself (it bypasses RLS to use
	// its index): a role on the graph's own scope, never inherited.
	g := w.newCodeGraph(w.paymentsWriter, "acme/platform/payments", "pay-svc", "main", "a")
	grep := func(p memory.Principal) error {
		return w.asApp(p, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT * FROM cb_grep_graph_source($1, 'file', false, false, '', 10)`, g.graph)
			if err == nil {
				rows.Close()
				err = rows.Err()
			}
			return err
		})
	}
	if err := grep(w.paymentsReader); err != nil {
		t.Errorf("payments reader searching its graph: %v", err)
	}
	if err := grep(w.teamReader); err == nil {
		t.Error("a reader of the team searched a project's source")
	}

	// The graph worker removes unreferenced files, and only those.
	if _, err := pol.SetMode(ctx, w.teamMaintainer, "acme/platform", "inherit"); err != nil {
		t.Fatal(err)
	}
	if err := put(w.paymentsWriter, payments, "unreferenced"); err != nil {
		t.Fatal(err)
	}
	var n int64
	if err := w.db.Graph.QueryRow(ctx, `SELECT cb_gc_code_blobs(interval '1 hour', 100)`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("clean-up within the grace period: %d, %v", n, err)
	}
	if err := w.db.Graph.QueryRow(ctx, `SELECT cb_gc_code_blobs(interval '0', 100)`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("clean-up after the grace period: %d, %v", n, err)
	}
}
