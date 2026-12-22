package findings

import (
	"context"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Style findings are stored only in repos that opt in (migrations 00060
// and 00061): lint is noisy. The repo's admins, or the operator, change
// the setting.

// StyleSetting is whether a repo stores style findings.
type StyleSetting struct {
	RepoID uuid.UUID `json:"repo_id"`
	Style  bool      `json:"style"`
}

// Style reports whether repo stores style findings, as p, who may read
// it, sees it.
func (s *Service) Style(ctx context.Context, p access.Caller, repo uuid.UUID) (StyleSetting, error) {
	if !p.CanRead(repo) {
		return StyleSetting{}, access.ErrNotFound
	}
	return s.style(ctx, p.Actor(), repo)
}

// StyleOperator is Style for the operator CLI.
func (s *Service) StyleOperator(ctx context.Context, repo uuid.UUID) (StyleSetting, error) {
	return s.style(ctx, postgres.Actor{}, repo)
}

func (s *Service) style(ctx context.Context, a postgres.Actor, repo uuid.UUID) (StyleSetting, error) {
	out := StyleSetting{RepoID: repo}
	err := postgres.WithActorTx(ctx, s.pool, a, func(tx postgres.Tx) error {
		var err error
		out.Style, err = tx.Q.FindingStyleEnabled(ctx, repo)
		return err
	})
	return out, err
}

// SetStyle turns storing style findings on or off for repo, as p, who
// must administer it. Turning it off deletes the repo's stored style
// findings.
func (s *Service) SetStyle(ctx context.Context, p access.Caller, repo, org uuid.UUID, on bool) (StyleSetting, error) {
	switch {
	case p.CanAdmin(repo):
	case p.CanRead(repo):
		return StyleSetting{}, access.ErrForbidden
	default:
		return StyleSetting{}, access.ErrNotFound
	}
	by := p.ID
	return s.setStyle(ctx, p.Actor(), &by, repo, org, on)
}

// SetStyleOperator is SetStyle for the operator CLI, which has no
// principal.
func (s *Service) SetStyleOperator(ctx context.Context, repo, org uuid.UUID, on bool) (StyleSetting, error) {
	return s.setStyle(ctx, postgres.Actor{}, nil, repo, org, on)
}

func (s *Service) setStyle(ctx context.Context, a postgres.Actor, by *uuid.UUID, repo, org uuid.UUID, on bool) (StyleSetting, error) {
	out := StyleSetting{RepoID: repo, Style: on}
	err := postgres.WithActorTx(ctx, s.pool, a, func(tx postgres.Tx) error {
		if on {
			return access.MapDBError(tx.Q.EnableFindingStyle(ctx, db.EnableFindingStyleParams{RepoID: repo, OrgID: org, EnabledBy: by}))
		}
		if _, err := tx.Q.DisableFindingStyle(ctx, repo); err != nil {
			return access.MapDBError(err)
		}
		_, err := tx.Q.DeleteRepoStyleFindings(ctx, repo)
		return access.MapDBError(err)
	})
	return out, err
}
