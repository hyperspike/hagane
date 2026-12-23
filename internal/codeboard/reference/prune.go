package reference

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/postgres"
)

// Pruning (migration 00067): the dependency versions no tenant's graph
// needs any more are removed, once their graph is PruneAfter old, so the
// tier holds what is in use rather than everything ever fetched.

const (
	// pruneInterval is how often a pass prunes.
	pruneInterval = time.Hour
	// pruneBatch bounds the versions one pass removes.
	pruneBatch = 200
)

// DefaultPruneAfter is how long an unused version's graph is kept after
// its last ingest: a version fetched for an upgrade comparison, which no
// graph uses, stays a while for the next question.
const DefaultPruneAfter = 30 * 24 * time.Hour

// Pruned is one dependency version pruned.
type Pruned struct {
	Ecosystem string `json:"ecosystem"`
	Package   string `json:"package"`
	Version   string `json:"version"`
}

// Prune removes up to limit unused versions whose graph is older than
// idle, and returns them.
func (w *Worker) Prune(ctx context.Context, tier Tier, idle time.Duration, limit int) ([]Pruned, error) {
	var out []Pruned
	err := postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
		// Not through sqlc, which cannot type a set-returning function.
		rows, err := tx.Query(ctx, `SELECT ecosystem, package, version FROM cb_reference_prune(make_interval(secs => $1), $2)`,
			idle.Seconds(), limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Pruned])
		return err
	})
	return out, err
}

// runPrune prunes when PruneAfter is set and the last prune was
// pruneInterval ago.
func (w *Worker) runPrune(ctx context.Context, tier Tier, pass *Pass) error {
	if w.PruneAfter <= 0 || time.Since(w.lastPrune) < pruneInterval {
		return nil
	}
	pruned, err := w.Prune(ctx, tier, w.PruneAfter, pruneBatch)
	if err != nil {
		return err
	}
	w.lastPrune = time.Now()
	pass.Pruned = len(pruned)
	for _, p := range pruned {
		w.logger().Info("reference graph pruned", "ecosystem", p.Ecosystem, "package", p.Package, "version", p.Version)
	}
	return nil
}
