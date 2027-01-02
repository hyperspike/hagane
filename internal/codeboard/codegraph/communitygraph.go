package codegraph

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// CommunityLink counts the structural edges from one community to another.
type CommunityLink struct {
	Src   int   `json:"src"`
	Dst   int   `json:"dst"`
	Edges int64 `json:"edges"`
}

// CommunityGraph is a graph's largest communities as nodes, with the edges
// between them: an overview to draw before any single node is chosen.
type CommunityGraph struct {
	Communities []Community     `json:"communities"`
	Links       []CommunityLink `json:"links"`
	// Total is how many communities the graph has.
	Total int64 `json:"total"`
}

// maxCommunityLinks bounds the links of an overview; the busiest come
// first.
const maxCommunityLinks = 2000

// CommunityOverview returns the largest communities (up to limit, default
// 60, at most MaxLimit) and the edge counts between them. It is empty until
// the graph worker has processed the graph (Graph.AnalyticsPending).
func (s *Service) CommunityOverview(ctx context.Context, p access.Caller, ref GraphRef, limit int) (Graph, CommunityGraph, error) {
	out := CommunityGraph{Communities: []Community{}, Links: []CommunityLink{}}
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		cs, err := communitySummaries(ctx, q, g.ID, nil, clamp(limit, 60, MaxLimit))
		if err != nil || len(cs) == 0 {
			return err
		}
		out.Communities = cs
		if out.Total, err = q.CodeCommunityCount(ctx, g.ID); err != nil {
			return err
		}
		ids := make([]int32, len(cs))
		for i, c := range cs {
			ids[i] = int32(c.ID) // #nosec G115 -- c.ID was read from an int32 community column
		}
		links, err := q.CodeCommunityPairLinks(ctx, db.CodeCommunityPairLinksParams{GraphID: g.ID, Communities: ids, MaxRows: maxCommunityLinks})
		for _, l := range links {
			out.Links = append(out.Links, CommunityLink{Src: int(l.Src), Dst: int(l.Dst), Edges: l.Edges})
		}
		return err
	})
	return g, out, err
}
