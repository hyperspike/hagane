package memory

import (
	"context"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Helpers for other domain packages (such as internal/codegraph) that run
// their own transactions but must apply the same scope resolution, role
// checks, attribution and audit rules as memories.

// Actor is the transaction identity for p.
func (p Principal) Actor() postgres.Actor { return p.actor() }

// ResolveScopeTx resolves a scope path or id inside q's transaction.
func ResolveScopeTx(ctx context.Context, q *db.Queries, ref string) (db.Scope, error) {
	return resolveScope(ctx, q, ref)
}

// RequireRoleTx requires at least min on scopeID. Scopes the principal
// cannot read are ErrNotFound; scopes readable only as inherited are
// ErrInherited; insufficient roles are ErrForbidden.
func RequireRoleTx(ctx context.Context, q *db.Queries, p Principal, scopeID uuid.UUID, min Role) error {
	return requireRole(ctx, q, p, scopeID, min)
}

// AuditTx appends a success audit event in tx. Details must hold
// identifiers and counts only.
func AuditTx(ctx context.Context, tx postgres.Tx, org, actor uuid.UUID, action, targetType, targetID string, scope *uuid.UUID, details map[string]any) error {
	return audit(ctx, tx, org, actor, action, targetType, targetID, scope, details)
}

// AttributionJSON is the client attribution in ctx, encoded for storage.
func AttributionJSON(ctx context.Context) []byte { return attributionJSON(ctx) }

// MapDBError maps PostgreSQL errors to domain errors.
func MapDBError(err error) error { return mapDBError(err) }

// AuditDenial records a refused action in its own transaction (see
// auditDenial).
func (s *Service) AuditDenial(ctx context.Context, p Principal, action, targetType, targetID string, cause error) {
	s.auditDenial(ctx, p, action, targetType, targetID, cause)
}
