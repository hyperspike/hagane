package codegraph

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// reportBatch is the most reports the graph worker stores per pass.
const reportBatch = 10

// refreshReports stores the report of each graph whose stored report is
// missing or stale (migration 00039) and whose analytics are current: after
// the pass's analytics refresh and similarity edges, so it describes both.
// A graph whose report fails to build is skipped for RetryMax; the others
// are still stored.
func (m *Maintainer) refreshReports(ctx context.Context, res *PassResult) error {
	now := time.Now()
	skip := []uuid.UUID{}
	for id, at := range m.reportFailed {
		if now.Before(at) {
			skip = append(skip, id)
		} else {
			delete(m.reportFailed, id)
		}
	}
	ids, err := db.New(m.pool).StaleCodeGraphReports(ctx, db.StaleCodeGraphReportsParams{
		Skip: skip, Format: reportFormat, MaxRows: reportBatch})
	if err != nil {
		return fmt.Errorf("find graphs due a report: %w", err)
	}
	for _, id := range ids {
		if err := storeReport(ctx, m.pool, id); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			m.reportFailed[id] = now.Add(RetryMax)
			res.ReportFailures = append(res.ReportFailures, GraphFailure{Graph: id, Err: err, RetryIn: RetryMax})
			continue
		}
		res.Reports++
	}
	return nil
}

// storeReport builds and stores one graph's report. It reads the graph's
// state and its nodes and edges in one repeatable-read snapshot, so the
// stored state_version and similarity_at are what the report was built
// from; an ingest committed meanwhile makes it stale, and it is rebuilt
// once that ingest's analytics are done. It takes no lock, so it never
// holds up an ingest.
func storeReport(ctx context.Context, pool *pgxpool.Pool, graph uuid.UUID) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	st, err := q.CodeGraphReportState(ctx, graph)
	if err != nil {
		return fmt.Errorf("read graph %s: %w", graph, err)
	}
	if st.AnalyticsDue || !st.HasHead {
		return nil
	}
	r, err := buildReport(ctx, q, graph)
	if err != nil {
		return fmt.Errorf("build report of graph %s: %w", graph, err)
	}
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := q.UpsertCodeGraphReport(ctx, db.UpsertCodeGraphReportParams{GraphID: graph, Format: reportFormat,
		StateVersion: st.StateVersion, SimilarityAt: st.SimilarityAt, Report: body}); err != nil {
		return fmt.Errorf("store report of graph %s: %w", graph, err)
	}
	return tx.Commit(ctx)
}
