package codegraph

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Maintainer keeps code graphs fast to traverse after ingests. It runs as
// the codeboard_graph role (migration 00012) and, on each pass:
//
//  1. claims graphs marked analytics_due by an ingest and recomputes their
//     node degrees and communities (communities.go), then clears the mark.
//     Each graph is refreshed under its own savepoint: a graph that fails
//     keeps its mark and is retried after a backoff, and the other graphs
//     of the batch are still refreshed;
//  2. runs pgGraph's graph.maintenance(), which folds pending changes into
//     the traversal base. Until it does, every traversal replays the
//     overlay (seconds per query after a large ingest instead of
//     milliseconds; see docs/decisions/code-graph-schema.md);
//  3. stores the report of each graph whose analytics are current and whose
//     stored report is missing or stale (report_store.go);
//  4. prunes pgGraph's sync log and old projection generations (maintain).
//
// Maintenance is retried on every pass until it succeeds, including once at
// startup, so a crash between steps 1 and 2 is recovered.
type Maintainer struct {
	pool *pgxpool.Pool
	// Batch is the most graphs claimed per pass (default 50).
	Batch  int
	Logger *slog.Logger
	// Observe, when set, runs each of Run's passes (pass), to time, count
	// or trace it; hagane serve sets it.
	Observe func(ctx context.Context, pass func(context.Context) error) error
	// Similarity, when set, keeps semantically_similar_to edges current
	// with the graphs' symbol embeddings (similar.go).
	Similarity *Similarity
	// MaintainAfter and MaintainRows gate graph.maintenance(), which
	// rebuilds the whole projection, every repository's, however small the
	// change: 15 s of CPU for 272,000 nodes and 930,000 edges on the LAN
	// server. Pending changes are folded when the oldest is MaintainAfter
	// old, when MaintainRows sync log rows are unfolded, or when pgGraph
	// recommends it; until then traversals replay them (apply_pending_sync),
	// so they are never stale. Zero for both maintains on every pass with
	// changes.
	MaintainAfter time.Duration
	MaintainRows  int64

	pending bool
	// pendingSince is when changes became pending after the last
	// maintenance (zero when none are).
	pendingSince time.Time
	// prunePending means a maintenance has not been followed by a prune.
	prunePending bool
	// conn is the connection maintenance and pruning run on, and
	// connMaintained whether maintenance has run on it (maintain says why).
	conn           *pgx.Conn
	connMaintained bool
	// deferredSince is when maintenance was first deferred since it last
	// succeeded (zero when it is not deferred).
	deferredSince time.Time
	lastPass      atomic.Int64 // unix nanoseconds of the last completed pass
	lastPrune     time.Time
	// failed holds the graphs whose last refresh failed, with when they
	// may be claimed again.
	failed map[uuid.UUID]backoff
	// reportFailed holds the graphs whose last report build failed, with
	// when it is tried again.
	reportFailed map[uuid.UUID]time.Time
}

// backoff is when a failed graph is next claimed, and the wait that led
// there (doubled on each further failure).
type backoff struct {
	at   time.Time
	wait time.Duration
}

// Retry waits for a graph whose analytics refresh failed: the first retry
// comes after RetryMin, and each further failure doubles the wait up to
// RetryMax.
var (
	RetryMin = 30 * time.Second
	RetryMax = 15 * time.Minute
)

// Change log pruning (migration 00021): hourly, in batches.
const (
	pruneEvery   = time.Hour
	pruneBatch   = 10000
	pruneBatches = 10
)

// NewMaintainer returns a maintainer on a codeboard_graph pool.
func NewMaintainer(pool *pgxpool.Pool) *Maintainer {
	return &Maintainer{pool: pool, Batch: 50, pending: true, failed: map[uuid.UUID]backoff{},
		reportFailed: map[uuid.UUID]time.Time{}}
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
	// DeferredFor is how long maintenance has been deferred without a
	// success, when Deferred.
	DeferredFor time.Duration
	// Held means changes are pending but below MaintainAfter and
	// MaintainRows, so maintenance waits; PendingSyncRows is the sync log
	// backlog since the last maintenance, when it was read.
	Held            bool
	PendingSyncRows int64
	// ReferenceMaintained, ReferenceDeferred and ReferenceHeld are the same
	// for the reference graph, the dependency tier (maintainReference);
	// ReferencePendingRows is its backlog.
	ReferenceMaintained  bool
	ReferenceDeferred    bool
	ReferenceHeld        bool
	ReferencePendingRows int64
	// SyncLogFloor is the graph._sync_log id pruned through after
	// maintenance (0 when pgGraph found no safe floor).
	SyncLogFloor int64
	// GenerationFilesDeleted and GenerationBytesDeleted count the obsolete
	// projection generation files graph.projection_gc() removed.
	GenerationFilesDeleted int32
	GenerationBytesDeleted int64
	// ThroughEdges counts the calls edges written through dependencies'
	// callbacks (through.go).
	ThroughEdges int64
	// Similarity reports the similarity pass, when configured.
	Similarity SimilarityResult
	// ChangesPruned counts change log rows past retention removed.
	ChangesPruned int64
	// BlobsDeleted counts stored source files no graph referenced.
	BlobsDeleted int64
	// Failed lists the graphs whose analytics refresh failed. They stay due
	// and are claimed again after RetryIn.
	Failed []GraphFailure
	// Reports counts the graph reports stored; ReportFailures lists the
	// graphs whose report failed to build, tried again after RetryIn.
	Reports        int
	ReportFailures []GraphFailure
}

