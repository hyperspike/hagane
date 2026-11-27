package server

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

const namespace = "shop"

var requests = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: namespace,
	Subsystem: "http",
	Name:      "requests_total",
	Help:      "Requests served.",
}, []string{"code"})

func newLatency() prometheus.Histogram {
	return prometheus.NewHistogram(prometheus.HistogramOpts{Name: "shop_request_seconds"})
}

var queueDesc = prometheus.NewDesc(prometheus.BuildFQName(namespace, "queue", "depth"), "Queue depth.", nil, nil)
