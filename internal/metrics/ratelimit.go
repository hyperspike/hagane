package metrics

import "github.com/prometheus/client_golang/prometheus"

var (
	rateLimited = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "rate_limited_total",
		Help: "Requests refused (429) for their caller's rate limit, by class (user, session, bot, agent, anonymous)."}, []string{"class"})
	cacheErrors = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "cache_errors_total",
		Help: "Failed Valkey calls, by what made them; rate limits fall back to this process's own buckets."}, []string{"use"})
)

func init() { Registry.MustRegister(rateLimited, cacheErrors) }

// RateLimited counts a request refused for class's limit.
func RateLimited(class string) { rateLimited.WithLabelValues(class).Inc() }

// CacheError counts a failed Valkey call made for use.
func CacheError(use string) { cacheErrors.WithLabelValues(use).Inc() }
