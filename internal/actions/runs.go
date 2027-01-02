package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/hyperspike/hagane/internal/actions/jobparser"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/rules"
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
	// TriggerKey names what made the run (event, ref, sha, workflow): a
	// second run with the same key isn't made.
	TriggerKey string
	// Err is why the workflow can't run: the run is made failed, with no
	// jobs.
	Err string
	// Concurrency is the workflow's concurrency: group, if any.
	Concurrency Concurrency
	// Payload is the event's payload, its tasks' github.event.
	Payload map[string]any
	// An agent run's workflow_policy: Approval holds it for approval;
	// Grants are the write permissions its jobs may hold (Grants.Perms),
	// and OIDC whether they may ask for tokens.
	Approval bool
	Grants   []string
	OIDC     bool
	// AgentInputs are the secrets and variables an agent run's jobs may be
	// given (the policy file's agent_secrets and agent_variables for its
	// workflow); none by default.
	AgentInputs []rules.AgentInput
	Jobs        []Job
	// Chain is how many workflow_run triggers led to it, at most MaxChain.
	Chain int
}

// MaxChain is how deep workflow_run triggers go, as on GitHub.
const MaxChain = 3

// Job is one job of a run, as the single-job workflow a runner is given.
type Job struct {
	Key, Name string
	Payload   []byte
	RunsOn    []string
	// Class is the runners it may run on: standard or agent.
	Class string
	Needs []string
	// If is the job's if: expression, when it has one: a job whose needs
	// didn't all succeed runs only with one (always(), failure()), which
	// its runner evaluates.
	If string
	// Permissions are its token's (JobPermissions).
	Permissions []string
	// IDToken says it may ask for OIDC tokens (JobIDToken).
	IDToken bool
	// Timeout is its timeout-minutes: MaxTimeout when 0.
	Timeout int
	// Concurrency is the job's concurrency: group, if any.
	Concurrency Concurrency
	// Environment is the environment it deploys to, if any (its
	// environment: with the matrix in), and EnvironmentURL its url:.
	Environment, EnvironmentURL string
	// Uses is the workflow a call calls (calls.go); no runner runs it.
	Uses string
	// StepNames are its steps' names for the run page when Payload's
	// wouldn't do: a locked job's, whose uses: are commits.
	StepNames []string
	// FailFast says it's one of a matrix whose strategy.fail-fast is on
	// (the default): when it fails, its siblings still queued or running
	// are cancelled, as on GitHub.
	FailFast bool
}

// MaxTimeout is the most minutes a job runs (and its default), as on
// GitHub.
const MaxTimeout = 360

// Enqueue creates a run and its jobs in one transaction; the jobs that
// need nothing are queued at once. It returns the run's id and number,
// or zeros when a run with its trigger key exists.
func (s *Service) Enqueue(ctx context.Context, r Run) (id, number int64, err error) {
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	now := s.now()
	runs, err := q.ActionsCreateRun(ctx, db.ActionsCreateRunParams{Repo: r.Repo, Workflow: r.Workflow, Name: r.Name, Event: r.Event,
		Ref: r.Ref, Sha: r.Sha, Source: r.Source, Actor: r.Actor, Trust: r.Trust, TriggerKey: r.TriggerKey, Error: r.Err, Now: now})
	if err != nil {
		return 0, 0, fmt.Errorf("actions: a run: %w", err)
	}
	if len(runs) == 0 {
		return 0, 0, nil
	}
	run := runs[0]
	if r.Trust == "agent" && (r.Approval || len(r.Grants) > 0 || r.OIDC) {
		// None is an empty array, not NULL: a run held for approval may hold no grants.
		if err := q.ActionsRunPolicy(ctx, db.ActionsRunPolicyParams{Run: run.ID, Approval: r.Approval, Grants: append([]string{}, r.Grants...),
			Oidc: r.OIDC}); err != nil {
			return 0, 0, fmt.Errorf("actions: a run's policy: %w", err)
		}
	}
	if r.Trust == "agent" && len(r.AgentInputs) > 0 {
		b, err := json.Marshal(r.AgentInputs)
		if err != nil {
			return 0, 0, fmt.Errorf("actions: a run's secrets: %w", err)
		}
		if err := q.ActionsRunAgentInputs(ctx, db.ActionsRunAgentInputsParams{Run: run.ID, Inputs: b}); err != nil {
			return 0, 0, fmt.Errorf("actions: a run's secrets: %w", err)
		}
	}
	if r.Chain > 0 {
		if err := q.ActionsRunChain(ctx, db.ActionsRunChainParams{Run: run.ID, Chain: int32(r.Chain)}); err != nil { // #nosec G115 -- a chain is at most MaxChain (3) deep
			return 0, 0, fmt.Errorf("actions: a run's chain: %w", err)
		}
	}
	if len(r.Payload) > 0 {
		b, err := json.Marshal(r.Payload)
		if err != nil {
			return 0, 0, fmt.Errorf("actions: a run's event: %w", err)
		}
		if err := q.ActionsRunPayload(ctx, db.ActionsRunPayloadParams{Run: run.ID, Payload: b}); err != nil {
			return 0, 0, fmt.Errorf("actions: a run's event: %w", err)
		}
	}
	if r.Err == "" && r.Concurrency.Group != "" {
		// Before its jobs, so the runs it cancels are gone when they're
		// queued.
		if err := q.ActionsRunConcurrency(ctx, db.ActionsRunConcurrencyParams{Run: run.ID, Grp: r.Concurrency.Group,
			Cancel: r.Concurrency.CancelInProgress, Now: now}); err != nil {
			return 0, 0, fmt.Errorf("actions: a run's concurrency: %w", err)
		}
	}
	if r.Err == "" {
		for _, j := range r.Jobs {
			if _, err := addJob(ctx, q, run.ID, j, called{}, now); err != nil {
				return 0, 0, err
			}
		}
		// A deployment its environment won't take fails its job, once
		// they're all there.
		if _, err := q.DeploymentsSettle(ctx, db.DeploymentsSettleParams{Run: &run.ID, Now: now}); err != nil {
			return 0, 0, fmt.Errorf("actions: a run's deployments: %w", err)
		}
	}
	return run.ID, run.Number, tx.Commit(ctx)
}