// GraphFailure is one graph whose analytics refresh failed in a pass.
type GraphFailure struct {
	Graph   uuid.UUID
	Err     error
	RetryIn time.Duration
}

// DeferredWarnAfter is how long maintenance may stay deferred by writers
// before each pass logs a warning.
var DeferredWarnAfter = 10 * time.Minute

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
	m.recordOutcomes(ids, res.Failed, time.Now())
	res.Graphs = len(ids)
	if len(ids) > 0 {
		m.markPending()
	}
	if m.Similarity != nil {
		if res.Similarity, err = m.refreshSimilarity(ctx); err != nil {
			return res, err
		}
		if res.Similarity.Added+res.Similarity.Removed > 0 {
			m.markPending()
		}
	}
	if err := m.refreshReports(ctx, &res); err != nil {
		return res, err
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
	if err := m.maintain(ctx, &res); err != nil {
		return res, err
	}
	if err := m.maintainReference(ctx, &res); err != nil {
		return res, err
	}
	m.lastPass.Store(time.Now().UnixNano())
	return res, nil
}

// refresh recomputes analytics for a batch of claimed graphs in one
// transaction and returns the graphs it refreshed; the ones that failed are
// in res.Failed. Community detection runs while the claim holds each graph's
// row, so an ingest of the same graph waits for it (about 2 s for a graph of
// 200,000 nodes and 800,000 edges, and about 4 s more for its layout).
//
// Each graph is refreshed under a savepoint. A failure in one graph (a bad
// row, a schema the binary does not expect) rolls back that graph only: it
// keeps analytics_due, and the rest of the batch is still refreshed and
// cleared. Errors that leave the transaction unusable fail the pass.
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
	claimed, err := db.New(tx).ClaimDueCodeGraphs(ctx, db.ClaimDueCodeGraphsParams{
		Batch: int32(batch), Skip: m.backingOff(time.Now())})
	if err != nil || len(claimed) == 0 {
		return nil, err
	}
	var total graphRefresh
	for _, id := range claimed {
		r, graphErr, err := refreshGraph(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		if graphErr != nil {
			res.Failed = append(res.Failed, GraphFailure{Graph: id, Err: graphErr})
			continue
		}
		ids = append(ids, id)
		total.add(r)
	}
	if len(ids) > 0 {
		if err := db.New(tx).ClearCodeGraphsDue(ctx, ids); err != nil {
			return nil, err
		}
		// Their stored reports describe the analytics just replaced;
		// refreshReports stores new ones later in the pass.
		if err := db.New(tx).DeleteCodeGraphReports(ctx, ids); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	res.NodesUpdate, res.CommunityUpdates, res.HubScoreUpdates, res.LayoutUpdates = total.degrees, total.communities, total.hubScores, total.layout
	res.ThroughEdges = total.through
	return ids, nil
}

// graphRefresh counts the rows one graph's refresh changed.
type graphRefresh struct{ degrees, communities, layout, hubScores, through int64 }

func (r *graphRefresh) add(o graphRefresh) {
	r.through += o.through
	r.degrees += o.degrees
	r.communities += o.communities
	r.layout += o.layout
	r.hubScores += o.hubScores
}

// refreshGraph recomputes one graph's analytics under a savepoint of tx.
// graphErr is a failure of this graph, already rolled back to the
// savepoint; err means the transaction can no longer be used (the
// savepoint could not be taken or rolled back, or ctx ended).
func refreshGraph(ctx context.Context, tx pgx.Tx, id uuid.UUID) (r graphRefresh, graphErr, err error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return r, nil, fmt.Errorf("savepoint for graph %s: %w", id, err)
	}
	graphErr = func() error {
		q := db.New(sp)
		var err error
		// First, so degrees, communities and hub scores count them.
		if r.through, err = refreshThrough(ctx, q, id); err != nil {
			return fmt.Errorf("refresh through edges of graph %s: %w", id, err)
		}
		if r.degrees, err = q.RefreshCodeNodeDegrees(ctx, id); err != nil {
			return fmt.Errorf("refresh degrees of graph %s: %w", id, err)
		}
		var st structure
		if r.communities, st, err = refreshCommunities(ctx, q, id); err != nil {
			return fmt.Errorf("refresh communities of graph %s: %w", id, err)
		}
		if r.layout, err = refreshLayout(ctx, q, id, st); err != nil {
			return fmt.Errorf("refresh layout of graph %s: %w", id, err)
		}
		if r.hubScores, err = refreshHubScores(ctx, q, id); err != nil {
			return fmt.Errorf("refresh hub scores of graph %s: %w", id, err)
		}
		return nil
	}()
	if graphErr == nil {
		if err := sp.Commit(ctx); err != nil {
			return r, nil, fmt.Errorf("release savepoint for graph %s: %w", id, err)
		}
		return r, nil, nil
	}
	if ctx.Err() != nil {
		return r, nil, graphErr
	}
	if err := sp.Rollback(ctx); err != nil {
		return r, nil, errors.Join(graphErr, fmt.Errorf("roll back graph %s: %w", id, err))
	}
	return graphRefresh{}, graphErr, nil
}

