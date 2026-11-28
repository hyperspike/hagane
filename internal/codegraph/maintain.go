package codegraph

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"vouchersecurity.com/codeboard/internal/postgres/db"
)

// Maintainer keeps code graphs fast to traverse after ingests. It runs as
// the codeboard_graph role (migration 00012) and, on each pass:
//
//  1. claims graphs marked analytics_due by an ingest and recomputes their
//     node degrees and communities (communities.go), then clears the mark;
//  2. runs pgGraph's graph.maintenance(), which folds pending changes into
//     the traversal base. Until it does, every traversal replays the
//     overlay (seconds per query after a large ingest instead of
//     milliseconds; see docs/decisions/code-graph-schema.md).
//
// Maintenance is retried on every pass until it succeeds, including once at
// startup, so a crash between steps 1 and 2 is recovered.
type Maintainer struct {
	pool *pgxpool.Pool
	// Batch is the most graphs claimed per pass (default 50).
	Batch  int
	Logger *slog.Logger
	// Similarity, when set, keeps semantically_similar_to edges current
	// with the graphs' symbol embeddings (similar.go).
	Similarity *Similarity

	pending   bool
	lastPass  atomic.Int64 // unix nanoseconds of the last completed pass
	lastPrune time.Time
}

// Change log pruning (migration 00021): hourly, in batches.
const (
	pruneEvery   = time.Hour
	pruneBatch   = 10000
	pruneBatches = 10
)

// NewMaintainer returns a maintainer on a codeboard_graph pool.
func NewMaintainer(pool *pgxpool.Pool) *Maintainer {
	return &Maintainer{pool: pool, Batch: 50, pending: true}
}

// LastPass is when the last pass completed (zero before the first).
func (m *Maintainer) LastPass() time.Time {
	n := m.lastPass.Load()
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n)
}

// PassResult reports one pass.
type PassResult struct {
	Graphs      int   // graphs whose analytics were refreshed
	NodesUpdate int64 // nodes whose degree changed
	// CommunityUpdates counts nodes whose community changed.
	CommunityUpdates int64
	// HubScoreUpdates counts nodes whose hub score changed.
	HubScoreUpdates int64
	// LayoutUpdates counts the positions of the layouts that changed
	// (layout.go).
	LayoutUpdates int64
	Maintained    bool // graph.maintenance() ran successfully
	// Deferred means maintenance could not take its locks because writers
	// were active (SQLSTATE 55P03); it is retried on the next pass.
	Deferred bool
	// Similarity reports the similarity pass, when configured.
	Similarity SimilarityResult
	// ChangesPruned counts change log rows past retention removed.
	ChangesPruned int64
	// BlobsDeleted counts stored source files no graph referenced.
	BlobsDeleted int64
}

// BlobGrace is how long an unreferenced source file is kept: a client
// uploads blobs before the ingest that references them.
var BlobGrace = 24 * time.Hour

// RunOnce performs one pass.
func (m *Maintainer) RunOnce(ctx context.Context) (PassResult, error) {
	var res PassResult
	ids, err := m.refresh(ctx, &res)
	if err != nil {
		return res, err
	}
	res.Graphs = len(ids)
	if len(ids) > 0 {
		m.pending = true
	}
	if m.Similarity != nil {
		if res.Similarity, err = m.refreshSimilarity(ctx); err != nil {
			return res, err
		}
		if res.Similarity.Added+res.Similarity.Removed > 0 {
			m.pending = true
		}
	}
	if time.Since(m.lastPrune) >= pruneEvery {
		if res.ChangesPruned, err = m.prune(ctx); err != nil {
			return res, err
		}
		if res.BlobsDeleted, err = m.gcBlobs(ctx); err != nil {
			return res, err
		}
		m.lastPrune = time.Now()
	}
	if m.pending {
		// graph.maintenance() must run outside a transaction holding locks
		// on the registered tables, so after the refresh has committed.
		_, err := m.pool.Exec(ctx, "SELECT * FROM graph.maintenance()")
		var pgErr *pgconn.PgError
		switch {
		case err == nil:
			m.pending, res.Maintained = false, true
		case errors.As(err, &pgErr) && pgErr.Code == "55P03":
			res.Deferred = true
		default:
			return res, fmt.Errorf("graph maintenance: %w", err)
		}
	}
	m.lastPass.Store(time.Now().UnixNano())
	return res, nil
}

