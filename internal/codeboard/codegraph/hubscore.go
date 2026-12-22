package codegraph

import (
	"context"
	"fmt"
	"math"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Hub scores. Degree counts every edge alike: a test helper a hundred
// tests call, or a struct whose fields are all referenced, ranks with the
// code everything runs through. hub_score is PageRank over dependency
// edges (DependencyKinds), each pointing from the dependent to what it
// depends on and weighted by confidence, so a node scores high when code
// that itself matters depends on it. Edges out of test and generated code
// are left out, as graph_hubs leaves those nodes out: being called by
// tests is not being central. Edges into and out of dependency nodes are
// left out too (dependencies.go).
//
// Scores are scaled so the average node is 1, and rounded to three
// decimals so an unchanged graph writes nothing. graph_hubs ranks by
// score, then degree.

const (
	hubDamping    = 0.85
	hubIterations = 100
	hubTolerance  = 1e-9 // L1 change in the rank vector that ends iteration
)

// refreshHubScores recomputes a graph's hub scores and writes the nodes
// whose score changed, returning how many.
func refreshHubScores(ctx context.Context, q *db.Queries, graph uuid.UUID) (int64, error) {
	rows, err := q.CodeNodesForCommunities(ctx, graph)
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	nodes := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		nodes[i] = r.ID
	}
	edges, err := q.CodeEdgesForHubScores(ctx, db.CodeEdgesForHubScoresParams{GraphID: graph, Kinds: DependencyKinds})
	if err != nil {
		return 0, err
	}
	plumbing, err := q.CodePlumbingNodeIDs(ctx, graph)
	if err != nil {
		return 0, err
	}
	skip := make(map[uuid.UUID]bool, len(plumbing))
	for _, id := range plumbing {
		skip[id] = true
	}
	outside, err := outsideNodes(ctx, q, graph)
	if err != nil {
		return 0, err
	}
	index := make(map[uuid.UUID]int32, len(nodes))
	for i, id := range nodes {
		index[id] = int32(i)
	}
	var src, dst []int32
	var w []float64
	for _, e := range edges {
		a, ok1 := index[e.Src]
		b, ok2 := index[e.Dst]
		if !ok1 || !ok2 || a == b || skip[e.Src] || outside[e.Src] || outside[e.Dst] {
			continue
		}
		src, dst, w = append(src, a), append(dst, b), append(w, float64(max(e.Confidence, 1))/100)
	}
	rank := pageRank(len(nodes), src, dst, w)
	scores := make([]float32, len(rank))
	for i, r := range rank {
		scores[i] = float32(math.Round(r*float64(len(rank))*1000) / 1000)
	}
	n, err := q.SetCodeNodeHubScores(ctx, db.SetCodeNodeHubScoresParams{GraphID: graph, Ids: nodes, Scores: scores})
	if err != nil {
		return 0, fmt.Errorf("set hub scores: %w", err)
	}
	return n, nil
}

// pageRank is weighted PageRank over n nodes and the edges src[i] ->
// dst[i] of weight w[i]. Rank a node cannot pass on (no outgoing edges) is
// spread over every node, as a random surfer restarting would. The ranks
// sum to 1.
func pageRank(n int, src, dst []int32, w []float64) []float64 {
	out := make([]float64, n) // total outgoing weight per node
	for i, s := range src {
		out[s] += w[i]
	}
	rank := make([]float64, n)
	for i := range rank {
		rank[i] = 1 / float64(n)
	}
	next := make([]float64, n)
	for range hubIterations {
		dangling := 0.0
		for i, r := range rank {
			if out[i] == 0 {
				dangling += r
			}
		}
		base := (1-hubDamping)/float64(n) + hubDamping*dangling/float64(n)
		for i := range next {
			next[i] = base
		}
		for i, s := range src {
			next[dst[i]] += hubDamping * rank[s] * w[i] / out[s]
		}
		diff := 0.0
		for i := range rank {
			diff += math.Abs(next[i] - rank[i])
		}
		rank, next = next, rank
		if diff < hubTolerance {
			break
		}
	}
	return rank
}
