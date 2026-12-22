// Package sourcepolicy decides whether a scope's repositories may send
// their files to the server, and in which mode
// (docs/decisions/source-on-server.md): off, index (embedded, no readable
// copy) or full. A scope's effective mode is the lowest of its setting
// (or the nearest ancestor's, or the deployment default), its
// organization's ceiling and the deployment's ceiling.
package sourcepolicy

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Modes, lowest first.
const (
	Off   = "off"
	Index = "index"
	Full  = "full"
)

// Inherit, as a setting, removes a scope's own mode or ceiling.
const Inherit = "inherit"

var order = map[string]int{Off: 0, Index: 1, Full: 2}

// Valid reports whether m is a mode.
func Valid(m string) bool { _, ok := order[m]; return ok }

func lower(a, b string) string {
	if order[b] < order[a] {
		return b
	}
	return a
}

// Deployment is the deployment's default and ceiling
// (CODEBOARD_SOURCE_DEFAULT, CODEBOARD_SOURCE_MAX).
type Deployment struct {
	Default, Max string
}

// ParseDeployment reads the two settings; empty means full.
func ParseDeployment(def, maxMode string) (Deployment, error) {
	d := Deployment{Default: strings.TrimSpace(def), Max: strings.TrimSpace(maxMode)}
	if d.Default == "" {
		d.Default = Full
	}
	if d.Max == "" {
		d.Max = Full
	}
	if !Valid(d.Default) || !Valid(d.Max) {
		return d, fmt.Errorf("CODEBOARD_SOURCE_DEFAULT and CODEBOARD_SOURCE_MAX must be off, index or full (got %q, %q)", def, maxMode)
	}
	return d, nil
}

// Policy is a scope's effective mode and why.
type Policy struct {
	Scope string `json:"scope"`
	// Mode is what clients may do: off (send nothing), index or full.
	Mode string `json:"mode"`
	// Setting is the mode chosen for the scope, before ceilings, and SetAt
	// the scope that chose it ("" for the deployment default).
	Setting string `json:"setting"`
	SetAt   string `json:"set_at,omitempty"`
	// OrgCeiling is the organization's ceiling, if any.
	OrgCeiling string `json:"org_ceiling,omitempty"`
	// DeploymentMax is the deployment's ceiling.
	DeploymentMax string `json:"deployment_max"`
	// LimitedBy names what lowered Setting to Mode: "organization" or
	// "deployment" ("" when nothing did).
	LimitedBy string `json:"limited_by,omitempty"`
	// SourceReadable says whether the caller could read stored source of
	// this scope's repositories: that needs a role on the scope itself,
	// not just inherited reading (and a mode of full).
	SourceReadable bool   `json:"source_readable"`
	Reason         string `json:"reason"`
	// DocImports says whether clients syncing the scope's repositories
	// import their decision records as memory proposals
	// (docs/decisions/decision-record-memories.md): a maintainer turned it
	// on, and Mode is full.
	DocImports bool `json:"doc_imports"`
}

// Service reads and changes source settings.
type Service struct {
	pool *pgxpool.Pool
	dep  Deployment
}

// New returns a service on the app pool (or, for the operator CLI, the
// operator pool).
// An unset default or ceiling is full, as ParseDeployment reads empty
// settings; an unknown one is off, so a mistake never allows more.
func New(pool *pgxpool.Pool, dep Deployment) *Service {
	norm := func(m string) string {
		switch {
		case m == "":
			return Full
		case !Valid(m):
			return Off
		}
		return m
	}
	dep.Default, dep.Max = norm(dep.Default), norm(dep.Max)
	return &Service{pool: pool, dep: dep}
}

// Effective returns a scope's policy as p sees it.
func (s *Service) Effective(ctx context.Context, p memory.Principal, scope string) (Policy, error) {
	var out Policy
	err := postgres.WithActorReadTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		sc, err := memory.ResolveScopeTx(ctx, tx.Q, scope)
		if err != nil {
			return err
		}
		if out, err = s.effective(ctx, tx.Q, sc); err != nil {
			return err
		}
		rank, err := tx.Q.ScopeRankOf(ctx, sc.ID)
		if err != nil {
			return err
		}
		out.SourceReadable = rank >= 1 && out.Mode == Full
		return nil
	})
	return out, err
}

