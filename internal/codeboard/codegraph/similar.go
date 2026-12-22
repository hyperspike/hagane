package codegraph

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// SimilarKind joins two declarations whose symbol embeddings are close
// (graphify's semantically_similar_to). Only the graph worker writes it;
// see docs/decisions/code-graph-similarity.md.
const SimilarKind = "semantically_similar_to"

// similarKinds are the node kinds compared: declarations with behaviour or
// shape. Fields, constants, variables and documents would mostly match on
// their names.
var similarKinds = []string{"function", "method", "class", "struct", "interface", "trait", "type", "enum", "protocol",
	"record", "query", "rpc", "message", "service"}

// Similarity configures the graph worker's similarity pass.
type Similarity struct {
	// Model is the embedding model whose vectors are compared, normally the
	// one graph_search uses.
	Model string
	// Threshold is the least cosine similarity for an edge.
	Threshold float64
	// K is the most neighbours kept per node (default 3).
	K int
	// MaxNodes skips graphs with more candidates than this (default 30,000):
	// the comparison is exact and quadratic.
	MaxNodes int
	// Quiet is how long a graph's embeddings must have been unchanged
	// before its edges are recomputed (default 30 s).
	Quiet time.Duration
}

func (s Similarity) withDefaults() Similarity {
	if s.K <= 0 {
		s.K = 3
	}
	if s.MaxNodes <= 0 {
		s.MaxNodes = 30000
	}
	if s.Quiet <= 0 {
		s.Quiet = 30 * time.Second
	}
	return s
}

// similarityBatch is the most graphs recomputed per pass.
const similarityBatch = 10

// SimilarityResult reports one similarity pass.
type SimilarityResult struct {
	Graphs           int
	Added, Removed   int64
	SkippedTooLarge  int
	SkippedContended int
}

// refreshSimilarity recomputes the similarity edges of graphs whose
// embeddings changed. Each graph is its own transaction, holding the
// graph's row so an ingest of it waits.
func (m *Maintainer) refreshSimilarity(ctx context.Context) (SimilarityResult, error) {
	var res SimilarityResult
	cfg := m.Similarity.withDefaults()
	due, err := db.New(m.pool).DueSimilarityGraphs(ctx, db.DueSimilarityGraphsParams{
		Model: cfg.Model, QuietSeconds: cfg.Quiet.Seconds(), MaxRows: similarityBatch})
	if err != nil {
		return res, fmt.Errorf("find graphs due for similarity: %w", err)
	}
	for _, g := range due {
		tx, err := m.pool.Begin(ctx)
		if err != nil {
			return res, err
		}
		added, removed, outcome, err := similarityTx(ctx, tx, cfg, g.ID, g.Latest)
		if err == nil {
			err = tx.Commit(ctx)
		}
		_ = tx.Rollback(ctx)
		if err != nil {
			return res, fmt.Errorf("similarity of graph %s: %w", g.ID, err)
		}
		switch outcome {
		case similarityLocked:
			res.SkippedContended++
		case similarityTooLarge:
			res.SkippedTooLarge++
			if m.Logger != nil {
				m.Logger.Warn("graph too large for similarity edges", "graph", g.ID, "max_nodes", cfg.MaxNodes)
			}
		default:
			res.Graphs++
			res.Added += added
			res.Removed += removed
		}
	}
	return res, nil
}

type similarityOutcome int

const (
	similarityDone similarityOutcome = iota
	similarityLocked
	similarityTooLarge
)

