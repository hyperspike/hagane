package telemetry

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Statement and code lookup metrics (docs/decisions/code-lookups.md,
// phase 0). Labels stay bounded: statements by sqlc name ("other" for any
// statement without one), lookups by a fixed operation and match tier.

// lookupOps and lookupTiers are the label values Lookup accepts; anything
// else is recorded as "other".
var (
	lookupOps   = map[string]bool{"find": true, "resolve": true, "source": true, "node_sources": true, "grep": true}
	lookupTiers = map[string]bool{"key": true, "exact": true, "prefix": true, "substring": true, "fuzzy": true,
		"none": true, "ambiguous": true, "section": true, "error": true}
)

type lookupMetrics struct {
	queryDuration *prometheus.HistogramVec
	queryRows     *prometheus.CounterVec
	queryErrors   *prometheus.CounterVec

	lookupDuration *prometheus.HistogramVec
	sourceBytes    *prometheus.CounterVec
	blobFetches    prometheus.Counter
	blobBytes      prometheus.Counter
}

func newLookupMetrics(register func(prometheus.Collector)) *lookupMetrics {
	fast := []float64{.0005, .001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5}
	l := &lookupMetrics{
		queryDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: ns, Name: "db_query_duration_seconds",
			Help: "Database statement latency by sqlc query name, including reading its rows.", Buckets: fast}, []string{"query"}),
		queryRows: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "db_query_rows_total",
			Help: "Rows returned or affected, by sqlc query name."}, []string{"query"}),
		queryErrors: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "db_query_errors_total",
			Help: "Failed statements by sqlc query name (no rows is not a failure)."}, []string{"query"}),
		lookupDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: ns, Name: "lookup_duration_seconds",
			Help: "Code graph lookups by operation (find, resolve, source, node_sources, grep) and the tier that matched " +
				"(key, exact, prefix, substring, fuzzy, section, none, ambiguous, error).", Buckets: fast}, []string{"op", "tier"}),
		sourceBytes: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "lookup_source_bytes_total",
			Help: "Stored source returned to callers, by operation."}, []string{"op"}),
		blobFetches: prometheus.NewCounter(prometheus.CounterOpts{Namespace: ns, Name: "lookup_blob_fetches_total",
			Help: "Stored source files read from the database to answer lookups."}),
		blobBytes: prometheus.NewCounter(prometheus.CounterOpts{Namespace: ns, Name: "lookup_blob_fetch_bytes_total",
			Help: "Bytes of stored source files read from the database; compare lookup_source_bytes_total."}),
	}
	for _, c := range []prometheus.Collector{l.queryDuration, l.queryRows, l.queryErrors,
		l.lookupDuration, l.sourceBytes, l.blobFetches, l.blobBytes} {
		register(c)
	}
	return l
}

// Statement records one database statement (PGXTracer).
func (m *Metrics) Statement(query string, d time.Duration, rows int64, failed bool) {
	l := m.lookups
	l.queryDuration.WithLabelValues(query).Observe(d.Seconds())
	if rows > 0 {
		l.queryRows.WithLabelValues(query).Add(float64(rows))
	}
	if failed {
		l.queryErrors.WithLabelValues(query).Inc()
	}
}

// Lookup records one code graph lookup (codegraph.LookupObserver).
func (m *Metrics) Lookup(op, tier string, d time.Duration) {
	if !lookupOps[op] {
		op = "other"
	}
	if !lookupTiers[tier] {
		tier = "other"
	}
	m.lookups.lookupDuration.WithLabelValues(op, tier).Observe(d.Seconds())
}

// SourceServed records stored source returned by a lookup
// (codegraph.LookupObserver).
func (m *Metrics) SourceServed(op string, bytes int) {
	if !lookupOps[op] {
		op = "other"
	}
	m.lookups.sourceBytes.WithLabelValues(op).Add(float64(bytes))
}

// BlobFetched records one stored file read from the database
// (codegraph.LookupObserver).
func (m *Metrics) BlobFetched(bytes int) {
	m.lookups.blobFetches.Inc()
	m.lookups.blobBytes.Add(float64(bytes))
}
