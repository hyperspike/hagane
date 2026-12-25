package metrics

import "github.com/prometheus/client_golang/prometheus"

var (
	cacheRequests = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "cache_requests_total",
		Help: "Reads through the results cache, by kind and result: hit, miss, error (Valkey failed: computed), down (Valkey skipped after a failure: computed), or skipped (computed and not stored: too large or not encodable)."},
		[]string{"kind", "result"})
	cacheStored = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "cache_stored_bytes_total",
		Help: "Encoded bytes written to the results cache, by kind."}, []string{"kind"})
)

func init() { Registry.MustRegister(cacheRequests, cacheStored) }

// CacheRequest counts a read of kind through the results cache.
func CacheRequest(kind, result string) { cacheRequests.WithLabelValues(kind, result).Inc() }

// CacheStored counts n bytes of kind written to the results cache.
func CacheStored(kind string, n int) { cacheStored.WithLabelValues(kind).Add(float64(n)) }
