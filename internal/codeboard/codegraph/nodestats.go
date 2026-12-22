package codegraph

import (
	"context"
	"math"

	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// NodeStats are the fields of a graph's nodes that only the server
// computes, as parallel slices in key byte order: what the client daemon's
// local index adds to its own extraction (docs/decisions/
// client-graph-index.md). HubScores holds NaN for a node the worker has
// not scored; Communities -1 for a node without a community.
type NodeStats struct {
	Keys        []string
	Degrees     []int32
	HubScores   []float32
	Communities []int32
}

// NodeStats returns every node's degree, hub score and community. It needs
// reader on the graph's scope, as the other graph reads do; the keys are
// already visible to every reader.
func (s *Service) NodeStats(ctx context.Context, p memory.Principal, ref GraphRef) (Graph, NodeStats, error) {
	var out NodeStats
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		rows, err := q.CodeNodeStats(ctx, g.ID)
		if err != nil {
			return err
		}
		out = NodeStats{Keys: make([]string, len(rows)), Degrees: make([]int32, len(rows)),
			HubScores: make([]float32, len(rows)), Communities: make([]int32, len(rows))}
		for i, r := range rows {
			out.Keys[i], out.Degrees[i] = r.Key, r.Degree
			out.HubScores[i], out.Communities[i] = float32(math.NaN()), -1
			if r.HubScore != nil {
				out.HubScores[i] = *r.HubScore
			}
			if r.Community != nil {
				out.Communities[i] = *r.Community
			}
		}
		return nil
	})
	return g, out, err
}
