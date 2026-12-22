package telemetry

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/prometheus/client_golang/prometheus"
)

// TestPGXTracerStatementMetrics: with Metrics set, every statement is
// measured under its sqlc name, traced or not; statements without one, and
// their parameters, never become labels.
func TestPGXTracerStatementMetrics(t *testing.T) {
	m := New("test", "dev")
	tr := PGXTracer{Metrics: m}
	run := func(sql string, tag string, err error) {
		ctx := tr.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{SQL: sql, Args: []any{"secret-arg"}})
		tr.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{CommandTag: pgconn.NewCommandTag(tag), Err: err})
	}
	run("-- name: FindCodeNodes :many\nSELECT 1", "SELECT 3", nil)
	run("-- name: FindCodeNodes :many\nSELECT 1", "SELECT 2", nil)
	run("-- name: GetCodeBlob :one\nSELECT 1", "SELECT 0", pgx.ErrNoRows) // no rows is not a failure
	run("SELECT set_config('cb.principal', $1, true)", "SELECT 1", nil)
	run("-- name: GetCodeBlob :one\nSELECT 1", "", errors.New("boom"))

	got := gather(t, m.Registry)
	if c := got[`codeboard_db_query_duration_seconds{query="FindCodeNodes"}`]; c != 2 {
		t.Errorf("FindCodeNodes observations = %v, want 2", c)
	}
	if c := got[`codeboard_db_query_rows_total{query="FindCodeNodes"}`]; c != 5 {
		t.Errorf("FindCodeNodes rows = %v, want 5", c)
	}
	if c := got[`codeboard_db_query_duration_seconds{query="other"}`]; c != 1 {
		t.Errorf("statement without a sqlc name: %v observations under other", c)
	}
	if c := got[`codeboard_db_query_errors_total{query="GetCodeBlob"}`]; c != 1 {
		t.Errorf("GetCodeBlob errors = %v, want 1 (no rows does not count)", c)
	}
	for k := range got {
		if strings.Contains(k, "secret-arg") || strings.Contains(k, "set_config") {
			t.Errorf("a statement's text or parameter became a label: %s", k)
		}
	}
}

// TestLookupLabelsAreBounded: unknown operations and tiers are recorded as
// "other", so a caller cannot add label values.
func TestLookupLabelsAreBounded(t *testing.T) {
	m := New("test", "dev")
	m.Lookup("find", "prefix", 0)
	m.Lookup("find', 'x", "../../etc", 0)
	m.SourceServed("source", 120)
	m.SourceServed("whatever", 5)
	m.BlobFetched(4096)
	got := gather(t, m.Registry)
	for k, want := range map[string]float64{
		`codeboard_lookup_duration_seconds{op="find",tier="prefix"}`: 1,
		`codeboard_lookup_duration_seconds{op="other",tier="other"}`: 1,
		`codeboard_lookup_source_bytes_total{op="source"}`:           120,
		`codeboard_lookup_source_bytes_total{op="other"}`:            5,
		`codeboard_lookup_blob_fetch_bytes_total`:                    4096,
		`codeboard_lookup_blob_fetches_total`:                        1,
	} {
		if got[k] != want {
			t.Errorf("%s = %v, want %v", k, got[k], want)
		}
	}
}

// gather flattens a registry: histograms to their sample count, counters
// to their value, keyed name{label="value",...}.
func gather(t *testing.T, r *prometheus.Registry) map[string]float64 {
	t.Helper()
	mfs, err := r.Gather()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, mf := range mfs {
		for _, mt := range mf.GetMetric() {
			key := mf.GetName()
			if ls := mt.GetLabel(); len(ls) > 0 {
				parts := make([]string, len(ls))
				for i, l := range ls {
					parts[i] = l.GetName() + `="` + l.GetValue() + `"`
				}
				key += "{" + strings.Join(parts, ",") + "}"
			}
			switch {
			case mt.GetHistogram() != nil:
				out[key] = float64(mt.GetHistogram().GetSampleCount())
			case mt.GetCounter() != nil:
				out[key] = mt.GetCounter().GetValue()
			case mt.GetGauge() != nil:
				out[key] = mt.GetGauge().GetValue()
			}
		}
	}
	return out
}