// addJob adds a job to run, of c's call when it has one.
func addJob(ctx context.Context, q *db.Queries, run int64, j Job, c called, now time.Time) (int64, error) {
	jid, err := q.ActionsAddJob(ctx, db.ActionsAddJobParams{Run: run, Key: j.Key, Name: j.Name, Payload: j.Payload,
		RunsOn: orEmpty(j.RunsOn), Class: j.Class, Needs: orEmpty(j.Needs), IfExpr: j.If,
		Permissions: permsOr(j.Permissions), IDToken: j.IDToken, Now: now, Uses: j.Uses,
		Parent: c.parent, SourceRepo: c.repo, SourceSha: c.sha, WorkflowRef: c.ref, SecretNames: c.secrets})
	if err != nil {
		return 0, fmt.Errorf("actions: job %s: %w", j.Key, err)
	}
	// Its steps' names, for the run page: the runner reports none.
	names := j.StepNames
	if names == nil {
		names = StepNames(j.Payload)
	}
	if len(names) > 0 {
		if err := q.ActionsJobStepNames(ctx, db.ActionsJobStepNamesParams{Job: jid, Names: names}); err != nil {
			return 0, fmt.Errorf("actions: job %s: %w", j.Key, err)
		}
	}
	if j.Concurrency.Group != "" {
		if err := q.ActionsJobConcurrency(ctx, db.ActionsJobConcurrencyParams{Job: jid, Grp: j.Concurrency.Group,
			Cancel: j.Concurrency.CancelInProgress, Now: now}); err != nil {
			return 0, fmt.Errorf("actions: job %s: %w", j.Key, err)
		}
	}
	if j.FailFast {
		if err := q.ActionsJobFailFast(ctx, jid); err != nil {
			return 0, fmt.Errorf("actions: job %s's fail-fast: %w", j.Key, err)
		}
	}
	if j.Timeout > 0 && j.Timeout < MaxTimeout {
		if err := q.ActionsJobTimeout(ctx, db.ActionsJobTimeoutParams{Job: jid, Minutes: int32(j.Timeout)}); err != nil {
			return 0, fmt.Errorf("actions: job %s: %w", j.Key, err)
		}
	}
	if j.Environment != "" {
		if err := q.ActionsJobEnvironment(ctx, db.ActionsJobEnvironmentParams{Job: jid, Environment: j.Environment,
			Url: j.EnvironmentURL, Now: now}); err != nil {
			return 0, fmt.Errorf("actions: job %s: %w", j.Key, err)
		}
	}
	return jid, nil
}

// LogLine is a line of a task's log.
type LogLine struct {
	Index   int64
	At      time.Time
	Content string
}

// Log reads a task's log from line from on, at most limit lines.
func (s *Service) Log(ctx context.Context, task, from int64, limit int) ([]LogLine, error) {
	if limit < 0 || limit > math.MaxInt32 {
		return nil, fmt.Errorf("actions: a log limit of %d", limit)
	}
	rows, err := s.q().TaskLog(ctx, db.TaskLogParams{Task: task, FromIdx: from, Lim: int32(limit)}) // #nosec G115 -- checked above
	if err != nil {
		return nil, err
	}
	out := make([]LogLine, len(rows))
	for i, r := range rows {
		out[i] = LogLine{Index: r.Idx, At: r.At, Content: r.Content}
	}
	return out, nil
}

// permsOr is a job's permissions, the default when it names none.
func permsOr(p []string) []string {
	if p == nil {
		return DefaultPermissions
	}
	return p
}

// StepNames are a job's steps' names, in order, from its payload: each
// one's name, or as GitHub names a step without one, Run and the action
// it uses or its command's first line.
func StepNames(payload []byte) []string {
	if len(payload) == 0 {
		return nil
	}
	w, err := jobparser.ReadSingle(payload)
	if err != nil {
		return nil
	}
	_, job := w.Job()
	if job == nil {
		return nil
	}
	names := make([]string, 0, len(job.Steps))
	for _, st := range job.Steps {
		switch {
		case st.Name != "":
			names = append(names, st.Name)
		case st.Uses != "":
			names = append(names, "Run "+st.Uses)
		default:
			line, _, _ := strings.Cut(strings.TrimSpace(st.Run), "\n")
			names = append(names, "Run "+line)
		}
	}
	return names
}