// backingOff lists the failed graphs not yet due for another attempt.
func (m *Maintainer) backingOff(now time.Time) []uuid.UUID {
	skip := []uuid.UUID{}
	for id, b := range m.failed {
		switch {
		case now.Before(b.at):
			skip = append(skip, id)
		case now.Sub(b.at) > RetryMax:
			// Eligible for long without being claimed again: the graph was
			// deleted, so forget it.
			delete(m.failed, id)
		}
	}
	return skip
}

// recordOutcomes clears the backoff of refreshed graphs and extends it for
// failed ones, filling in each failure's RetryIn.
func (m *Maintainer) recordOutcomes(refreshed []uuid.UUID, failed []GraphFailure, now time.Time) {
	if m.failed == nil {
		m.failed = map[uuid.UUID]backoff{}
	}
	for _, id := range refreshed {
		delete(m.failed, id)
	}
	for i := range failed {
		wait := RetryMin
		if prev, ok := m.failed[failed[i].Graph]; ok {
			wait = min(prev.wait*2, RetryMax)
		}
		m.failed[failed[i].Graph] = backoff{at: now.Add(wait), wait: wait}
		failed[i].RetryIn = wait
	}
}

// maintain runs graph.maintenance() when changes are pending, and prunes
// what maintenance made obsolete: graph._sync_log rows every reader has
// replayed, and old projection generations.
//
// pgGraph prunes only on positive evidence: the lowest applied_sync_id
// among unexpired backend heartbeats in graph._sync_watermarks. Backends
// record one only from graph.status() or graph.sync_health(), which
// Codeboard's readers never call, so maintenance alone found no heartbeat
// and the log only grew (24 million rows, 18 GB, in a day on the LAN
// server). So maintenance runs on a connection the Maintainer keeps, whose
// backend maintenance leaves at the head of the log; sync_health() there
// records that position, and projection_gc() prunes through it. A reader
// that replayed less still holds the floor down while its heartbeat lives;
// one whose heartbeat expired reloads the generation maintenance published,
// which starts at the floor, before it replays again.
//
// pgGraph also keeps the log until the cluster's oldest transaction is
// newer than the generation's publication (generation_visibility), so a
// prune that finds no floor is retried on the next pass. A connection whose
// backend has not run maintenance never heartbeats: its applied_sync_id is
// 0, which would block every prune for the heartbeat's five minutes.
func (m *Maintainer) maintain(ctx context.Context, res *PassResult) error {
	if !m.pending && !m.prunePending {
		return nil
	}
	conn, err := m.maintConn(ctx)
	if err != nil {
		return fmt.Errorf("graph maintenance: %w", err)
	}
	if m.pending && m.connMaintained && (m.MaintainAfter > 0 || m.MaintainRows > 0) {
		// This backend's engine sits where the last maintenance left it, so
		// its pending rows are the backlog since then. (A connection that
		// has not maintained is never asked: it would report everything,
		// and its heartbeat at 0 would block pruning; it maintains first.)
		var recommended bool
		if err := conn.QueryRow(ctx, "SELECT pending_sync_rows, maintenance_recommended FROM graph.sync_health()").
			Scan(&res.PendingSyncRows, &recommended); err != nil {
			m.dropConn()
			return fmt.Errorf("read graph sync backlog: %w", err)
		}
		due := recommended || (m.MaintainRows > 0 && res.PendingSyncRows >= m.MaintainRows) ||
			(m.MaintainAfter > 0 && time.Since(m.pendingSince) >= m.MaintainAfter)
		res.Held = !due
	}
	if m.pending && !res.Held {
		_, err = conn.Exec(ctx, "SELECT * FROM graph.maintenance()")
		var pgErr *pgconn.PgError
		switch {
		case errors.As(err, &pgErr) && pgErr.Code == "55P03":
			// pgGraph locks the registered tables NOWAIT: any open write
			// transaction defers it.
			res.Deferred = true
			if m.deferredSince.IsZero() {
				m.deferredSince = time.Now()
			}
			res.DeferredFor = time.Since(m.deferredSince)
			return nil
		case err != nil:
			m.dropConn()
			return fmt.Errorf("graph maintenance: %w", err)
		}
		m.pending, res.Maintained, m.deferredSince, m.pendingSince = false, true, time.Time{}, time.Time{}
		m.connMaintained, m.prunePending = true, true
		// Record how far the projection now reaches, which reads use to
		// say whether a graph changed since (cb_graph_stale, migration
		// 00053). Maintenance leaves this backend at the head of what it
		// folded.
		if _, err := conn.Exec(ctx, recordWatermarkSQL, "default"); err != nil {
			m.dropConn()
			return fmt.Errorf("record graph projection watermark: %w", err)
		}
	}
	if !m.connMaintained {
		return nil // a new connection; the next maintenance prunes
	}
	if !m.prunePending {
		return nil // pruned since the last maintenance: nothing more to free
	}
	var floor *int64
	if err := conn.QueryRow(ctx, "SELECT sync_log_retention_floor FROM graph.sync_health()").Scan(&floor); err != nil {
		m.dropConn()
		return fmt.Errorf("record graph sync watermark: %w", err)
	}
	if floor == nil {
		return nil // retried on the next pass
	}
	if err := conn.QueryRow(ctx, "SELECT deleted_files, deleted_bytes FROM graph.projection_gc()").
		Scan(&res.GenerationFilesDeleted, &res.GenerationBytesDeleted); err != nil {
		m.dropConn()
		return fmt.Errorf("prune graph sync log and generations: %w", err)
	}
	res.SyncLogFloor, m.prunePending = *floor, false
	return nil
}

