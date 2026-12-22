package findings

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Style findings are stored only in scopes that opt in (migration 00060):
// lint is noisy. The setting is the scope's own, not inherited, and is
// changed by people, not agents: a maintainer with a role on the scope
// itself, or the operator.

// StyleSetting is whether a scope stores style findings.
type StyleSetting struct {
	Scope string `json:"scope"`
	Style bool   `json:"style"`
}

// Style reports whether scope stores style findings, as p, a member of it,
// sees it.
func (s *Service) Style(ctx context.Context, p access.Caller, scope string) (StyleSetting, error) {
	var out StyleSetting
	err := postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		sc, err := memory.ResolveScopeTx(ctx, tx.Q, scope)
		if err != nil {
			return err
		}
		out.Scope = sc.Path
		out.Style, err = tx.Q.FindingStyleEnabled(ctx, sc.ID)
		return err
	})
	return out, err
}

// SetStyle turns storing style findings on or off for scope, as p, who
// must maintain the scope itself (an inherited role is not enough).
// Turning it off deletes the scope's stored style findings.
func (s *Service) SetStyle(ctx context.Context, p access.Caller, scope string, on bool) (StyleSetting, error) {
	return s.setStyle(ctx, &p, scope, on)
}

// SetStyleOperator is SetStyle for the operator CLI, which has no
// principal.
func (s *Service) SetStyleOperator(ctx context.Context, scope string, on bool) (StyleSetting, error) {
	return s.setStyle(ctx, nil, scope, on)
}

// StyleOperator is Style for the operator CLI.
func (s *Service) StyleOperator(ctx context.Context, scope string) (StyleSetting, error) {
	var out StyleSetting
	err := postgres.WithActorTx(ctx, s.pool, postgres.Actor{}, func(tx postgres.Tx) error {
		sc, err := memory.ResolveScopeTx(ctx, tx.Q, scope)
		if err != nil {
			return err
		}
		out.Scope = sc.Path
		out.Style, err = tx.Q.FindingStyleEnabled(ctx, sc.ID)
		return err
	})
	return out, err
}

func (s *Service) setStyle(ctx context.Context, p *access.Caller, scope string, on bool) (StyleSetting, error) {
	out := StyleSetting{Style: on}
	actor, actorID := postgres.Actor{}, uuid.Nil
	var by *uuid.UUID
	if p != nil {
		actor, actorID = p.Actor(), p.ID
		by = &actorID
	}
	err := postgres.WithActorTx(ctx, s.pool, actor, func(tx postgres.Tx) error {
		sc, err := memory.ResolveScopeTx(ctx, tx.Q, scope)
		if err != nil {
			return err
		}
		out.Scope = sc.Path
		if p != nil {
			if err := memory.RequireRoleTx(ctx, tx.Q, *p, sc.ID, memory.RoleMaintainer); err != nil {
				if errors.Is(err, memory.ErrInherited) {
					return access.ErrForbidden
				}
				return err
			}
		}
		details := map[string]any{"style": on}
		if on {
			if err := tx.Q.EnableFindingStyle(ctx, db.EnableFindingStyleParams{ScopeID: sc.ID, OrgID: sc.OrgID, EnabledBy: by}); err != nil {
				return access.MapDBError(err)
			}
		} else {
			if _, err := tx.Q.DisableFindingStyle(ctx, sc.ID); err != nil {
				return access.MapDBError(err)
			}
			n, err := tx.Q.DeleteScopeStyleFindings(ctx, sc.ID)
			if err != nil {
				return access.MapDBError(err)
			}
			details["style_findings_deleted"] = n
		}
		scopeID := sc.ID
		return memory.AuditTx(ctx, tx, sc.OrgID, actorID, "code_findings.style", "scope", sc.ID.String(), &scopeID, details)
	})
	return out, err
}