// EffectiveOperator is Effective for the operator CLI, which has no
// principal.
func (s *Service) EffectiveOperator(ctx context.Context, scope string) (Policy, error) {
	var out Policy
	err := postgres.WithTx(ctx, s.pool, uuid.Nil, func(tx postgres.Tx) error {
		sc, err := memory.ResolveScopeTx(ctx, tx.Q, scope)
		if err != nil {
			return err
		}
		out, err = s.effective(ctx, tx.Q, sc)
		return err
	})
	return out, err
}

func (s *Service) effective(ctx context.Context, q *db.Queries, sc db.Scope) (Policy, error) {
	chain, err := q.SourceSettingsChain(ctx, sc.ID)
	if err != nil {
		return Policy{}, err
	}
	p := Policy{Scope: sc.Path, Setting: s.dep.Default, DeploymentMax: s.dep.Max}
	found := false
	for _, c := range chain {
		if !found && c.Mode != nil {
			p.Setting, p.SetAt, found = *c.Mode, c.Path, true
		}
		if c.Depth == 0 && c.Ceiling != nil {
			p.OrgCeiling = *c.Ceiling
		}
	}
	p.Mode = p.Setting
	if p.OrgCeiling != "" && order[p.OrgCeiling] < order[p.Mode] {
		p.Mode, p.LimitedBy = p.OrgCeiling, "organization"
	}
	if order[p.DeploymentMax] < order[p.Mode] {
		p.Mode, p.LimitedBy = p.DeploymentMax, "deployment"
	}
	from := "the deployment default"
	if found {
		from = "the setting on " + p.SetAt
	}
	p.Reason = fmt.Sprintf("%s from %s", p.Setting, from)
	on, err := q.DocImportsEnabled(ctx, sc.ID)
	if err != nil {
		return Policy{}, err
	}
	p.DocImports = on && p.Mode == Full
	switch p.LimitedBy {
	case "organization":
		p.Reason += fmt.Sprintf(", limited to %s by the organization's ceiling", p.Mode)
	case "deployment":
		p.Reason += fmt.Sprintf(", limited to %s by the deployment", p.Mode)
	}
	return p, nil
}

// ModeTx is the effective mode of sc inside the caller's transaction.
func (s *Service) ModeTx(ctx context.Context, q *db.Queries, sc db.Scope) (string, error) {
	p, err := s.effective(ctx, q, sc)
	return p.Mode, err
}

// ErrNotRoot means a ceiling was set on a scope that is not an
// organization root.
var ErrNotRoot = &memory.ValidationError{Msg: "a source ceiling can be set only on an organization root"}

// SetMode sets a scope's mode, or with Inherit removes it, as p, who must
// maintain the scope itself (an inherited role is not enough).
func (s *Service) SetMode(ctx context.Context, p memory.Principal, scope, mode string) (Policy, error) {
	if mode != Inherit && !Valid(mode) {
		return Policy{}, &memory.ValidationError{Msg: "mode must be off, index, full or inherit"}
	}
	return s.change(ctx, &p, scope, func(q *db.Queries, sc db.Scope, by *uuid.UUID) error {
		if mode == Inherit {
			if err := q.DeleteSourceModeOnly(ctx, sc.ID); err != nil {
				return err
			}
			return q.ClearSourceMode(ctx, db.ClearSourceModeParams{ScopeID: sc.ID, UpdatedBy: by})
		}
		return q.UpsertSourceMode(ctx, db.UpsertSourceModeParams{ScopeID: sc.ID, OrgID: sc.OrgID, Mode: &mode, UpdatedBy: by})
	}, "source.mode", map[string]any{"mode": mode})
}

// SetCeiling sets an organization's ceiling (off or index), or with
// Inherit removes it, as p, a maintainer of the organization root.
func (s *Service) SetCeiling(ctx context.Context, p memory.Principal, org, ceiling string) (Policy, error) {
	return s.setCeiling(ctx, &p, org, ceiling)
}

