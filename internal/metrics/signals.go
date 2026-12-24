package metrics

import "github.com/prometheus/client_golang/prometheus"

var (
	signalsWritten = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "signals_written_total",
		Help: "Security signals written to the signals database, by class."}, []string{"class"})
	signalsDropped = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "signals_dropped_total",
		Help: "Security signals lost: the writer's queue was full or a batch failed to write, by class."}, []string{"class"})
	signalsEnabled = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: "signals_enabled",
		Help: "1 when this process records security signals; 0 when it has no signals database."})
)

func init() { Registry.MustRegister(signalsWritten, signalsDropped, signalsEnabled) }

// SignalsWritten counts n signals of class written.
func SignalsWritten(class string, n int) { signalsWritten.WithLabelValues(class).Add(float64(n)) }

// SignalsDropped counts n signals of class lost.
func SignalsDropped(class string, n int) { signalsDropped.WithLabelValues(class).Add(float64(n)) }

// SignalsEnabled says whether this process records signals.
func SignalsEnabled(on bool) {
	if on {
		signalsEnabled.Set(1)
	} else {
		signalsEnabled.Set(0)
	}
}
