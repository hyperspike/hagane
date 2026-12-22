package codegraph

import (
	"context"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Mixed-direction paths. pgGraph's shortest_path follows edges one way,
// and many questions join two nodes that both point at a third, or that a
// third points at: a route reaches a metric through its middleware, and an
// alert references the metric, so no directed path runs from the route to
// the alert. When neither direction connects two nodes, ShortestPath looks
// for a path that turns once:
//
//   - converging, a →* m ←* b: both reach m (the route and the alert both
//     reach the metric);
//   - diverging, a ←* m →* b: m reaches both (one function calls both).
//
// Each is a bidirectional breadth-first search over code_edges, under the
// caller's row-level security, expanding the smaller frontier first. The
// shorter path wins, a converging one on a tie: what two nodes share
// downstream says more than a common caller.
//
// Structural kinds are skipped unless edge kinds are named: through
// contains, method, changes_with, semantically_similar_to and member,
// everything in a file, or anything similar or grouped, would be joined.

// mixedSkip are the edge kinds a mixed path does not follow by default.
var mixedSkip = []string{"contains", "method", "changes_with", "semantically_similar_to", MemberKind, DocumentsKind, DocumentedInKind}

// maxMixedVisited bounds the nodes each side of a mixed search reaches.
const maxMixedVisited = 20000

// mixedBatch bounds the frontier sent in one query.
const mixedBatch = 5000

type mixedHop struct {
	prev uuid.UUID
	kind string
}

type mixedSide struct {
	dist     map[uuid.UUID]int
	parent   map[uuid.UUID]mixedHop
	frontier []uuid.UUID
	depth    int
}

func newMixedSide(start uuid.UUID) *mixedSide {
	return &mixedSide{dist: map[uuid.UUID]int{start: 0}, parent: map[uuid.UUID]mixedHop{}, frontier: []uuid.UUID{start}}
}

// mixedResult is a mixed path: the nodes from a to b with the edge kind
// into each, and whether that edge runs backwards along the path.
type mixedResult struct {
	ids     []uuid.UUID
	via     []string
	reverse []bool
	meet    uuid.UUID
}

// mixedPath finds the shortest path from a to b that turns once, or nil.
func mixedPath(ctx context.Context, q *db.Queries, graph, a, b uuid.UUID, maxDepth int, kinds []string) (*mixedResult, string, error) {
	skip := mixedSkip
	if len(kinds) > 0 {
		skip = []string{}
	} else {
		kinds = []string{}
	}
	conv, err := meet(ctx, q, graph, a, b, maxDepth, kinds, skip, true)
	if err != nil {
		return nil, "", err
	}
	limit := maxDepth
	if conv != nil {
		limit = len(conv.ids) - 2 // a diverging path must be shorter to win
	}
	var div *mixedResult
	if limit >= 2 {
		if div, err = meet(ctx, q, graph, a, b, limit, kinds, skip, false); err != nil {
			return nil, "", err
		}
	}
	switch {
	case div != nil && (conv == nil || len(div.ids) < len(conv.ids)):
		return div, "diverging", nil
	case conv != nil:
		return conv, "converging", nil
	}
	return nil, "", nil
}

// meet searches from a and b along outgoing edges (converging) or
// incoming ones (diverging) for a node both reach within maxDepth hops in
// all.
func meet(ctx context.Context, q *db.Queries, graph, a, b uuid.UUID, maxDepth int, kinds, skip []string, out bool) (*mixedResult, error) {
	sa, sb := newMixedSide(a), newMixedSide(b)
	// A side whose frontier is empty has reached all it can; the other
	// goes on until it meets what that side reached.
	open := func(s *mixedSide) bool { return len(s.frontier) > 0 && len(s.dist) < maxMixedVisited }
	for sa.depth+sb.depth < maxDepth && (open(sa) || open(sb)) {
		s, other := sa, sb
		if !open(sa) || open(sb) && len(sb.frontier) < len(sa.frontier) {
			s, other = sb, sa
		}
		next, err := expand(ctx, q, graph, s, kinds, skip, out)
		if err != nil {
			return nil, err
		}
		s.frontier, s.depth = next, s.depth+1
		best, bestLen := uuid.Nil, -1
		for _, n := range next {
			if n == a || n == b {
				continue // a directed path, which the caller already looked for
			}
			if d, ok := other.dist[n]; ok {
				if l := s.dist[n] + d; bestLen < 0 || l < bestLen || l == bestLen && n.String() < best.String() {
					best, bestLen = n, l
				}
			}
		}
		if bestLen >= 0 {
			return joinMixed(sa, sb, a, b, best, out), nil
		}
	}
	return nil, nil
}

// expand takes one breadth-first step from a side's frontier, returning
// the newly reached nodes.
func expand(ctx context.Context, q *db.Queries, graph uuid.UUID, s *mixedSide, kinds, skip []string, out bool) ([]uuid.UUID, error) {
	var next []uuid.UUID
	for i := 0; i < len(s.frontier); i += mixedBatch {
		ids := s.frontier[i:min(i+mixedBatch, len(s.frontier))]
		type step struct {
			from, to uuid.UUID
			kind     string
		}
		var steps []step
		if out {
			rows, err := q.CodePathEdgesFrom(ctx, db.CodePathEdgesFromParams{GraphID: graph, Ids: ids, Kinds: kinds, Skip: skip})
			if err != nil {
				return nil, err
			}
			for _, r := range rows {
				steps = append(steps, step{r.Src, r.Dst, r.Kind})
			}
		} else {
			rows, err := q.CodePathEdgesTo(ctx, db.CodePathEdgesToParams{GraphID: graph, Ids: ids, Kinds: kinds, Skip: skip})
			if err != nil {
				return nil, err
			}
			for _, r := range rows {
				steps = append(steps, step{r.Dst, r.Src, r.Kind})
			}
		}
		for _, st := range steps {
			if _, seen := s.dist[st.to]; seen {
				continue
			}
			s.dist[st.to] = s.depth + 1
			s.parent[st.to] = mixedHop{st.from, st.kind}
			next = append(next, st.to)
			if len(s.dist) >= maxMixedVisited {
				return next, nil
			}
		}
	}
	return next, nil
}

// joinMixed lays out the path a ... m ... b. Converging, a's hops run
// forward to m and b's run backwards from m; diverging, the other way.
func joinMixed(sa, sb *mixedSide, a, b, m uuid.UUID, out bool) *mixedResult {
	// a's chain, from m back to a.
	var left []uuid.UUID
	var leftVia []string
	for n := m; n != a; n = sa.parent[n].prev {
		left = append(left, n)
		leftVia = append(leftVia, sa.parent[n].kind)
	}
	r := &mixedResult{ids: []uuid.UUID{a}, via: []string{""}, reverse: []bool{false}, meet: m}
	for i := len(left) - 1; i >= 0; i-- {
		r.ids = append(r.ids, left[i])
		r.via = append(r.via, leftVia[i])
		r.reverse = append(r.reverse, !out)
	}
	// b's chain, from m on to b: the hop into each node is the one that
	// reached the node before it from b's side.
	for n := m; n != b; {
		h := sb.parent[n]
		r.ids = append(r.ids, h.prev)
		r.via = append(r.via, h.kind)
		r.reverse = append(r.reverse, out)
		n = h.prev
	}
	return r
}