// SetModeOperator and SetCeilingOperator are the operator CLI's versions.
func (s *Service) SetModeOperator(ctx context.Context, scope, mode string) (Policy, error) {
	if mode != Inherit && !Valid(mode) {
		return Policy{}, &memory.ValidationError{Msg: "mode must be off, index, full or inherit"}
	}
	return s.change(ctx, nil, scope, func(q *db.Queries, sc db.Scope, _ *uuid.UUID) error {
		if mode == Inherit {
			if err := q.DeleteSourceModeOnly(ctx, sc.ID); err != nil {
				return err
			}
			return q.ClearSourceMode(ctx, db.ClearSourceModeParams{ScopeID: sc.ID})
		}
		return q.UpsertSourceMode(ctx, db.UpsertSourceModeParams{ScopeID: sc.ID, OrgID: sc.OrgID, Mode: &mode})
	}, "source.mode", map[string]any{"mode": mode})
}

func (s *Service) SetCeilingOperator(ctx context.Context, org, ceiling string) (Policy, error) {
	return s.setCeiling(ctx, nil, org, ceiling)
}

func (s *Service) setCeiling(ctx context.Context, p *memory.Principal, org, ceiling string) (Policy, error) {
	if ceiling != Inherit && ceiling != Off && ceiling != Index {
		return Policy{}, &memory.ValidationError{Msg: "ceiling must be off, index or inherit (no ceiling)"}
	}
	return s.change(ctx, p, org, func(q *db.Queries, sc db.Scope, by *uuid.UUID) error {
		if sc.Depth != 0 {
			return ErrNotRoot
		}
		if ceiling == Inherit {
			if err := q.DeleteSourceCeilingOnly(ctx, sc.ID); err != nil {
				return err
			}
			return q.ClearSourceCeiling(ctx, db.ClearSourceCeilingParams{ScopeID: sc.ID, UpdatedBy: by})
		}
		return q.UpsertSourceCeiling(ctx, db.UpsertSourceCeilingParams{ScopeID: sc.ID, OrgID: sc.OrgID, Ceiling: &ceiling, UpdatedBy: by})
	}, "source.ceiling", map[string]any{"ceiling": ceiling})
}

// purgeBelowFull deletes the stored source of sc and every scope below it
// whose effective mode is no longer full, as a maintainer of sc (through
// cb_purge_scope_blobs, which sees scopes below that the caller may not)
// or as the operator.
func (s *Service) purgeBelowFull(ctx context.Context, q *db.Queries, sc db.Scope, asPrincipal bool) (int64, error) {
	if asPrincipal {
		return q.PurgeScopeBlobs(ctx, db.PurgeScopeBlobsParams{Changed: sc.ID, DepDefault: s.dep.Default, DepMax: s.dep.Max})
	}
	id := sc.ID
	return q.DeleteBlobsBelowFull(ctx, db.DeleteBlobsBelowFullParams{Changed: &id, DepDefault: s.dep.Default, DepMax: s.dep.Max})
}

// disableImportsBelowFull turns decision imports off for sc and every scope
// below it whose effective mode is no longer full: importing puts document
// text on the server, which only full allows.
func (s *Service) disableImportsBelowFull(ctx context.Context, q *db.Queries, sc db.Scope, asPrincipal bool) (int64, error) {
	if asPrincipal {
		return q.DisableDocImportsBelowFullAs(ctx, db.DisableDocImportsBelowFullAsParams{Changed: sc.ID, DepDefault: s.dep.Default, DepMax: s.dep.Max})
	}
	id := sc.ID
	return q.DisableDocImportsBelowFull(ctx, db.DisableDocImportsBelowFullParams{Changed: &id, DepDefault: s.dep.Default, DepMax: s.dep.Max})
}

// ErrImportsNeedFull refuses turning decision imports on in a scope whose
// effective source mode is not full.
var ErrImportsNeedFull = &memory.ValidationError{Msg: "decision imports put document text on the server, so they need the scope's source mode to be full"}

// SetDocImports turns decision imports on or off for a scope, as p, who
// must maintain the scope itself. Turning them on needs an effective mode
// of full. Turning them off leaves memories already imported alone.
func (s *Service) SetDocImports(ctx context.Context, p memory.Principal, scope string, on bool) (Policy, error) {
	return s.setDocImports(ctx, &p, scope, on)
}

