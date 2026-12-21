package actions

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/store/db"
)

// Run is a workflow run to queue: one workflow for one event.
type Run struct {
	Repo     uuid.UUID
	Workflow string // its path
	Name     string
	Event    string
	Ref, Sha string
	// Source is the commit the workflow was read from (§4 of the design:
	// the head, the base or the default branch).
	Source string
	Actor  *uuid.UUID
	// Trust is the run's trust level: trusted, fork, untrusted, default or
	// agent.
	Trust string
	Jobs  []Job
}

// Job is one job of a run, as the single-job workflow a runner is given.
type Job struct {
	Key, Name string
	Payload   []byte
	RunsOn    []string
	// Class is the runners it may run on: standard or agent.
	Class string
	Needs []string
}

// Enqueue creates a run and its jobs in one transaction; the jobs that
// need nothing are queued at once. It returns the run's id and number.
func (s *Service) Enqueue(ctx context.Context, r Run) (id, number int64, err error) {
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	now := s.now()
	run, err := q.ActionsCreateRun(ctx, db.ActionsCreateRunParams{Repo: r.Repo, Workflow: r.Workflow, Name: r.Name, Event: r.Event,
		Ref: r.Ref, Sha: r.Sha, Source: r.Source, Actor: r.Actor, Trust: r.Trust, Now: now})
	if err != nil {
		return 0, 0, fmt.Errorf("actions: a run: %w", err)
	}
	for _, j := range r.Jobs {
		if _, err := q.ActionsAddJob(ctx, db.ActionsAddJobParams{Run: run.ID, Key: j.Key, Name: j.Name, Payload: j.Payload,
			RunsOn: orEmpty(j.RunsOn), Class: j.Class, Needs: orEmpty(j.Needs), Now: now}); err != nil {
			return 0, 0, fmt.Errorf("actions: job %s: %w", j.Key, err)
		}
	}
	return run.ID, run.Number, tx.Commit(ctx)
}

// LogLine is a line of a task's log.
type LogLine struct {
	Index   int64
	At      time.Time
	Content string
}

// Log reads a task's log from line from on, at most limit lines.
func (s *Service) Log(ctx context.Context, task, from int64, limit int) ([]LogLine, error) {
	rows, err := s.q().TaskLog(ctx, db.TaskLogParams{Task: task, FromIdx: from, Lim: int32(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]LogLine, len(rows))
	for i, r := range rows {
		out[i] = LogLine{Index: r.Idx, At: r.At, Content: r.Content}
	}
	return out, nil
}
