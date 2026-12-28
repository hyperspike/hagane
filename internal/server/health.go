package server

import (
	"context"
	"os"
	"sync"
	"time"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/tracing"
)

// The health page (docs/design/org-quotas-and-health.md, part 2).

// HealthOptions are what the health page probes beyond the database and
// gitdb, which the server has already.
type HealthOptions struct {
	// Host names this process; the host name by default.
	Host string
	// Services are probed in order: valkey, s3, graph.
	Services []HealthProbe
}

// HealthProbe is one thing the cell talks to.
type HealthProbe struct {
	Name string // valkey, s3 or graph
	// Pool is the metrics name of its database pool, if it has one.
	Pool string
	// Probe answers what the service says of itself, or why it's down;
	// nil when the cell doesn't use it.
	Probe func(ctx context.Context) (string, error)
}

// healthFresh is how long a process keeps what it probed.
const healthFresh = 10 * time.Second

type healthState struct {
	opt HealthOptions

	mu   sync.Mutex
	at   time.Time
	cell cellHealth
}

// cellHealth is the part of the page that is the cell's, kept healthFresh.
type cellHealth struct {
	database  api.HealthDatabase
	processes []api.HealthProcess
	gitdb     api.HealthGitdb
	services  []api.HealthService
}

var builtMigration = sync.OnceValue(func() int64 {
	ms, err := store.Migrations()
	if err != nil || len(ms) == 0 {
		return 0
	}
	return ms[len(ms)-1].Version
})

func poolOut(p metrics.PoolStat) api.HealthPool {
	return api.HealthPool{Acquired: p.Acquired, Idle: p.Idle, Total: p.Total, Max: p.Max}
}

// probeCell reads the cell's part, as the caller (who may see it).
func (s *Server) probeCell(ctx context.Context, eid [16]byte) cellHealth {
	var c cellHealth
	pools := metrics.Pools()
	c.database.MigrationBuilt = builtMigration()
	if p, ok := pools["hagane"]; ok {
		c.database.Pool = poolOut(p)
	}
	if d, err := q(ctx).HealthDatabase(ctx, eid); err != nil {
		c.database.Error = err.Error()
	} else {
		c.database.Up = true
		c.database.SizeBytes, c.database.Connections, c.database.MaxConnections = d.SizeBytes, int(d.Connections), int(d.MaxConnections)
		c.database.LongTransactions, c.database.Standbys, c.database.StandbyLagSeconds = int(d.LongTransactions), int(d.Standbys), d.StandbyLagSeconds
		c.database.MigrationApplied, c.database.PostgresVersion = d.Applied, int(d.Postgres)
	}
	if ps, err := q(ctx).HealthProcesses(ctx, eid); err == nil {
		for _, p := range ps {
			c.processes = append(c.processes, api.HealthProcess{Id: p.ID, Kind: api.HealthProcessKind(p.Kind), Host: p.Host,
				Release: p.Release, Revision: p.Revision, Schema: p.Schema, StartedAt: p.StartedAt, SeenAt: p.SeenAt})
		}
	}
	if c.processes == nil {
		c.processes = []api.HealthProcess{}
	}
	c.gitdb = api.HealthGitdb{}
	gitdb := api.HealthService{Name: api.HealthServiceNameGitdb}
	if sw, ok := s.git.(GitdbSwitch); ok {
		c.gitdb.Configured, gitdb.Configured = true, true
		start := time.Now()
		st, err := sw.GitdbState(ctx)
		gitdb.LatencyMs = float64(time.Since(start).Microseconds()) / 1000
		if err != nil {
			gitdb.Error = err.Error()
		} else {
			gitdb.Up = true
			c.gitdb.Version, c.gitdb.Revision, c.gitdb.Schema = st.Version, st.Revision, st.Schema
			c.gitdb.ReadOnly, c.gitdb.ReadOnlyReason = st.ReadOnly, st.Reason
			gitdb.Detail = st.Version
			if st.ReadOnly {
				gitdb.Detail += ", read-only"
			}
		}
	}
	c.services = append(c.services, gitdb)
	for _, p := range s.health.opt.Services {
		sv := api.HealthService{Name: api.HealthServiceName(p.Name), Configured: p.Probe != nil}
		if ps, ok := pools[p.Pool]; ok && p.Pool != "" {
			sv.Pool = poolOut(ps)
		}
		if p.Probe != nil {
			pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			start := time.Now()
			detail, err := p.Probe(pctx)
			cancel()
			sv.LatencyMs = float64(time.Since(start).Microseconds()) / 1000
			sv.Detail = detail
			if err != nil {
				sv.Error = err.Error()
			} else {
				sv.Up = true
			}
		}
		c.services = append(c.services, sv)
	}
	return c
}

