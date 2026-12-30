package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

var (
	licenceEnds = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: "licence_ends_timestamp_seconds",
		Help: "When the licence's current period ends (docs/design/shipping.md, decision 13): the trial's end, the licence's expiry, or its grace's end. 0 once the cell is read-only for its licence."})
	licenceState = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "licence_state",
		Help: "1 for the licence's state (off, trial, valid, expiring, grace, expired), 0 for the others. off: the cell doesn't enforce licences."}, []string{"state"})
	licenceSeats = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: "licence_seats",
		Help: "The licence's seats; 0 for no limit (a trial with no licence ever)."})
	licenceSeatsUsed = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: "licence_seats_used",
		Help: "Active people: users not deleted or deactivated. Bots and agents take no seat."})
)

func init() {
	Registry.MustRegister(licenceEnds, licenceState, licenceSeats, licenceSeatsUsed)
}

// Licence sets the licence gauges.
func Licence(state string, ends time.Time, seats, used int) {
	for _, s := range []string{"off", "trial", "valid", "expiring", "grace", "expired"} {
		v := 0.0
		if s == state {
			v = 1
		}
		licenceState.WithLabelValues(s).Set(v)
	}
	if ends.IsZero() {
		licenceEnds.Set(0)
	} else {
		licenceEnds.Set(float64(ends.Unix()))
	}
	licenceSeats.Set(float64(seats))
	licenceSeatsUsed.Set(float64(used))
}
