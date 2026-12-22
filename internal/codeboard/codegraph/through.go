package codegraph

import (
	"context"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// ThroughOrigin is the origin path of calls edges the graph worker adds
// through dependencies' callbacks (docs/decisions/reference-graphs.md,
// step 5). Ingest never writes it (migration 00034).
const ThroughOrigin = ".codeboard/through"

// refreshThrough replaces graph's through edges: for each call of a
// dependency function whose callback summary reaches a field the graph
// binds a function to (rootCmd.Execute() and RunE: runServe), and each
// callback handed to an argument the dependency function calls
// (connect.NewUnaryHandler("/x", s.Ingest)), an inferred calls edge from
// the caller to the bound function, with the dependency function as its
// via. It returns the edges written.
func refreshThrough(ctx context.Context, q *db.Queries, graph uuid.UUID) (int64, error) {
	if _, err := q.DeleteThroughEdges(ctx, graph); err != nil {
		return 0, err
	}
	return q.InsertThroughEdges(ctx, graph)
}