// recordWatermarkSQL records how far graph $1's projection now reaches in
// the sync log, which reads use to say whether a graph changed since
// (cb_graph_stale, migrations 00053 and 00056). Maintenance leaves the
// backend at the head of what it folded, for the graph it selected.
const recordWatermarkSQL = `UPDATE code_graph_projections
SET sync_watermark = (SELECT applied_sync_id FROM graph.sync_health()), maintained_at = now()
WHERE graph_name = $1`

// referencePendingSQL counts the sync log rows the reference graph's
// projection has not folded, and when the oldest was written.
const referencePendingSQL = `SELECT count(*), min(l.created_at) FROM graph._sync_log l
WHERE l.id > (SELECT p.sync_watermark FROM code_graph_projections p WHERE p.graph_name = 'reference')
  AND l.table_name IN ('public.code_nodes_reference', 'public.code_edges_reference')`

// maintainReference maintains the reference graph, the dependency tier's
// projection (migration 00056), when the tier changed since it was built:
// under the same MaintainAfter and MaintainRows as the default graph, on
// the Maintainer's connection, which it selects back to the default graph
// after. Only the reference worker changes the tier, so this is rare, and
// it costs a minute on the LAN stack's tier (954,000 nodes), which the
// default graph no longer pays for every change.
func (m *Maintainer) maintainReference(ctx context.Context, res *PassResult) error {
	conn, err := m.maintConn(ctx)
	if err != nil {
		return fmt.Errorf("reference graph maintenance: %w", err)
	}
	var oldest *time.Time
	if err := conn.QueryRow(ctx, referencePendingSQL).Scan(&res.ReferencePendingRows, &oldest); err != nil {
		m.dropConn()
		return fmt.Errorf("read reference graph backlog: %w", err)
	}
	if res.ReferencePendingRows == 0 {
		return nil
	}
	gated := m.MaintainAfter > 0 || m.MaintainRows > 0
	due := !gated || (m.MaintainRows > 0 && res.ReferencePendingRows >= m.MaintainRows) ||
		(m.MaintainAfter > 0 && oldest != nil && time.Since(*oldest) >= m.MaintainAfter)
	if !due {
		res.ReferenceHeld = true
		return nil
	}
	// graph.maintenance() maintains the selected graph. (maintenance_graph
	// would select it too, but also writes pgGraph's catalog, which the
	// graph role may not.)
	if _, err := conn.Exec(ctx, "SELECT graph.select_graph('reference')"); err != nil {
		m.dropConn()
		return fmt.Errorf("select the reference graph: %w", err)
	}
	_, err = conn.Exec(ctx, "SELECT * FROM graph.maintenance()")
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &pgErr) && pgErr.Code == "55P03":
		res.ReferenceDeferred = true
	case err != nil:
		m.dropConn()
		return fmt.Errorf("reference graph maintenance: %w", err)
	default:
		if _, err := conn.Exec(ctx, recordWatermarkSQL, "reference"); err != nil {
			m.dropConn()
			return fmt.Errorf("record reference graph watermark: %w", err)
		}
		res.ReferenceMaintained, m.prunePending = true, true
	}
	// The default graph's maintenance and its watermark use this
	// connection's selected graph.
	if _, err := conn.Exec(ctx, "SELECT graph.select_graph('default')"); err != nil {
		m.dropConn()
		return fmt.Errorf("select the default graph: %w", err)
	}
	return nil
}

