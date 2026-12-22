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

// Metrics holds metrics in fields, as most servers do: the fields define
// them, not the constructor.
type Metrics struct {
	orders   *prometheus.CounterVec
	inflight prometheus.Gauge
}

func NewMetrics() *Metrics {
	m := &Metrics{orders: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "shop_orders_total"}, []string{"code"})}
	m.inflight = prometheus.NewGauge(prometheus.GaugeOpts{Name: "shop_inflight_requests"})
	return m
}

// Order records an order.
func (m *Metrics) Order() { m.orders.WithLabelValues("ok").Inc() }