// GetEnterpriseHealth is the getEnterpriseHealth operation.
func (s *Server) GetEnterpriseHealth(ctx context.Context, req api.GetEnterpriseHealthRequestObject) (api.GetEnterpriseHealthResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	s.health.mu.Lock()
	if s.health.at.IsZero() || now.Sub(s.health.at) >= healthFresh || now.Before(s.health.at) {
		s.health.cell, s.health.at = s.probeCell(ctx, eid), now
	}
	cell := s.health.cell
	s.health.mu.Unlock()

	host := s.health.opt.Host
	if host == "" {
		host, _ = os.Hostname()
	}
	out := api.Health{ReadAt: now, Process: host, Release: tracing.Version(), Processes: cell.processes,
		Database: cell.database, Gitdb: cell.gitdb, Services: cell.services}
	if rev := tracing.Version(); rev != "" {
		out.Revision = rev
	}
	if cur, err := s.Licence(ctx); err == nil {
		out.Licence = licenceOut(cur)
	} else {
		return nil, internalError(err)
	}
	out.Workers = []api.HealthWorker{}
	for _, w := range metrics.Workers() {
		hw := api.HealthWorker{Name: w.Name, Runs: w.OK, Failures: w.Failed, Paused: w.Paused, LastSuccessAt: w.LastSuccess}
		if !w.LastError.At.IsZero() {
			hw.LastError, hw.LastErrorAt = w.LastError.Err, w.LastError.At
		}
		out.Workers = append(out.Workers, hw)
	}
	out.Queues, out.Runners = []api.HealthQueue{}, []api.HealthRunners{}
	if bs, err := q(ctx).MetricsBacklog(ctx, s.now()); err == nil {
		for _, b := range bs {
			out.Queues = append(out.Queues, api.HealthQueue{Queue: b.Queue, Class: b.Class, Waiting: b.Waiting, OldestSeconds: max(b.OldestSeconds, 0)})
		}
	} else {
		return nil, internalError(err)
	}
	if rs, err := q(ctx).MetricsRunners(ctx, s.now()); err == nil {
		for _, r := range rs {
			out.Runners = append(out.Runners, api.HealthRunners{Class: r.Class, Online: r.Online, Registered: r.Registered})
		}
	} else {
		return nil, internalError(err)
	}
	cats, err := q(ctx).HealthStorage(ctx, eid)
	if err != nil {
		return nil, internalError(err)
	}
	out.Storage = storageCategories(cats, func(r db.HealthStorageRow) (string, int64) { return r.Category, r.Bytes })
	n, err := q(ctx).HealthCounts(ctx, eid)
	if err != nil {
		return nil, internalError(err)
	}
	out.Counts = api.HealthCounts{Users: n.Users, Bots: n.Bots, Agents: n.Agents, Orgs: n.Orgs, Repos: n.Repos, DeletedRepos: n.DeletedRepos}
	out.Errors = []api.HealthError{}
	for _, e := range metrics.RecentErrors() {
		out.Errors = append(out.Errors, api.HealthError{At: e.At, Message: e.Message, Worker: e.Worker, Error: e.Err})
	}
	return api.GetEnterpriseHealth200JSONResponse(out), nil
}
