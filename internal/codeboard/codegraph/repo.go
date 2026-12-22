package codegraph

import (
	"context"

	"github.com/google/uuid"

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
