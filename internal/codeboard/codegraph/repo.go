package codegraph

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// RepoSettings is a repository's settings, as SetFetchDependencies leaves
// them.
type RepoSettings struct {
	RepoID            uuid.UUID `json:"repo_id"`
	FetchDependencies bool      `json:"fetch_dependencies"`
}

// SetFetchDependencies turns the reference worker's fetching of repo's
// dependencies on or off (migration 00047; docs/decisions/reference-graphs.md,
// "Which repositories fetch"). It requires admin on the repo. Turning it
// off stops new fetches for the repo; the dependency graphs already
// fetched stay, and its uses still resolve into them.
func (s *Service) SetFetchDependencies(ctx context.Context, p access.Caller, repo uuid.UUID, on bool) (RepoSettings, error) {
	if err := requireAdmin(p, repo); err != nil {
		return RepoSettings{}, err
	}
	err := postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		_, err := tx.Q.SetCodeRepoFetchDependencies(ctx, db.SetCodeRepoFetchDependenciesParams{
			FetchDependencies: on, RepoID: repo})
		return access.MapDBError(err)
	})
	if err != nil {
		return RepoSettings{}, err
	}
	return RepoSettings{RepoID: repo, FetchDependencies: on}, nil
}

// GetRepoSettings is repo's settings: the defaults before its first graph.
// It requires read on the repo.
func (s *Service) GetRepoSettings(ctx context.Context, p access.Caller, repo uuid.UUID) (RepoSettings, error) {
	if !p.CanRead(repo) {
		return RepoSettings{}, access.ErrNotFound
	}
	out := RepoSettings{RepoID: repo}
	err := postgres.WithActorReadTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		r, err := tx.Q.GetCodeRepo(ctx, repo)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		out.FetchDependencies = r.FetchDependencies
		return access.MapDBError(err)
	})
	return out, err
}

// EnsureRepo records repo, in org, named name, before its first graph,
// so its settings can be set. It requires write on the repo and read on
// the org; a repo the database holds already is left as it is.
func (s *Service) EnsureRepo(ctx context.Context, p access.Caller, repo, org uuid.UUID, name string) error {
	if err := requireWrite(p, repo); err != nil {
		return err
	}
	return postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		return access.MapDBError(tx.Q.EnsureCodeRepo(ctx, db.EnsureCodeRepoParams{ID: repo, OrgID: org, Name: name, CreatedBy: p.ID}))
	})
}

// Pool is the pool the service reads and writes on, for the services
// beside it (the org's private modules).
func (s *Service) Pool() *pgxpool.Pool { return s.pool }