// markPending records that the graphs changed since the last maintenance.
func (m *Maintainer) markPending() {
	if !m.pending || m.pendingSince.IsZero() {
		m.pendingSince = time.Now()
	}
	m.pending = true
}

// maintConn returns the Maintainer's own connection, taking one from the
// pool for good when it has none.
func (m *Maintainer) maintConn(ctx context.Context) (*pgx.Conn, error) {
	if m.conn != nil && !m.conn.IsClosed() {
		return m.conn, nil
	}
	pc, err := m.pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	m.conn, m.connMaintained = pc.Hijack(), false
	return m.conn, nil
}

func (m *Maintainer) dropConn() {
	if m.conn != nil {
		_ = m.conn.Close(context.Background())
	}
	m.conn, m.connMaintained = nil, false
}

// Close closes the Maintainer's own connection. Run closes it on return.
func (m *Maintainer) Close() { m.dropConn() }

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
	defer m.Close()
	for {
		var res PassResult
		pass := func(ctx context.Context) (err error) { res, err = m.RunOnce(ctx); return err }
		var err error
		if m.Observe != nil {
			err = m.Observe(ctx, pass)
		} else {
			err = pass(ctx)
		}
		if ctx.Err() != nil {
			return nil
		}
		if err == nil {
			for _, f := range res.Failed {
				logger.Error("graph analytics refresh", "graph", f.Graph, "err", f.Err, "retry_in", f.RetryIn.String())
			}
			for _, f := range res.ReportFailures {
				logger.Error("graph report", "graph", f.Graph, "err", f.Err, "retry_in", f.RetryIn.String())
			}
		}
		switch {
		case err != nil:
			logger.Error("graph maintenance pass", "err", err)
		case res.Graphs > 0 || res.Maintained || res.Deferred || res.Similarity.Graphs > 0 || res.ChangesPruned > 0 ||
			res.BlobsDeleted > 0 || res.Reports > 0 || res.ReferenceMaintained || res.ReferenceDeferred:
			logger.Info("graph maintenance pass", "graphs", res.Graphs, "nodes_updated", res.NodesUpdate,
				"community_updates", res.CommunityUpdates, "hub_score_updates", res.HubScoreUpdates,
				"layout_updates", res.LayoutUpdates, "maintained", res.Maintained, "deferred", res.Deferred,
				"similarity_graphs", res.Similarity.Graphs, "similarity_added", res.Similarity.Added,
				"similarity_removed", res.Similarity.Removed, "changes_pruned", res.ChangesPruned, "blobs_deleted", res.BlobsDeleted,
				"reports", res.Reports,
				"held", res.Held, "pending_sync_rows", res.PendingSyncRows,
				"reference_maintained", res.ReferenceMaintained, "reference_deferred", res.ReferenceDeferred,
				"reference_held", res.ReferenceHeld, "reference_pending_rows", res.ReferencePendingRows,
				"sync_log_floor", res.SyncLogFloor, "generation_files_deleted", res.GenerationFilesDeleted,
				"generation_bytes_deleted", res.GenerationBytesDeleted)
		}
		// Until maintenance runs, graph._sync_log only grows (by gigabytes a
		// day under steady ingests) and traversals replay the whole backlog.
		if err == nil && res.Deferred && res.DeferredFor >= DeferredWarnAfter {
			logger.Warn("graph maintenance starved by writers", "deferred_for", res.DeferredFor.Round(time.Second).String())
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}
