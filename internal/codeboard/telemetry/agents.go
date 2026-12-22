package telemetry

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Agent retirement review metrics (docs/decisions/client-identity.md,
// "Retirement"). The 90-day period is a starting value: these show how
// long agents really sit idle before coming back, how often a retired
// agent's worktree returns as a new agent, and how much work waits on idle
// agents, so the period can be moved with data.

const day = 24 * 60 * 60

var idleBuckets = []float64{3600, day, 3 * day, 7 * day, 14 * day, 30 * day, 60 * day, 90 * day, 180 * day}

type agentMetrics struct {
	reattachIdle    prometheus.Histogram
	replacedRetired prometheus.Histogram
	sessionsEnded   prometheus.Counter
	retired         *prometheus.CounterVec
	live            prometheus.Gauge
	idle            *prometheus.GaugeVec
	waiting         *prometheus.GaugeVec
}

func newAgentMetrics(f func(prometheus.Collector)) *agentMetrics {
	m := &agentMetrics{
		reattachIdle: prometheus.NewHistogram(prometheus.HistogramOpts{Namespace: ns, Name: "agent_reattach_idle_seconds",
			Help: "How long an agent had been idle when a client re-attached to it.", Buckets: idleBuckets}),
		replacedRetired: prometheus.NewHistogram(prometheus.HistogramOpts{Namespace: ns, Name: "agent_replaced_retired_seconds",
			Help: "Time since retirement when a new agent took the name of the same person's retired agent.", Buckets: idleBuckets}),
		sessionsEnded: prometheus.NewCounter(prometheus.CounterOpts{Namespace: ns, Name: "agent_sessions_lapsed_total",
			Help: "Sessions the sweep ended because their client stopped without ending them."}),
		retired: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "agents_retired_total",
			Help: "Agents retired by the sweep, by reason (idle, ephemeral)."}, []string{"reason"}),
		live: prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: "agents_live",
			Help: "Agents that are not retired, across all tenants (at the last sweep)."}),
		idle: prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "agents_idle",
			Help: "Live agents idle for longer than the period (7d, 30d, 60d)."}, []string{"over"}),
		waiting: prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "agent_signals_waiting",
			Help: "Unacknowledged signal deliveries to live agents idle for longer than the period (7d, 30d, 60d)."}, []string{"over"}),
	}
	for _, c := range []prometheus.Collector{m.reattachIdle, m.replacedRetired, m.sessionsEnded, m.retired, m.live, m.idle, m.waiting} {
		f(c)
	}
	return m
}

// AgentReattached records a re-attachment after idle.
func (m *Metrics) AgentReattached(idle time.Duration) { m.agents.reattachIdle.Observe(idle.Seconds()) }

// AgentReplacedRetired records a new agent taking a retired agent's name.
func (m *Metrics) AgentReplacedRetired(since time.Duration) {
	m.agents.replacedRetired.Observe(since.Seconds())
}

// AgentSweepCounts records one sweep: what it changed, then the totals.
// idle and waiting are for 7, 30 and 60 days.
func (m *Metrics) AgentSweepCounts(sessionsEnded, ephemeralRetired, idleRetired, live int64, idle, waiting [3]int64) {
	m.agents.sessionsEnded.Add(float64(sessionsEnded))
	m.agents.retired.WithLabelValues("ephemeral").Add(float64(ephemeralRetired))
	m.agents.retired.WithLabelValues("idle").Add(float64(idleRetired))
	m.agents.live.Set(float64(live))
	for i, over := range []string{"7d", "30d", "60d"} {
		m.agents.idle.WithLabelValues(over).Set(float64(idle[i]))
		m.agents.waiting.WithLabelValues(over).Set(float64(waiting[i]))
	}
}
