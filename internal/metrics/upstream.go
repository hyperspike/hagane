package metrics

import "github.com/prometheus/client_golang/prometheus"

var (
	upstreamRequests = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "upstream_requests_total",
		Help: "Requests to package upstreams (the dependency proxy's), by format, kind (manifest, manifest_head, blob, blob_head, token) and result: ok, not_found, refused (egress or redirect rules), error, or digest (bytes that didn't match)."},
		[]string{"format", "kind", "result"})
	proxyCache = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "proxy_cache_total",
		Help: "Pulls through the dependency proxy, by format, kind (manifest, blob) and result: hit, miss (fetched and cached), stale (served from the cache because the upstream failed), or passthrough (fetched, not cached: over quota or in the collection window)."},
		[]string{"format", "kind", "result"})
)

func init() { Registry.MustRegister(upstreamRequests, proxyCache) }

// UpstreamRequest counts a request to a package upstream.
func UpstreamRequest(format, kind, result string) {
	upstreamRequests.WithLabelValues(format, kind, result).Inc()
}

// ProxyCache counts a pull through the dependency proxy.
func ProxyCache(format, kind, result string) { proxyCache.WithLabelValues(format, kind, result).Inc() }
