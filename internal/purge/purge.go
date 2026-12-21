// Package purge erases soft-deleted data once its enterprise's retention
// has passed: deleted repos and the restore points of deleted branches
// (00023), then users, bots and agents, then orgs (00024), each from gitdb
// first and then Hagane. Nothing a legal hold covers is purged.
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

// Git erases from gitdb. Something gitdb doesn't have (or no longer has)
// is no error.
type Git interface {
	PurgeRepo(ctx context.Context, gitdbID int64) error
	EraseUser(ctx context.Context, gitdbID int64) error
	EraseOrg(ctx context.Context, gitdbOrg string) error
}

// Counts are what one round purged.
type Counts struct{ Repos, Principals, Orgs int }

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
		c, err := w.PurgeAll(ctx)
		if err != nil {
			slog.Error("purge", "err", err)
		}
		if c != (Counts{}) {
			slog.Info("purge", "repos", c.Repos, "principals", c.Principals, "orgs", c.Orgs)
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
	c, err := w.PurgeAll(ctx)
	return c.Repos, err
}

// PurgeAll erases what is due: repos first, then principals, then the
// orgs they emptied.
func (w *Worker) PurgeAll(ctx context.Context) (Counts, error) {
	at := w.now().UTC()
	q := db.New(w.pool)
	var c Counts
	if _, err := q.PurgeBranches(ctx, at); err != nil {
		return c, err
	}
	var errs []error
	repos, err := q.PurgeDue(ctx, at)
	if err != nil {
		return c, err
	}
	for _, r := range repos {
		ok, err := w.purgeRepo(ctx, r.ID, at)
		errs, c.Repos = tally(errs, err, ok, c.Repos)
	}
	principals, err := q.PurgeDuePrincipals(ctx, at)
	if err != nil {
		return c, errors.Join(append(errs, err)...)
	}
	for _, id := range principals {
		ok, err := w.purgePrincipal(ctx, id, at)
		errs, c.Principals = tally(errs, err, ok, c.Principals)
	}
	orgs, err := q.PurgeDueOrgs(ctx, at)
	if err != nil {
		return c, errors.Join(append(errs, err)...)
	}
	for _, id := range orgs {
		ok, err := w.purgeOrg(ctx, id, at)
		errs, c.Orgs = tally(errs, err, ok, c.Orgs)
	}
	return c, errors.Join(errs...)
}

func tally(errs []error, err error, ok bool, n int) ([]error, int) {
	if err != nil {
		return append(errs, err), n
	}
	if ok {
		n++
	}
	return errs, n
}

// purgePrincipal erases one user, bot or agent, as purgeRepo a repo.
func (w *Worker) purgePrincipal(ctx context.Context, id uuid.UUID, at time.Time) (bool, error) {
	purged := false
	err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		c, err := q.PurgeClaimPrincipal(ctx, db.PurgeClaimPrincipalParams{ID: id, At: at})
		if err != nil || !c.Claimed {
			return err
		}
		if c.GitdbID != nil {
			if err := w.git.EraseUser(ctx, *c.GitdbID); err != nil {
				return err
			}
		}
		purged, err = q.PurgePrincipal(ctx, db.PurgePrincipalParams{ID: id, At: at})
		return err
	})
	return purged, err
}

// purgeOrg erases one org once nothing is left in it.
func (w *Worker) purgeOrg(ctx context.Context, id uuid.UUID, at time.Time) (bool, error) {
	purged := false
	err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		c, err := q.PurgeClaimOrg(ctx, db.PurgeClaimOrgParams{ID: id, At: at})
		if err != nil || !c.Claimed {
			return err
		}
		if c.GitdbOrg != nil && *c.GitdbOrg != "" {
			if err := w.git.EraseOrg(ctx, *c.GitdbOrg); err != nil {
				return err
			}
		}
		purged, err = q.PurgeOrg(ctx, db.PurgeOrgParams{ID: id, At: at})
		return err
	})
	return purged, err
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
