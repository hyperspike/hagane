package security

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
)

// TestReferenceRequestBoundaries: anyone authenticated may ask the
// reference worker for a dependency version (migration 00036), nobody but
// the worker reads what was asked, and requests carry no requester.
func TestReferenceRequestBoundaries(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	file := `INSERT INTO reference_requests (ecosystem, package, version, dirs) VALUES ('go', 'example.com/lib', 'v1.1.0', '{.}')`
	if err := w.asAppCommit(w.globexOwner, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, file); return err }); err != nil {
		t.Fatalf("an authenticated principal files a request: %v", err)
	}
	if err := w.asApp(memory.Principal{}, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, file); return err }); err == nil {
		t.Error("an unset principal filed a request")
	}
	for _, q := range []string{`SELECT count(*) FROM reference_requests`, `DELETE FROM reference_requests`,
		`UPDATE reference_requests SET version = 'v9'`,
		`INSERT INTO reference_requests (ecosystem, package, version, requested_at) VALUES ('go', 'x', 'v1', now() - interval '1 day')`} {
		if err := w.asApp(w.billingWriter, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, q); return err }); err == nil {
			t.Errorf("app ran %s", q)
		}
	}
	var cols int
	if err := w.db.Admin.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_name = 'reference_requests'
		AND column_name ~ '(principal|requested_by|org|scope)'`).Scan(&cols); err != nil || cols != 0 {
		t.Errorf("requests record who asked: %d columns, %v", cols, err)
	}
	var n int
	if err := w.db.Reference.QueryRow(ctx, `SELECT count(*) FROM reference_requests`).Scan(&n); err != nil || n != 1 {
		t.Errorf("reference role reads %d requests, %v", n, err)
	}
	// Fetch status is readable to authenticated principals, not writable.
	if _, err := w.db.Reference.Exec(ctx, `INSERT INTO reference_fetches (ecosystem, package, version, status, last_error)
		VALUES ('go', 'example.com/lib', 'v1.1.0', 'failed', 'proxy: 410 gone')`); err != nil {
		t.Fatal(err)
	}
	if got := w.count(w.globexOwner, `SELECT count(*) FROM reference_fetches`); got != 1 {
		t.Errorf("an authenticated principal reads %d fetch states", got)
	}
	if got := w.count(memory.Principal{}, `SELECT count(*) FROM reference_fetches`); got != 0 {
		t.Errorf("an unset principal reads %d fetch states", got)
	}
	if err := w.asApp(w.owner, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE reference_fetches SET status = 'ok'`)
		return err
	}); err == nil {
		t.Error("app changed a fetch state")
	}
}
