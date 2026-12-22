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
// as an admin of the Hagane org (p), or as the operator (nil).
type PrivateModulesSettings struct{ pool *pgxpool.Pool }

// NewPrivateModulesSettings serves the app's pool, or the operator's.
func NewPrivateModulesSettings(pool *pgxpool.Pool) *PrivateModulesSettings {
	return &PrivateModulesSettings{pool: pool}
}

// Get returns org's patterns ("" when unset), read as p (nil: operator).
func (s *PrivateModulesSettings) Get(ctx context.Context, p *access.Caller, org uuid.UUID) (string, error) {
	var out string
	err := postgres.WithActorTx(ctx, s.pool, actorOf(p), func(tx postgres.Tx) error {
		var err error
		out, err = tx.Q.GetPrivateModules(ctx, org)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	return out, err
}

// Set replaces org's patterns; an empty list removes them. p (nil: the
// operator) must administer the org.
func (s *PrivateModulesSettings) Set(ctx context.Context, p *access.Caller, org uuid.UUID, patterns string) (string, error) {
	norm, err := NormalizePatterns(patterns)
	if err != nil {
		return "", err
	}
	var by *uuid.UUID
	if p != nil {
		if !p.CanAdminOrg(org) {
			return "", access.ErrForbidden
		}
		id := p.ID
		by = &id
	}
	err = postgres.WithActorTx(ctx, s.pool, actorOf(p), func(tx postgres.Tx) error {
		if norm == "" {
			_, err := tx.Q.DeletePrivateModules(ctx, org)
			return access.MapDBError(err)
		}
		return access.MapDBError(tx.Q.UpsertPrivateModules(ctx, db.UpsertPrivateModulesParams{OrgID: org, Patterns: norm, UpdatedBy: by}))
	})
	return norm, err
}

func actorOf(p *access.Caller) postgres.Actor {
	if p == nil {
		return postgres.Actor{}
	}
	return p.Actor()
}
