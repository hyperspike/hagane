package metrics

import (
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

var (
	maintenanceMode = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: "maintenance_mode",
		Help: "The process's maintenance mode (docs/design/maintenance-and-upgrades.md): 0 off, 1 draining, 2 read-only."})
	maintenanceUntil = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: "maintenance_until_timestamp_seconds",
		Help: "When the operator said writes would be back; 0 when not in maintenance or not said."})
)

// modeNow is the mode as last recorded, for /readyz?write=1.
var modeNow atomic.Int64

func init() { Registry.MustRegister(maintenanceMode, maintenanceUntil) }

// Maintenance records the mode in force: 0 off, 1 draining, 2 read-only.
func Maintenance(mode int, until time.Time) {
	maintenanceMode.Set(float64(mode))
	modeNow.Store(int64(mode))
	if until.IsZero() || mode == 0 {
		maintenanceUntil.Set(0)
		return
	}
	maintenanceUntil.Set(float64(until.Unix()))
}