// refresh recomputes analytics for a batch of claimed graphs in one
// transaction. Community detection runs while the claim holds each graph's
// row, so an ingest of the same graph waits for it (about 2 s for a graph of
// 200,000 nodes and 800,000 edges, and about 4 s more for its layout).
func (m *Maintainer) refresh(ctx context.Context, res *PassResult) (ids []uuid.UUID, err error) {
	batch := m.Batch
	if batch <= 0 {
		batch = 50
	}
	tx, err := m.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	ids, err = q.ClaimDueCodeGraphs(ctx, int32(batch))
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	var updated, moved, scored, placed int64
	for _, id := range ids {
		n, err := q.RefreshCodeNodeDegrees(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("refresh degrees of graph %s: %w", id, err)
		}
		updated += n
		c, st, err := refreshCommunities(ctx, q, id)
		if err != nil {
			return nil, fmt.Errorf("refresh communities of graph %s: %w", id, err)
		}
		moved += c
		l, err := refreshLayout(ctx, q, id, st)
		if err != nil {
			return nil, fmt.Errorf("refresh layout of graph %s: %w", id, err)
		}
		placed += l
		h, err := refreshHubScores(ctx, q, id)
		if err != nil {
			return nil, fmt.Errorf("refresh hub scores of graph %s: %w", id, err)
		}
		scored += h
	}
	if err := q.ClearCodeGraphsDue(ctx, ids); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	res.NodesUpdate, res.CommunityUpdates, res.HubScoreUpdates, res.LayoutUpdates = updated, moved, scored, placed
	return ids, nil
}

// prune removes change log rows past retention, a batch at a time.
func (m *Maintainer) prune(ctx context.Context) (int64, error) {
	q := db.New(m.pool)
	var total int64
	for range pruneBatches {
		n, err := q.PruneCodeGraphChanges(ctx, pruneBatch)
		if err != nil {
			return total, fmt.Errorf("prune change log: %w", err)
		}
		total += n
		if n < pruneBatch {
			break
		}
	}
	return total, nil
}

// gcBlobs deletes stored source files no graph of their scope references
// after BlobGrace, a batch at a time (migration 00023).
func (m *Maintainer) gcBlobs(ctx context.Context) (int64, error) {
	q := db.New(m.pool)
	var total int64
	for range pruneBatches {
		n, err := q.GCCodeBlobs(ctx, db.GCCodeBlobsParams{GraceSeconds: BlobGrace.Seconds(), MaxRows: pruneBatch})
		if err != nil {
			return total, fmt.Errorf("clean up source files: %w", err)
		}
		total += n
		if n < pruneBatch {
			break
		}
	}
	return total, nil
}

// Run performs a pass every interval until ctx ends. Pass errors are
// logged and retried; they never stop the loop.
func (m *Maintainer) Run(ctx context.Context, interval time.Duration) error {
	logger := m.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		res, err := m.RunOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		switch {
		case err != nil:
			logger.Error("graph maintenance pass", "err", err)
		case res.Graphs > 0 || res.Maintained || res.Deferred || res.Similarity.Graphs > 0 || res.ChangesPruned > 0 ||
			res.BlobsDeleted > 0:
			logger.Info("graph maintenance pass", "graphs", res.Graphs, "nodes_updated", res.NodesUpdate,
				"community_updates", res.CommunityUpdates, "hub_score_updates", res.HubScoreUpdates,
				"layout_updates", res.LayoutUpdates, "maintained", res.Maintained, "deferred", res.Deferred,
				"similarity_graphs", res.Similarity.Graphs, "similarity_added", res.Similarity.Added,
				"similarity_removed", res.Similarity.Removed, "changes_pruned", res.ChangesPruned, "blobs_deleted", res.BlobsDeleted)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}
