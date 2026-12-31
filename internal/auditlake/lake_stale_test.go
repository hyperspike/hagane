package auditlake_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/store/db"
)

// TestExportFromAStaleRow: a replica that read the due list before another
// replica's run committed doesn't write over that commit. It used to write
// the version the other had committed, fail its own commit, and remove the
// file, leaving the table's pointer at nothing.
func TestExportFromAStaleRow(t *testing.T) {
	t.Parallel()
	l := setup(t)
	person(t, l.d.Super, "lake.first")
	if _, err := l.keys.Seal(ctx, db.New(l.d.App), 100, fixture.Now); err != nil {
		t.Fatal(err)
	}
	now := fixture.Now.Add(time.Hour)
	l.run(t, now)

	later := now.Add(10 * time.Minute)
	stale, err := db.New(l.d.App).AuditLakesDue(ctx, later)
	if err != nil || len(stale) != 1 {
		t.Fatalf("due: %v %v", stale, err)
	}
	for i := range 3 {
		person(t, l.d.Super, fmt.Sprintf("lake.stale%d", i))
	}
	l.run(t, later) // the other replica
	if err := l.exporter(later).ExportRow(ctx, stale[0]); err != nil {
		t.Fatalf("export from the stale row: %v", err)
	}

	// The table still opens, and the next run carries on from it.
	if rows := l.rows(t); len(rows) != count(t, l.d.Super) {
		t.Fatalf("%d rows, %d records", len(rows), count(t, l.d.Super))
	}
	person(t, l.d.Super, "lake.after")
	l.run(t, later.Add(20*time.Minute))
	if rows := l.rows(t); len(rows) != count(t, l.d.Super) {
		t.Fatalf("after: %d rows, %d records", len(rows), count(t, l.d.Super))
	}
}
