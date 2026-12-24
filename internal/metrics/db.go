package metrics

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/hyperspike/hagane/internal/store/db"
)

var (
	poolLabels   = []string{"pool"}
	poolAcquired = prometheus.NewDesc(ns+"_db_pool_acquired_connections", "Connections in use.", poolLabels, nil)
	poolIdle     = prometheus.NewDesc(ns+"_db_pool_idle_connections", "Idle connections.", poolLabels, nil)
	poolTotal    = prometheus.NewDesc(ns+"_db_pool_total_connections", "Open connections.", poolLabels, nil)
	poolMax      = prometheus.NewDesc(ns+"_db_pool_max_connections", "The pool's maximum.", poolLabels, nil)
	poolWaits    = prometheus.NewDesc(ns+"_db_pool_empty_acquire_total", "Acquires that had to wait for a connection.", poolLabels, nil)
	poolWaitTime = prometheus.NewDesc(ns+"_db_pool_acquire_wait_seconds_total", "Time spent waiting for a connection.", poolLabels, nil)
	poolAcquires = prometheus.NewDesc(ns+"_db_pool_acquires_total", "Connections acquired.", poolLabels, nil)
)

type namedPool struct {
	pool *pgxpool.Pool
	name string
}

type poolCollector struct {
	mu    sync.Mutex
	pools []namedPool
}

var (
	poolsOnce sync.Once
	pools     = &poolCollector{}
)

// Pool reports pool's statistics, labelled name ("hagane", or a graph
// database's role).
func Pool(pool *pgxpool.Pool, name string) {
	poolsOnce.Do(func() { Registry.MustRegister(pools) })
	pools.mu.Lock()
	defer pools.mu.Unlock()
	pools.pools = append(pools.pools, namedPool{pool, name})
}

func (c *poolCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{poolAcquired, poolIdle, poolTotal, poolMax, poolWaits, poolWaitTime, poolAcquires} {
		ch <- d
	}
}

func (c *poolCollector) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.pools {
		s := p.pool.Stat()
		g := func(d *prometheus.Desc, v float64) {
			ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, p.name)
		}
		k := func(d *prometheus.Desc, v float64) {
			ch <- prometheus.MustNewConstMetric(d, prometheus.CounterValue, v, p.name)
		}
		g(poolAcquired, float64(s.AcquiredConns()))
		g(poolIdle, float64(s.IdleConns()))
		g(poolTotal, float64(s.TotalConns()))
		g(poolMax, float64(s.MaxConns()))
		k(poolWaits, float64(s.EmptyAcquireCount()))
		k(poolWaitTime, s.EmptyAcquireWaitTime().Seconds())
		k(poolAcquires, float64(s.AcquireCount()))
	}
}

var (
	backlogWaiting = prometheus.NewDesc(ns+"_queue_waiting",
		"Work due and not yet done: webhook deliveries, Actions jobs waiting for a runner (by runner class), and mail.",
		[]string{"queue", "class"}, nil)
	backlogOldest = prometheus.NewDesc(ns+"_queue_oldest_waiting_seconds",
		"How long the oldest of a queue's waiting work has been due; 0 when none is.", []string{"queue", "class"}, nil)
	runnersOnline = prometheus.NewDesc(ns+"_actions_runners_online",
		"Runners seen in the last minute, by class.", []string{"class"}, nil)
	runnersRegistered = prometheus.NewDesc(ns+"_actions_runners_registered",
		"Runners registered and not removed, by class.", []string{"class"}, nil)
	backlogUp = prometheus.NewDesc(ns+"_queue_scrape_ok",
		"1 when the queues' last read succeeded.", nil, nil)
)

// backlogCollector reads the queues from the database, at most once every
// fresh, so several scrapers cost one read.
type backlogCollector struct {
	q     *db.Queries
	fresh time.Duration
	now   func() time.Time

	mu      sync.Mutex
	at      time.Time
	ok      bool
	backlog []db.MetricsBacklogRow
	runners []db.MetricsRunnersRow
}

// Backlogs reports the work queues of the database pool holds (Hagane's
// own, as hagane_app).
func Backlogs(pool *pgxpool.Pool) {
	Registry.MustRegister(&backlogCollector{q: db.New(pool), fresh: 15 * time.Second, now: time.Now})
}

func (c *backlogCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{backlogWaiting, backlogOldest, runnersOnline, runnersRegistered, backlogUp} {
		ch <- d
	}
}

func (c *backlogCollector) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now := c.now(); now.Sub(c.at) >= c.fresh {
		c.at = now
		c.read(now)
	}
	up := 0.0
	if c.ok {
		up = 1
		for _, r := range c.backlog {
			ch <- prometheus.MustNewConstMetric(backlogWaiting, prometheus.GaugeValue, float64(r.Waiting), r.Queue, r.Class)
			ch <- prometheus.MustNewConstMetric(backlogOldest, prometheus.GaugeValue, max(r.OldestSeconds, 0), r.Queue, r.Class)
		}
		for _, r := range c.runners {
			ch <- prometheus.MustNewConstMetric(runnersOnline, prometheus.GaugeValue, float64(r.Online), r.Class)
			ch <- prometheus.MustNewConstMetric(runnersRegistered, prometheus.GaugeValue, float64(r.Registered), r.Class)
		}
	}
	ch <- prometheus.MustNewConstMetric(backlogUp, prometheus.GaugeValue, up)
}

func (c *backlogCollector) read(now time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b, err := c.q.MetricsBacklog(ctx, now)
	if err == nil {
		var r []db.MetricsRunnersRow
		if r, err = c.q.MetricsRunners(ctx, now); err == nil {
			c.backlog, c.runners, c.ok = b, r, true
			return
		}
	}
	c.ok = false
	slog.Warn("metrics: reading the queues", "err", err)
}
