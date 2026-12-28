package secrets

import (
	"context"
	"errors"

	"github.com/google/uuid"
)

// ErrTenantKeyUnavailable is an enterprise's own key (its KEK) refusing,
// or not answering: what it keeps can't be sealed or opened until an owner
// restores access to the key (docs/design/customer-kms.md §4).
var ErrTenantKeyUnavailable = errors.New("tenant key unavailable")

// Scope is whose data a seal is for: an org's or an enterprise's. A
// sealer that keeps tenants' data under their own keys picks the key by
// it; the instance's store ignores it.
type Scope struct {
	Kind string // org or enterprise
	ID   uuid.UUID
}

// Scope kinds.
const (
	ScopeOrg        = "org"
	ScopeEnterprise = "enterprise"
)

type scopeKey struct{}

// ForOrg is ctx sealing for org id: its secrets, and its repos'.
func ForOrg(ctx context.Context, id uuid.UUID) context.Context {
	return context.WithValue(ctx, scopeKey{}, Scope{Kind: ScopeOrg, ID: id})
}

// ForEnterprise is ctx sealing for enterprise id's own secrets.
func ForEnterprise(ctx context.Context, id uuid.UUID) context.Context {
	return context.WithValue(ctx, scopeKey{}, Scope{Kind: ScopeEnterprise, ID: id})
}

// ScopeFrom is ctx's scope, if it has one.
func ScopeFrom(ctx context.Context) (Scope, bool) {
	s, ok := ctx.Value(scopeKey{}).(Scope)
	return s, ok && s.ID != uuid.Nil
}
