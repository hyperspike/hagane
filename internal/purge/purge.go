// Package purge erases soft-deleted data once its enterprise's retention
// has passed (00023): deleted repos, from gitdb and then Hagane, and the
// restore points of deleted branches. Nothing a legal hold covers is
// purged.
package purge

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/store/db"
)

// Git erases a repo from gitdb. A repo gitdb doesn't have is no error.
type Git interface {
	PurgeRepo(ctx context.Context, gitdbID int64) error
}

// Worker purges. Its pool is hagane_app with no principal.
type Worker struct {
	pool *pgxpool.Pool
	git  Git
	now  func() time.Time
}

// New returns a worker; now is its clock (time.Now if nil).
func New(pool *pgxpool.Pool, git Git, now func() time.Time) *Worker {
	if now == nil {
		now = time.Now
	}
	return &Worker{pool: pool, git: git, now: now}
}

// Run purges every interval until ctx ends.
func (w *Worker) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if n, err := w.Purge(ctx); err != nil {
			slog.Error("purge", "err", err)
		} else if n > 0 {
			slog.Info("purge: repos purged", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Purge erases what is due and returns how many repos it erased.
func (w *Worker) Purge(ctx context.Context) (int, error) {
	at := w.now().UTC()
	q := db.New(w.pool)
	if _, err := q.PurgeBranches(ctx, at); err != nil {
		return 0, err
	}
	due, err := q.PurgeDue(ctx, at)
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, r := range due {
		ok, err := w.purgeRepo(ctx, r.ID, at)
		if err != nil {
			errs = append(errs, err)
		} else if ok {
			n++
		}
	}
	return n, errors.Join(errs...)
}

// purgeRepo erases one repo in one transaction: it claims the repo (which
// holds off holds and restores until it commits), erases it from gitdb,
// then from Hagane. If gitdb fails, Hagane keeps the repo and the next
// round tries again.
func (w *Worker) purgeRepo(ctx context.Context, id uuid.UUID, at time.Time) (bool, error) {
	purged := false
	err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		c, err := q.PurgeClaim(ctx, db.PurgeClaimParams{ID: id, At: at})
		if err != nil || !c.Claimed {
			return err
		}
		if c.GitdbID != nil {
			if err := w.git.PurgeRepo(ctx, *c.GitdbID); err != nil {
				return err
			}
		}
		purged, err = q.PurgeRepo(ctx, db.PurgeRepoParams{ID: id, At: at})
		return err
	})
	return purged, err
}