func similarityTx(ctx context.Context, tx pgx.Tx, cfg Similarity, graph uuid.UUID, latest time.Time) (added, removed int64, _ similarityOutcome, _ error) {
	q := db.New(tx)
	if _, err := q.LockCodeGraphForSimilarity(ctx, graph); err != nil {
		if err == pgx.ErrNoRows {
			return 0, 0, similarityLocked, nil // an ingest holds it; next pass
		}
		return 0, 0, 0, err
	}
	done := func() error {
		return q.SetCodeGraphSimilarityAt(ctx, db.SetCodeGraphSimilarityAtParams{ID: graph, SimilarityAt: &latest})
	}
	n, err := q.CountSimilarityCandidates(ctx, db.CountSimilarityCandidatesParams{Model: cfg.Model, GraphID: graph, Kinds: similarKinds})
	if err != nil {
		return 0, 0, 0, err
	}
	if n > int64(cfg.MaxNodes) {
		// Marked done, so the graph is not re-counted every pass; any
		// edges it has stay until it shrinks.
		return 0, 0, similarityTooLarge, done()
	}
	rows, err := q.SimilarityCandidates(ctx, db.SimilarityCandidatesParams{Model: cfg.Model, GraphID: graph, Kinds: similarKinds})
	if err != nil {
		return 0, 0, 0, err
	}
	links, err := q.CodeEdgesForCommunities(ctx, graph)
	if err != nil {
		return 0, 0, 0, err
	}
	cands := make([]simCandidate, len(rows))
	for i, r := range rows {
		cands[i] = simCandidate{id: r.ID, key: r.Key, file: r.FilePath, vec: r.Embedding.Slice()}
	}
	linked := make(map[[2]uuid.UUID]bool, len(links))
	for _, l := range links {
		linked[[2]uuid.UUID{l.Src, l.Dst}], linked[[2]uuid.UUID{l.Dst, l.Src}] = true, true
	}
	want := nearestPairs(cands, linked, cfg.Threshold, cfg.K)

	have, err := q.SimilarityEdges(ctx, graph)
	if err != nil {
		return 0, 0, 0, err
	}
	var stale []uuid.UUID
	kept := map[[2]uuid.UUID]bool{}
	for _, e := range have {
		p := [2]uuid.UUID{e.Src, e.Dst}
		if c, ok := want[p]; ok && c.confidence == e.Confidence && !kept[p] {
			kept[p] = true
			continue
		}
		stale = append(stale, e.ID)
	}
	if len(stale) > 0 {
		if removed, err = q.DeleteSimilarityEdges(ctx, stale); err != nil {
			return 0, 0, 0, err
		}
	}
	if len(rows) > 0 {
		ins := db.InsertSimilarityEdgesParams{OrgID: rows[0].OrgID, ScopeID: rows[0].ScopeID, GraphID: graph}
		keys := make([][2]uuid.UUID, 0, len(want))
		for p := range want {
			if !kept[p] {
				keys = append(keys, p)
			}
		}
		slices.SortFunc(keys, func(a, b [2]uuid.UUID) int {
			return cmp.Or(slices.Compare(a[0][:], b[0][:]), slices.Compare(a[1][:], b[1][:]))
		})
		for _, p := range keys {
			c := want[p]
			ins.Srcs = append(ins.Srcs, p[0])
			ins.Dsts = append(ins.Dsts, p[1])
			ins.Confidences = append(ins.Confidences, c.confidence)
			ins.OriginPaths = append(ins.OriginPaths, c.origin)
			if len(ins.Srcs) == batchSize {
				n, err := q.InsertSimilarityEdges(ctx, ins)
				if err != nil {
					return 0, 0, 0, err
				}
				added += n
				ins.Srcs, ins.Dsts, ins.Confidences, ins.OriginPaths = nil, nil, nil, nil
			}
		}
		if len(ins.Srcs) > 0 {
			n, err := q.InsertSimilarityEdges(ctx, ins)
			if err != nil {
				return 0, 0, 0, err
			}
			added += n
		}
	}
	return added, removed, similarityDone, done()
}

type simCandidate struct {
	id        uuid.UUID
	key, file string
	vec       []float32
}

type simEdge struct {
	confidence int16
	origin     string
}

// nearestPairs finds, for each candidate, its K most similar candidates in
// other files that no edge already joins, at or above threshold, by exact
// cosine similarity. A pair is one undirected edge, stored from the node
// with the smaller key, whose file is its origin. Confidence is the
// similarity as a percentage, at most 95: the edge is a heuristic.
func nearestPairs(cands []simCandidate, linked map[[2]uuid.UUID]bool, threshold float64, k int) map[[2]uuid.UUID]simEdge {
	norm := make([][]float32, len(cands))
	for i, c := range cands {
		var s float64
		for _, x := range c.vec {
			s += float64(x) * float64(x)
		}
		v := make([]float32, len(c.vec))
		if s > 0 {
			inv := float32(1 / math.Sqrt(s))
			for j, x := range c.vec {
				v[j] = x * inv
			}
		}
		norm[i] = v
	}
	type hit struct {
		j int
		s float32
	}
	best := make([][]hit, len(cands))
	var wg sync.WaitGroup
	work := make(chan int)
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := range work {
				var top []hit
				for j := range cands {
					if j == i || cands[j].file == cands[i].file || len(norm[j]) != len(norm[i]) ||
						linked[[2]uuid.UUID{cands[i].id, cands[j].id}] {
						continue
					}
					var s float32
					for d, x := range norm[i] {
						s += x * norm[j][d]
					}
					if float64(s) < threshold {
						continue
					}
					h := hit{j, s}
					pos, _ := slices.BinarySearchFunc(top, h, func(a, b hit) int {
						return cmp.Or(cmp.Compare(b.s, a.s), cmp.Compare(a.j, b.j))
					})
					if pos < k {
						top = slices.Insert(top, pos, h)
						if len(top) > k {
							top = top[:k]
						}
					}
				}
				best[i] = top
			}
		})
	}
	for i := range cands {
		work <- i
	}
	close(work)
	wg.Wait()
	out := map[[2]uuid.UUID]simEdge{}
	for i, top := range best {
		for _, h := range top {
			a, b := i, h.j
			if cands[b].key < cands[a].key {
				a, b = b, a
			}
			conf := min(int16(math.Round(float64(h.s)*100)), 95)
			out[[2]uuid.UUID{cands[a].id, cands[b].id}] = simEdge{confidence: conf, origin: cands[a].file}
		}
	}
	return out
}
