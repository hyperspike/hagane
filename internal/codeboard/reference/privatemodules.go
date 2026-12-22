package reference

import (
	"context"
	"errors"
	"path"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/mod/module"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Private module patterns (migration 00032): an organization's maintainers
// list, in GOPRIVATE syntax, the Go modules whose names must not reach a
// public proxy. The reference worker skips a module any organization lists.

// NormalizePatterns checks a GOPRIVATE-style list (comma-separated
// path-prefix globs, as path.Match reads them) and returns it with empty
// entries and surrounding spaces removed.
func NormalizePatterns(s string) (string, error) {
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if strings.ContainsFunc(p, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
			return "", &access.ValidationError{Msg: "a module pattern has no spaces or control characters"}
		}
		if _, err := path.Match(p, ""); err != nil {
			return "", &access.ValidationError{Msg: "invalid module pattern " + p}
		}
		out = append(out, p)
	}
	joined := strings.Join(out, ",")
	if len(joined) > 4096 {
		return "", &access.ValidationError{Msg: "module patterns take at most 4096 characters"}
	}
	return joined, nil
}

// PrivateModules are every organization's patterns, as the worker reads
// them.
type PrivateModules map[uuid.UUID]string

// Private reports whether modPath matches any organization's patterns.
func (pm PrivateModules) Private(modPath string) bool {
	for _, globs := range pm {
		if module.MatchPrefixPatterns(globs, modPath) {
			return true
		}
	}
	return false
}

// LoadPrivateModules reads every organization's patterns on the reference
// role's pool.
func LoadPrivateModules(ctx context.Context, pool *pgxpool.Pool) (PrivateModules, error) {
	out := PrivateModules{}
	err := postgres.WithTx(ctx, pool, uuid.Nil, func(tx postgres.Tx) error {
		rows, err := tx.Q.AllPrivateModules(ctx)
		for _, r := range rows {
			out[r.OrgID] = r.Patterns
		}
		return err
	})
	return out, err
}

// PrivateModulesSettings reads and changes one organization's patterns:
// as a maintainer of the organization root (p), or as the operator (nil).
type PrivateModulesSettings struct{ pool *pgxpool.Pool }

// NewPrivateModulesSettings serves the app's pool, or the operator's.
func NewPrivateModulesSettings(pool *pgxpool.Pool) *PrivateModulesSettings {
	return &PrivateModulesSettings{pool: pool}
}

// Get returns org's patterns ("" when unset), read as p (nil: operator).
func (s *PrivateModulesSettings) Get(ctx context.Context, p *access.Caller, org string) (string, error) {
	var out string
	err := postgres.WithActorTx(ctx, s.pool, actorOf(p), func(tx postgres.Tx) error {
		sc, err := rootScope(ctx, tx.Q, org)
		if err != nil {
			return err
		}
		out, err = tx.Q.GetPrivateModules(ctx, sc.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	return out, err
}

// Set replaces org's patterns; an empty list removes them. p (nil: the
// operator) must maintain the organization root itself. Audited.
func (s *PrivateModulesSettings) Set(ctx context.Context, p *access.Caller, org, patterns string) (string, error) {
	norm, err := NormalizePatterns(patterns)
	if err != nil {
		return "", err
	}
	err = postgres.WithActorTx(ctx, s.pool, actorOf(p), func(tx postgres.Tx) error {
		sc, err := rootScope(ctx, tx.Q, org)
		if err != nil {
			return err
		}
		var by *uuid.UUID
		actor := uuid.Nil
		if p != nil {
			if err := memory.RequireRoleTx(ctx, tx.Q, *p, sc.ID, memory.RoleMaintainer); err != nil {
				if errors.Is(err, memory.ErrInherited) {
					return access.ErrForbidden
				}
				return err
			}
			id := p.ID
			by, actor = &id, p.ID
		}
		before, err := tx.Q.GetPrivateModules(ctx, sc.ID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return access.MapDBError(err)
		}
		if norm == "" {
			if _, err := tx.Q.DeletePrivateModules(ctx, sc.ID); err != nil {
				return access.MapDBError(err)
			}
		} else if err := tx.Q.UpsertPrivateModules(ctx, db.UpsertPrivateModulesParams{OrgID: sc.ID, Patterns: norm, UpdatedBy: by}); err != nil {
			return access.MapDBError(err)
		}
		scopeID := sc.ID
		return memory.AuditTx(ctx, tx, sc.OrgID, actor, "reference.private_modules", "scope", sc.ID.String(), &scopeID,
			map[string]any{"before": before, "after": norm})
	})
	return norm, err
}

func actorOf(p *access.Caller) postgres.Actor {
	if p == nil {
		return postgres.Actor{}
	}
	return p.Actor()
}

// rootScope resolves org and requires an organization root.
func rootScope(ctx context.Context, q *db.Queries, org string) (db.Scope, error) {
	sc, err := memory.ResolveScopeTx(ctx, q, org)
	if err != nil {
		return db.Scope{}, err
	}
	if sc.Depth != 0 {
		return db.Scope{}, &access.ValidationError{Msg: "private module patterns belong to an organization root"}
	}
	return sc, nil
}
