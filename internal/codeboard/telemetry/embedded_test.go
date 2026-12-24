package telemetry

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

// Embedded, the registry has no Go, process or readiness metrics (the host
// process has its own), and build_info names each part that runs.
func TestNewEmbedded(t *testing.T) {
	m := NewEmbedded("v1")
	m.Running("graph")
	m.Running("worker")
	mfs, err := m.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		switch n := mf.GetName(); n {
		case "go_goroutines", "process_cpu_seconds_total", ns + "_ready":
			t.Errorf("%s is the host's", n)
		}
	}
	if got := testutil.ToFloat64(m.parts.WithLabelValues("graph")); got != 1 {
		t.Errorf("build_info{component=graph} = %v", got)
	}
	m.SetReady(true) // unregistered: harmless
	if n := testutil.CollectAndCount(m.parts); n != 2 {
		t.Errorf("%d components, want 2", n)
	}
}
