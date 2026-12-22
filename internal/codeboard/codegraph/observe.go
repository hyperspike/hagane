package codegraph

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph/lookup"
)

// LookupObserver receives measurements of code lookups (docs/decisions/
// code-lookups.md, phase 0); telemetry.Metrics implements it. op is find,
// resolve, source, node_sources or grep. tier is how the lookup matched:
// key, exact, prefix, substring, fuzzy, section, none, ambiguous or error.
type LookupObserver interface {
	Lookup(op, tier string, d time.Duration)
	// SourceServed counts stored source returned to the caller.
	SourceServed(op string, bytes int)
	// BlobFetched counts one stored file read from the database.
	BlobFetched(bytes int)
}

// tracer is the instrumentation scope for code lookup spans. Spans carry
// match tiers, row counts and byte counts, never queries or source.
var tracer = otel.Tracer("github.com/hyperspike/hagane/internal/codeboard/codegraph")

// span starts a span for one stage of a lookup.
func span(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	return tracer.Start(ctx, name, trace.WithAttributes(attrs...))
}

// observe reports a finished lookup to s.Observer and on the current span.
func (s *Service) observe(ctx context.Context, op, tier string, start time.Time, err error) {
	if err != nil && tier == "" {
		tier = "error"
	}
	if tier == "" {
		tier = "none"
	}
	trace.SpanFromContext(ctx).SetAttributes(attribute.String("codeboard.lookup.tier", tier))
	if s.Observer != nil {
		s.Observer.Lookup(op, tier, time.Since(start))
	}
}

// served reports stored source returned by op.
func (s *Service) served(op string, bytes int) {
	if s.Observer != nil && bytes > 0 {
		s.Observer.SourceServed(op, bytes)
	}
}

// matchTier names a FindCodeNodes match rank.
func matchTier(rank int32) string { return lookup.Tier(int(rank)) }
