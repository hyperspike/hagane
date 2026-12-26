package postgres_test

import (
	"context"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/postgres"
)

// The graph database names restore points for Hagane's backup cuts, and
// says how far its WAL archive has got (docs/design/backup-restore.md §1).
func TestRestorePoint(t *testing.T) {
	dsn := emptyDB(t)
	pool := openPool(t, dsn)
	ctx := context.Background()
	if err := postgres.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var lsn, wal string
	var timeline int32
	if err := pool.QueryRow(ctx, `SELECT lsn, timeline, wal_file FROM cb_restore_point('hagane-20261226T100000Z')`).Scan(&lsn, &timeline, &wal); err != nil {
		t.Fatal(err)
	}
	if lsn == "" || timeline < 1 || len(wal) != 24 {
		t.Errorf("point %q %d %q", lsn, timeline, wal)
	}
	var current string
	if err := pool.QueryRow(ctx, `SELECT current_wal_file FROM cb_wal_archive()`).Scan(&current); err != nil || current < wal {
		t.Errorf("archive: current %q after %q, %v", current, wal, err)
	}
	if _, err := pool.Exec(ctx, `SELECT cb_restore_point('no spaces allowed')`); err == nil {
		t.Error("a bad name was taken")
	}
}
