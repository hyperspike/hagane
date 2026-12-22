package memory

import (
	"context"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
)

// The caller, its attribution and the shared errors moved to package
// access, so the code graph doesn't depend on memories. These names keep
// the memory code as it was until it goes (docs/design/s5-graph.md, G3).

// Principal is an authenticated actor (access.Caller).
type Principal = access.Caller

// Attribution is a bounded snapshot supplied by transport and
// authentication adapters (access.Attribution).
type Attribution = access.Attribution

// ValidationError describes invalid input.
type ValidationError = access.ValidationError

const (
	AuthPAT    = access.AuthPAT
	AuthOAuth  = access.AuthOAuth
	AuthPortal = access.AuthPortal

	ClientSourceMCPClientInfo = access.ClientSourceMCPClientInfo
	ClientSourceUserAgent     = access.ClientSourceUserAgent
)

var (
	ErrNotFound  = access.ErrNotFound
	ErrForbidden = access.ErrForbidden
)

// WithAttribution records a sanitised attribution in ctx.
func WithAttribution(ctx context.Context, a Attribution) context.Context {
	return access.WithAttribution(ctx, a)
}

// AttributionFrom is the attribution in ctx.
func AttributionFrom(ctx context.Context) Attribution { return access.AttributionFrom(ctx) }

func attributionJSON(ctx context.Context) []byte { return access.AttributionJSON(ctx) }

func decodeAttribution(b []byte) Attribution { return access.DecodeAttribution(b) }

func withPublicAttribution(ctx context.Context, extra map[string]any) map[string]any {
	return access.WithPublicAttribution(ctx, extra)
}

func mapDBError(err error) error { return access.MapDBError(err) }

func actorOf(p Principal) postgres.Actor { return p.Actor() }

// browserReview reports whether p may complete a review: a human principal
// in an authenticated portal session. A principal kind alone does not prove
// human involvement; the browser interaction is the workflow boundary.
func browserReview(p Principal) bool {
	return p.AuthMethod == AuthPortal && p.Kind == "human"
}
