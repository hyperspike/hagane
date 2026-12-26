package restore

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// newestManifest is the slot of the newest cut whose manifest the bucket
// holds, zero for none.
func newestManifest(ctx context.Context, b Bucket) (time.Time, error) {
	objs, err := b.List(ctx, "backup/cuts/")
	if err != nil {
		return time.Time{}, err
	}
	var newest time.Time
	for _, o := range objs {
		name := strings.TrimSuffix(strings.TrimPrefix(o.Key, "backup/cuts/"), ".json")
		t, err := time.Parse("20060102T150405Z", strings.TrimPrefix(name, "hagane-"))
		if err != nil || !strings.HasPrefix(name, "hagane-") {
			continue
		}
		if t.After(newest) {
			newest = t
		}
	}
	return newest, nil
}

// Gate refuses a database that was restored and not reconciled: the
// bucket holds a manifest of a cut newer than any the database knows, and
// no reconcile has accounted for it. A database's cut is claimed before
// its manifest is written, so that never happens otherwise. Without a
// bucket there is nothing to compare, and the runbook is the only guard.
func Gate(ctx context.Context, pool *pgxpool.Pool, b Bucket) error {
	if b == nil {
		return nil
	}
	newest, err := newestManifest(ctx, b)
	if err != nil {
		return fmt.Errorf("restore gate: the bucket's cuts: %w", err)
	}
	if newest.IsZero() {
		return nil
	}
	var cut, superseded *time.Time
	if err := pool.QueryRow(ctx, `SELECT newest_cut, superseded FROM hagane_restore_gate()`).Scan(&cut, &superseded); err != nil {
		return fmt.Errorf("restore gate: %w", err)
	}
	if (cut != nil && !newest.After(*cut)) || (superseded != nil && !newest.After(*superseded)) {
		return nil
	}
	known := "none"
	if cut != nil {
		known = cut.UTC().Format(time.RFC3339)
	}
	return fmt.Errorf("%w: the anchor bucket has a cut from %s, and the newest this database knows is %s. "+
		"Run hagane restore reconcile --cut <the cut it was restored to> before serving (docs/guides/backup-restore.md)",
		errGate, newest.UTC().Format(time.RFC3339), known)
}
