package server

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/wake"
)

// The graph builder (S5, G5; 00074). Hagane builds the graph of every
// pushed branch itself, from gitdb: graphs are never uploaded (§1.2). It
// follows the outbox's push events into graph_builds, one row per branch
// with its newest commit, and builders claim rows, extract the commit's
// tree and write its graph. One graph per branch head, as in Codeboard.

const (
	graphBuildLease   = 15 * time.Minute
	graphBuildTimeout = 10 * time.Minute
)

// RunGraphBuilds queues branch pushes and builds them, workers at a time,
// until ctx ends. Without a graph that builds, it does nothing.
func (s *Server) RunGraphBuilds(ctx context.Context, workers int, every time.Duration) {
	b, ok := s.graph.(GraphBuilder)
	if !ok || workers < 1 {
		return
	}
	queued := make(chan struct{}, workers)
	run := func(name string, step func(ctx context.Context, b GraphBuilder) (bool, error), woken <-chan struct{}) {
		for ctx.Err() == nil {
			var did bool
			err := metrics.Run(ctx, name, func(ctx context.Context) (err error) { did, err = step(ctx, b); return err })
			if err != nil && !errors.Is(err, context.Canceled) {
				slog.Warn(name+": claim", "err", err)
			}
			if did {
				continue
			}
			select {
			case <-ctx.Done():
			case <-woken:
			case <-time.After(every):
			}
		}
	}
	for range workers {
		go run("graph_builds", s.BuildGraph, queued)
	}
	// Planning rewrites have workers of their own, each on another repo,
	// so one that takes a confidential issue out never waits behind code
	// builds, nor behind another repo's rewrite.
	planWake := s.planWake
	for range graphPlanningWorkers {
		go run("graph_planning", s.WriteGraphPlanning, planWake)
	}
	// Pushes are events: the queue looks when one is recorded.
	p := s.wake.Subscribe(wake.Events)
	for ctx.Err() == nil {
		var n int
		err := metrics.Run(ctx, "graph_queue", func(ctx context.Context) (err error) { n, err = s.QueueGraphBuilds(ctx); return err })
		if err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("graph builds: queue", "err", err)
		}
		for range min(n, workers) {
			select {
			case queued <- struct{}{}:
			default:
			}
		}
		for range min(n, graphPlanningWorkers) {
			select {
			case planWake <- struct{}{}:
			default:
			}
		}
		p.Wait(ctx, every)
	}
}

// QueueGraphBuilds queues the branch pushes since the last call, and says
// how many builds that queued.
func (s *Server) QueueGraphBuilds(ctx context.Context) (int, error) {
	total := 0
	for {
		n, err := s.store.Queries().GraphQueue(ctx, db.GraphQueueParams{Lim: 500, Now: s.now()})
		if err != nil || n == 0 {
			return total, err
		}
		total += int(n)
	}
}

// BuildGraph claims the build due first and runs it, and says whether
// there was one. A build's own failure is recorded on its row, to be tried
// again later, not returned.
func (s *Server) BuildGraph(ctx context.Context, b GraphBuilder) (bool, error) {
	qs := s.store.Queries()
	rows, err := qs.GraphClaim(ctx, db.GraphClaimParams{Now: s.now(),
		Lease: pgtype.Interval{Microseconds: graphBuildLease.Microseconds(), Valid: true}})
	if err != nil || len(rows) == 0 {
		return false, err
	}
	c := rows[0]
	repo := GraphRepo{RepoKey: RepoKey{ID: c.RepoID.String(), GitdbID: c.GitdbID}, OrgID: c.OrgID.String()}
	bctx, cancel := context.WithTimeout(ctx, graphBuildTimeout)
	var built GraphBuilt
	if c.CommitID == "" {
		err = b.DropBranch(bctx, repo, c.Branch)
	} else {
		built, err = b.Build(bctx, GraphBuild{Repo: repo, Name: c.Name, Branch: c.Branch, Commit: c.CommitID})
	}
	cancel()
	// A build never writes the planning file: a rewrite after it places
	// the issues' merges in the new code. Only the default branch's
	// queues one.
	if err == nil && c.CommitID != "" && !built.Skipped && ctx.Err() == nil {
		branch := c.Branch
		if qerr := s.queueGraphPlanning(ctx, qs, c.RepoID, &branch, 0, false); qerr != nil {
			slog.Warn("graph builds: queue the planning", "repo", c.Owner+"/"+c.Name, "err", qerr)
		}
	}
	if len(built.Moved) > 0 {
		s.requeueGraphs(ctx, repo.RepoKey, c.RepoID, built.Moved)
	}
	if ctx.Err() != nil {
		return true, ctx.Err() // shutting down: the lease runs out, and another process builds it
	}
	msg := ""
	if err != nil {
		msg = err.Error()
		slog.Warn("graph builds: build failed", "repo", c.Owner+"/"+c.Name, "branch", c.Branch, "commit", c.CommitID,
			"attempt", c.Attempts, "err", err)
	}
	return true, qs.GraphDone(context.WithoutCancel(ctx), db.GraphDoneParams{RepoID: c.RepoID, Branch: c.Branch,
		CommitID: c.CommitID, Err: msg, Now: s.now()})
}

// requeueGraphs queues builds of a repo's branches at their tips: the
// graphs a move to another org removed.
func (s *Server) requeueGraphs(ctx context.Context, repo RepoKey, id uuid.UUID, branches []string) {
	var names, commits []string
	for _, b := range branches {
		commit, ok, err := s.git.Branch(AsService(ctx), repo, b)
		if err != nil {
			slog.Warn("graph builds: requeue", "repo", id, "branch", b, "err", err)
			continue
		}
		if ok {
			names, commits = append(names, b), append(commits, commit)
		}
	}
	if len(names) == 0 {
		return
	}
	if _, err := s.store.Queries().GraphRequeue(ctx, db.GraphRequeueParams{RepoID: id, Branches: names, Commits: commits,
		Now: s.now()}); err != nil {
		slog.Warn("graph builds: requeue", "repo", id, "err", err)
	}
}
