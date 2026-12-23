package codegraph

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
)

// PurgeRepo removes everything the graph database holds for repo: its
// graphs, their history, uploads, findings, source and settings
// (migration 00064). Hagane calls it when it purges the repo, or when the
// repo has moved to another org. It requires admin on the repo, and says
// whether there was anything to remove. Unlike DropGraphs, nothing stays.
func (s *Service) PurgeRepo(ctx context.Context, p access.Caller, repo uuid.UUID) (bool, error) {
	if err := requireAdmin(p, repo); err != nil {
		return false, err
	}
	var had bool
	err := postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		return access.MapDBError(tx.QueryRow(ctx, `SELECT cb_purge_repo($1)`, repo).Scan(&had))
	})
	return had, err
}

// PurgeOrg removes what the graph database holds for org itself: its
// private modules. Its repos are purged with PurgeRepo. It requires admin
// on the org.
func (s *Service) PurgeOrg(ctx context.Context, p access.Caller, org uuid.UUID) error {
	if !p.CanAdminOrg(org) {
		return access.ErrNotFound
	}
	return postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		_, err := tx.Exec(ctx, `SELECT cb_purge_org($1)`, org)
		return access.MapDBError(err)
	})
}

// TenantRepo is a repo the graph database holds, outside the reference
// tier.
type TenantRepo struct {
	ID, OrgID uuid.UUID
}

// TenantRepos lists the repos the graph database holds outside the
// reference tier, by id after after, at most limit: for Hagane to find
// those it no longer has, or has moved to another org. It needs no grant:
// it returns ids only.
func (s *Service) TenantRepos(ctx context.Context, after uuid.UUID, limit int) ([]TenantRepo, error) {
	var out []TenantRepo
	err := postgres.WithTx(ctx, s.pool, uuid.Nil, func(tx postgres.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, org_id FROM cb_tenant_repos($1, $2)`, after, limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowToStructByPos[TenantRepo])
		return err
	})
	return out, err
}

// RepoOrg is the org the graph database holds repo in, and false when it
// doesn't hold it. It requires read on the repo.
func (s *Service) RepoOrg(ctx context.Context, p access.Caller, repo uuid.UUID) (uuid.UUID, bool, error) {
	if !p.CanRead(repo) {
		return uuid.Nil, false, access.ErrNotFound
	}
	var org uuid.UUID
	err := postgres.WithActorReadTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		return tx.QueryRow(ctx, `SELECT org_id FROM code_repos WHERE id = $1`, repo).Scan(&org)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	return org, err == nil, err
}
