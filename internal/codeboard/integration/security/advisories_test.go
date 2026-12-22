package security

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
)

// TestAdvisoryBoundaries: advisories (migration 00043) are public data
// the reference role alone writes; authenticated principals read them,
// an unset principal reads nothing, and the app cannot change them.
func TestAdvisoryBoundaries(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	if _, err := w.db.Reference.Exec(ctx, `INSERT INTO advisories (id, modified, raw) VALUES ('GO-2026-0001', now(), '{}')`); err != nil {
		t.Fatalf("the reference role stores an advisory: %v", err)
	}
	if _, err := w.db.Reference.Exec(ctx, `INSERT INTO advisory_affected (advisory_id, ord, ecosystem, package) VALUES ('GO-2026-0001', 0, 'go', 'example.com/lib')`); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"advisories", "advisory_affected"} {
		if got := w.count(w.globexOwner, `SELECT count(*) FROM `+table); got != 1 {
			t.Errorf("an authenticated principal reads %d rows of %s", got, table)
		}
		if got := w.count(memory.Principal{}, `SELECT count(*) FROM `+table); got != 0 {
			t.Errorf("an unset principal reads %d rows of %s", got, table)
		}
	}
	for _, q := range []string{
		`INSERT INTO advisories (id, modified, raw) VALUES ('FAKE-1', now(), '{}')`,
		`UPDATE advisories SET withdrawn = now()`,
		`DELETE FROM advisory_affected`,
		`UPDATE advisory_affected SET versions = '{}'`,
		`INSERT INTO advisory_sources (ecosystem) VALUES ('npm')`,
	} {
		if err := w.asApp(w.owner, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, q); return err }); err == nil {
			t.Errorf("app ran %s", q)
		}
	}
}