// SetDocImportsOperator is the operator CLI's version.
func (s *Service) SetDocImportsOperator(ctx context.Context, scope string, on bool) (Policy, error) {
	return s.setDocImports(ctx, nil, scope, on)
}

func (s *Service) setDocImports(ctx context.Context, p *memory.Principal, scope string, on bool) (Policy, error) {
	return s.change(ctx, p, scope, func(q *db.Queries, sc db.Scope, by *uuid.UUID) error {
		if !on {
			_, err := q.DisableDocImports(ctx, sc.ID)
			return err
		}
		cur, err := s.effective(ctx, q, sc)
		if err != nil {
			return err
		}
		if cur.Mode != Full {
			return ErrImportsNeedFull
		}
		return q.EnableDocImports(ctx, db.EnableDocImportsParams{ScopeID: sc.ID, OrgID: sc.OrgID, EnabledBy: by})
	}, "source.doc_imports", map[string]any{"doc_imports": on})
}

// PurgeOperator deletes the stored source of every scope whose effective
// mode is not full, for the operator after lowering CODEBOARD_SOURCE_MAX
// or CODEBOARD_SOURCE_DEFAULT (settings changes purge by themselves).
func (s *Service) PurgeOperator(ctx context.Context) (int64, error) {
	var n int64
	err := postgres.WithTx(ctx, s.pool, uuid.Nil, func(tx postgres.Tx) error {
		var err error
		n, err = tx.Q.DeleteBlobsBelowFull(ctx, db.DeleteBlobsBelowFullParams{DepDefault: s.dep.Default, DepMax: s.dep.Max})
		if err != nil {
			return err
		}
		_, err = tx.Q.DisableDocImportsBelowFull(ctx, db.DisableDocImportsBelowFullParams{DepDefault: s.dep.Default, DepMax: s.dep.Max})
		return err
	})
	return n, err
}

// change applies fn as p (nil: the operator), purges stored source the
// change put below full, and audits it.
func (s *Service) change(ctx context.Context, p *memory.Principal, scope string,
	fn func(q *db.Queries, sc db.Scope, by *uuid.UUID) error, action string, details map[string]any) (Policy, error) {
	var out Policy
	actor := postgres.Actor{}
	var by *uuid.UUID
	if p != nil {
		actor = p.Actor()
		id := p.ID
		by = &id
	}
	err := postgres.WithActorTx(ctx, s.pool, actor, func(tx postgres.Tx) error {
		sc, err := memory.ResolveScopeTx(ctx, tx.Q, scope)
		if err != nil {
			return err
		}
		if p != nil {
			if err := memory.RequireRoleTx(ctx, tx.Q, *p, sc.ID, memory.RoleMaintainer); err != nil {
				if errors.Is(err, memory.ErrInherited) {
					return memory.ErrForbidden
				}
				return err
			}
		}
		before, err := s.effective(ctx, tx.Q, sc)
		if err != nil {
			return err
		}
		if err := fn(tx.Q, sc, by); err != nil {
			if errors.Is(err, ErrNotRoot) || errors.Is(err, ErrImportsNeedFull) {
				return err
			}
			return memory.MapDBError(err)
		}
		if out, err = s.effective(ctx, tx.Q, sc); err != nil {
			return err
		}
		purged, err := s.purgeBelowFull(ctx, tx.Q, sc, p != nil)
		if err != nil {
			return err
		}
		details["blobs_purged"] = purged
		disabled, err := s.disableImportsBelowFull(ctx, tx.Q, sc, p != nil)
		if err != nil {
			return err
		}
		if disabled > 0 {
			details["doc_imports_disabled"] = disabled
			if out, err = s.effective(ctx, tx.Q, sc); err != nil {
				return err
			}
		}
		actorID := uuid.Nil
		if p != nil {
			actorID = p.ID
		}
		details["before"], details["after"] = before.Mode, out.Mode
		scopeID := sc.ID
		return memory.AuditTx(ctx, tx, sc.OrgID, actorID, action, "scope", sc.ID.String(), &scopeID, details)
	})
	return out, err
}
