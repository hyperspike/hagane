package metrics

import (
	"slices"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// What the health page (getEnterpriseHealth) reads of this process: the
// same counters /metrics serves, and the errors behind them.

// ErrorRecord is one failure: a worker's pass, or a request's internal
// error.
type ErrorRecord struct {
	At      time.Time
	Worker  string // "" for a request's
	Message string
	Err     string
}

// recentErrors is how many failures the process keeps.
const recentErrors = 50

var errs struct {
	mu   sync.Mutex
	ring [recentErrors]ErrorRecord
	next int
	n    int
	last map[string]ErrorRecord // each worker's latest
}

// RecordError keeps a failure for the health page: worker's (or "" for a
// request's), with what it was doing and the error.
func RecordError(worker, msg string, err error) {
	r := ErrorRecord{At: time.Now().UTC(), Worker: worker, Message: msg}
	if err != nil {
		r.Err = err.Error()
	}
	errs.mu.Lock()
	defer errs.mu.Unlock()
	errs.ring[errs.next] = r
	errs.next = (errs.next + 1) % recentErrors
	errs.n = min(errs.n+1, recentErrors)
	if worker != "" {
		if errs.last == nil {
			errs.last = map[string]ErrorRecord{}
		}
		errs.last[worker] = r
	}
}

// RecentErrors are the latest failures, newest first.
func RecentErrors() []ErrorRecord {
	errs.mu.Lock()
	defer errs.mu.Unlock()
	out := make([]ErrorRecord, 0, errs.n)
	for i := 1; i <= errs.n; i++ {
		out = append(out, errs.ring[(errs.next-i+recentErrors)%recentErrors])
	}
	return out
}

// WorkerStat is a background worker's runs in this process.
type WorkerStat struct {
	Name               string
	OK, Failed, Paused int64
	LastSuccess        time.Time // zero: none yet
	LastError          ErrorRecord
}

// Workers are this process's workers that have run, by name.
func Workers() []WorkerStat {
	by := map[string]*WorkerStat{}
	get := func(name string) *WorkerStat {
		w := by[name]
		if w == nil {
			w = &WorkerStat{Name: name}
			by[name] = w
		}
		return w
	}
	for _, m := range collect(workerRuns) {
		l := labels(m)
		w, n := get(l["worker"]), int64(m.GetCounter().GetValue())
		switch l["outcome"] {
		case "ok":
			w.OK = n
		case "error":
			w.Failed = n
		case "paused":
			w.Paused = n
		}
	}
	for _, m := range collect(workerLastOK) {
		if v := m.GetGauge().GetValue(); v > 0 {
			get(labels(m)["worker"]).LastSuccess = time.Unix(0, int64(v*1e9)).UTC()
		}
	}
	errs.mu.Lock()
	for name, r := range errs.last {
		get(name).LastError = r
	}
	errs.mu.Unlock()
	out := make([]WorkerStat, 0, len(by))
	for _, w := range by {
		out = append(out, *w)
	}
	slices.SortFunc(out, func(a, b WorkerStat) int {
		if a.Name < b.Name {
			return -1
		}
		if a.Name > b.Name {
			return 1
		}
		return 0
	})
	return out
}

// PoolStat is a database pool of this process's.
type PoolStat struct {
	Acquired, Idle, Total, Max int
}

// Pools are the pools Pool reports, by name ("hagane", or a graph role).
func Pools() map[string]PoolStat {
	pools.mu.Lock()
	defer pools.mu.Unlock()
	out := map[string]PoolStat{}
	for _, p := range pools.pools {
		s := p.pool.Stat()
		out[p.name] = PoolStat{Acquired: int(s.AcquiredConns()), Idle: int(s.IdleConns()), Total: int(s.TotalConns()), Max: int(s.MaxConns())}
	}
	return out
}

func collect(c prometheus.Collector) []*dto.Metric {
	ch := make(chan prometheus.Metric, 64)
	go func() { c.Collect(ch); close(ch) }()
	var out []*dto.Metric
	for m := range ch {
		var d dto.Metric
		if m.Write(&d) == nil {
			out = append(out, &d)
		}
	}
	return out
}

func labels(m *dto.Metric) map[string]string {
	out := map[string]string{}
	for _, l := range m.GetLabel() {
		out[l.GetName()] = l.GetValue()
	}
	return out
}
