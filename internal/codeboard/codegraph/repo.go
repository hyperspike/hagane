package codegraph

import (
	"context"
	"errors"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// RepoSettings is a repository's settings, as SetFetchDependencies leaves
// them.
type RepoSettings struct {
	Repo              string `json:"repo"`
	FetchDependencies bool   `json:"fetch_dependencies"`
}

// SetFetchDependencies turns the reference worker's fetching of repo's
// dependencies on or off (migration 00047; docs/decisions/reference-graphs.md,
// "Which repositories fetch"). It requires maintainer on the scope that
// owns the repository, and is audited. Turning it off stops new fetches
// for the repository; the dependency graphs already fetched stay, and its
// uses still resolve into them.
func (s *Service) SetFetchDependencies(ctx context.Context, p access.Caller, scope, repo string, on bool) (RepoSettings, error) {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return RepoSettings{}, invalidf("repo is required")
	}
	err := postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		sc, err := memory.ResolveScopeTx(ctx, tx.Q, scope)
		if err != nil {
			return err
		}
		if err := memory.RequireRoleTx(ctx, tx.Q, p, sc.ID, memory.RoleMaintainer); err != nil {
			if errors.Is(err, memory.ErrInherited) {
				// A repository's settings change only in its own scope.
				return access.ErrForbidden
			}
			return err
		}
		id, err := tx.Q.SetCodeRepoFetchDependencies(ctx, db.SetCodeRepoFetchDependenciesParams{
			FetchDependencies: on, ScopeID: sc.ID, Repo: repo})
		if err != nil {
			return access.MapDBError(err)
		}
		scopeID := sc.ID
		return memory.AuditTx(ctx, tx, sc.OrgID, p.ID, "code_repo.fetch_dependencies", "code_repo", id.String(), &scopeID,
			map[string]any{"repo": repo, "fetch_dependencies": on})
	})
	if err != nil {
		if s.mem != nil {
			s.mem.AuditDenial(ctx, p, "code_repo.fetch_dependencies", "scope", scope, err)
		}
		return RepoSettings{}, err
	}
	return RepoSettings{Repo: repo, FetchDependencies: on}, nil
}
