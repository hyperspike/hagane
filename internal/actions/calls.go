package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"gitea.com/gitea/runner/act/model"
	"github.com/google/uuid"
	"go.yaml.in/yaml/v4"

	"github.com/hyperspike/hagane/internal/actions/jobparser"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Reusable workflows (docs/design/daily-use.md §1): a job with uses: is a
// call. The server's worker reads the workflow it calls; what's here plans
// its jobs, adds them, and finishes the call.

// MaxCallDepth is how deep calls nest, as on GitHub.
const MaxCallDepth = 10

// ParseUses is a call's uses:, which must name a file in a workflow
// directory.
func ParseUses(uses string) (*jobparser.UsesRef, error) {
	u, err := jobparser.ParseUses(uses)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(WorkflowDirs, path.Dir(u.Path)) {
		return nil, fmt.Errorf("uses: %s isn't in a workflow directory (%s)", u.Path, strings.Join(WorkflowDirs, ", "))
	}
	return u, nil
}

// held are the permissions a calling job holds: a called workflow's jobs
// hold at most those.
type held struct {
	perms   []string
	idToken bool
}

// within is what a called job holds: its caller's when neither it nor its
// workflow names any, else what they name, which the caller must hold.
func (h *held) within(workflow, job *yaml.Node, perms []string, idToken bool) ([]string, bool, error) {
	if (workflow == nil || workflow.Kind == 0) && (job == nil || job.Kind == 0) {
		return h.perms, h.idToken, nil
	}
	for _, p := range perms {
		if p != "repo.metadata.read" && !slices.Contains(h.perms, p) {
			return nil, false, fmt.Errorf("permissions: it asks for %s, which the job calling it doesn't have", p)
		}
	}
	if idToken && !h.idToken {
		return nil, false, errors.New("permissions: it asks for id-token: write, which the job calling it doesn't have")
	}
	return perms, idToken, nil
}

// needResults are what jobs' statuses and outputs come to, by key. A
// matrix's jobs make one: failed if any failed (else cancelled if any was,
// skipped if all were), with all their outputs.
func needResults(rows []db.TaskNeedsRow) map[string]*jobparser.JobResult {
	rank := map[string]int{"skipped": 1, "success": 2, "cancelled": 3, "failure": 4}
	out := map[string]*jobparser.JobResult{}
	for _, n := range rows {
		r := out[n.JobKey]
		if r == nil {
			r = &jobparser.JobResult{Outputs: map[string]string{}, Result: "skipped"}
			out[n.JobKey] = r
		}
		outs := map[string]string{}
		_ = json.Unmarshal(n.Outputs, &outs)
		for k, v := range outs {
			r.Outputs[k] = v
		}
		if rank[n.Status] > rank[r.Result] {
			r.Result = n.Status
		}
	}
	return out
}

// Call is a call the worker sees to, as hagane_actions_calls has it.
type Call struct {
	db.ActionsCallsRow
	job  *jobparser.Job
	git  *model.GithubContext
	vars map[string]string
	// Inputs are what it passes, once Ready says it runs.
	Inputs map[string]any
	// LockRules are the workflow_lockfile rules for its run.
	LockRules []LockRule
}

// CallError is a mistake in a call or the workflow it calls: the call
// fails, saying so.
type CallError struct{ msg string }

func (e *CallError) Error() string { return e.msg }

// CallErrorf makes a CallError.
func CallErrorf(format string, a ...any) error { return &CallError{fmt.Sprintf(format, a...)} }

// OpenCall reads what row's expressions see.
func (s *Service) OpenCall(ctx context.Context, row db.ActionsCallsRow) (*Call, error) {
	c := &Call{ActionsCallsRow: row, vars: map[string]string{}}
	w, err := jobparser.ReadSingle(row.Payload)
	if err != nil {
		return nil, fmt.Errorf("actions: call %d: %w", row.JobID, err)
	}
	if _, c.job = w.Job(); c.job == nil {
		return nil, fmt.Errorf("actions: call %d has no job", row.JobID)
	}
	c.git = &model.GithubContext{Event: map[string]any{}, EventName: row.Event, Ref: row.Ref, Sha: row.Sha, Workflow: row.RunName,
		RunID: fmt.Sprint(row.RunID), RunNumber: fmt.Sprint(row.RunNumber), Actor: row.ActorLogin,
		Repository: row.OrgLogin + "/" + row.RepoName, RepositoryOwner: row.OrgLogin, Job: row.JobKey}
	if err := json.Unmarshal(row.EventPayload, &c.git.Event); err != nil {
		return nil, fmt.Errorf("actions: call %d's event: %w", row.JobID, err)
	}
	if pr, ok := c.git.Event["pull_request"].(map[string]any); ok {
		c.git.HeadRef, c.git.BaseRef = refOf(pr["head"]), refOf(pr["base"])
	}
	for prefix, typ := range map[string]string{"refs/heads/": "branch", "refs/tags/": "tag", "refs/pull/": ""} {
		if n, ok := strings.CutPrefix(row.Ref, prefix); ok {
			c.git.RefName, c.git.RefType = n, typ
		}
	}
	vs, err := s.q().ActionsRunVars(ctx, row.RunID)
	if err != nil {
		return nil, err
	}
	for _, v := range vs {
		c.vars[v.Name] = v.Value
	}
	if row.Event == "workflow_dispatch" {
		c.Inputs = dispatchInputs(w, c.git.Event)
	}
	return c, nil
}

// BaseRef is the base branch of the pull request c's run is for, if any.
func (c *Call) BaseRef() string { return c.git.BaseRef }

func refOf(v any) string {
	m, _ := v.(map[string]any)
	r, _ := m["ref"].(string)
	return r
}

// dispatchInputs is the inputs context of a dispatched workflow's own
// jobs: booleans as booleans, as on GitHub.
func dispatchInputs(w *jobparser.SingleWorkflow, event map[string]any) map[string]any {
	given, _ := event["inputs"].(map[string]any)
	out := map[string]any{}
	for k, v := range given {
		out[k] = v
	}
	if cfg := w.WorkflowDispatchConfig(); cfg != nil {
		for k, in := range cfg.Inputs {
			if _, ok := out[k]; !ok {
				out[k] = in.Default
			}
			if in.Type == "boolean" {
				out[k] = fmt.Sprint(out[k]) == "true"
			}
		}
	}
	return out
}

// Ready evaluates c's if: and with:, once its needs have finished: whether
// it runs, and its Inputs.
func (s *Service) Ready(ctx context.Context, c *Call) (bool, error) {
	rows, err := s.q().ActionsCallJobs(ctx, db.ActionsCallJobsParams{Job: c.JobID, Called: false})
	if err != nil {
		return false, err
	}
	results := needResults(needRows(rows))
	results[c.JobKey] = &jobparser.JobResult{Needs: c.job.Needs()}
	run, err := jobparser.EvaluateIf(c.IfExpr, c.JobKey, c.job, gitMap(c.git), results, c.vars, c.Inputs)
	if err != nil {
		return false, CallErrorf("%v", err)
	}
	if !run {
		return false, nil
	}
	if c.Inputs, err = jobparser.EvaluateCallerWith(c.JobKey, c.job, gitMap(c.git), results, c.vars, c.Inputs); err != nil {
		return false, CallErrorf("with: %v", err)
	}
	return true, nil
}

func needRows(rows []db.ActionsCallJobsRow) []db.TaskNeedsRow {
	out := make([]db.TaskNeedsRow, len(rows))
	for i, r := range rows {
		out[i] = db.TaskNeedsRow(r)
	}
	return out
}

// Called is the workflow a call calls, as read.
type Called struct {
	Repo uuid.UUID
	Sha  string // its commit
	Ref  string // OWNER/REPO/PATH@REF
	Body []byte
	// Path is its path in its repo, and Lock that workflow directory's
	// lockfile at Sha, if it has one: its repo's lockfile covers its
	// jobs, as on GitHub, not the caller's.
	Path string
	Lock *Lockfile
}

// CallPlan is what a call expands into.
type CallPlan struct {
	Jobs        []Job
	Outputs     map[string]string // name -> expression
	Concurrency Concurrency
	secrets     []byte
}

// PlanCall plans the workflow w for c, which Ready said runs.
func PlanCall(c *Call, w Called) (*CallPlan, error) {
	bad := func(err error) error { return CallErrorf("%s: %v", w.Ref, err) }
	spec, err := jobparser.ParseWorkflowCallSpec(w.Body)
	if err != nil {
		return nil, bad(err)
	}
	for k := range c.Inputs {
		if _, ok := spec.Inputs[k]; !ok {
			return nil, bad(fmt.Errorf("it has no input %q", k))
		}
	}
	inputs, err := jobparser.MatchCallerInputsAgainstSpec(spec, c.Inputs)
	if err != nil {
		return nil, bad(err)
	}
	for k, in := range spec.Inputs {
		if _, ok := inputs[k]; !ok {
			inputs[k] = map[jobparser.InputType]any{jobparser.InputTypeBoolean: false, jobparser.InputTypeNumber: 0}[in.Type]
		}
	}
	p := &CallPlan{Outputs: map[string]string{}}
	if p.secrets, err = c.passes(spec); err != nil {
		return nil, bad(err)
	}
	body, err := jobparser.InlineInputs(w.Body, inputs)
	if err != nil {
		return nil, bad(err)
	}
	if spec, err = jobparser.ParseWorkflowCallSpec(body); err != nil {
		return nil, bad(err)
	}
	for k, o := range spec.Outputs {
		p.Outputs[k] = o.Value
	}
	wf, err := jobparser.ReadWorkflow(body)
	if err != nil {
		return nil, bad(err)
	}
	if p.Concurrency, err = concurrencyOf(wf.RawConcurrency, "", nil, c.git); err != nil {
		return nil, bad(err)
	}
	g := Grants{OIDC: c.AgentOidc, Held: orEmpty(c.AgentGrants)}
	if p.Jobs, err = jobsOf(body, c.git, c.Class, c.Trust, g, &held{perms: c.Permissions, idToken: c.IDToken}); err != nil {
		return nil, bad(err)
	}
	lp, _, err := openLock(w.Lock, w.Path, c.LockRules)
	if err != nil {
		return nil, bad(err)
	}
	if lp != nil {
		if err := lp.pinJobs(p.Jobs); err != nil {
			return nil, bad(err)
		}
	}
	if c.OwnGroup != "" {
		p.Concurrency = Concurrency{} // the call's own holds for all of it
	}
	for i := range p.Jobs {
		j := &p.Jobs[i]
		if g := j.Concurrency.Group; g != "" && (slices.Contains(c.Groups, g) || g == p.Concurrency.Group) {
			return nil, bad(fmt.Errorf("job %s: its concurrency group %q is its caller's too, so it would wait for itself", j.Key, g))
		}
		if j.Uses != "" && c.Depth+1 >= MaxCallDepth {
			return nil, bad(fmt.Errorf("job %s: workflows call each other more than %d deep", j.Key, MaxCallDepth))
		}
		j.Name = c.JobName + " / " + j.Name
	}
	return p, nil
}

// passes is what c's secrets: gives the called workflow: its name for each
// secret, and the repo's, through whatever c's own workflow was given. null
// is all of them.
func (c *Call) passes(spec *jobparser.WorkflowCallSpec) ([]byte, error) {
	var own map[string]string // nil: all
	if err := json.Unmarshal(c.SecretNames, &own); err != nil {
		return nil, err
	}
	inherit, mapping, err := jobparser.ParseCallerSecrets(c.job.RawSecrets)
	if err != nil {
		return nil, err
	}
	if inherit {
		return c.SecretNames, nil
	}
	if err := jobparser.ValidateCallerSecrets(spec, mapping); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for alias, source := range mapping {
		switch s, ok := own[source]; {
		case own == nil || isJobToken(source):
			out[alias] = source
		case ok:
			out[alias] = s
		}
	}
	return json.Marshal(out)
}

// isJobToken says name is the job's own token, which every job has.
func isJobToken(name string) bool {
	return name == "GITHUB_TOKEN" || name == "GITEA_TOKEN" || name == "FORGEJO_TOKEN"
}

// called ties a job to its call, and says where its workflow is from.
type called struct {
	parent  *int64
	repo    *uuid.UUID
	sha     string
	ref     string
	secrets []byte
}

// StartCall adds p's jobs. A call whose workflow has a concurrency group of
// its own takes that first, and starts once the group is free: false then,
// and when the call isn't waiting any more.
func (s *Service) StartCall(ctx context.Context, c *Call, w Called, p *CallPlan) (bool, error) {
	now := s.now()
	if p.Concurrency.Group != "" {
		return false, s.q().ActionsJobConcurrency(ctx, db.ActionsJobConcurrencyParams{Job: c.JobID, Grp: p.Concurrency.Group,
			Cancel: p.Concurrency.CancelInProgress, Now: now})
	}
	outs, err := json.Marshal(p.Outputs)
	if err != nil {
		return false, err
	}
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	ok, err := q.ActionsCallStart(ctx, db.ActionsCallStartParams{Job: c.JobID, Outputs: outs, Now: now})
	if err != nil || !ok {
		return false, err
	}
	keep := make([]int64, 0, len(p.Jobs))
	for _, j := range p.Jobs {
		id, err := addJob(ctx, q, c.RunID, j, called{parent: &c.JobID, repo: &w.Repo, sha: w.Sha, ref: w.Ref, secrets: p.secrets}, now)
		if err != nil {
			return false, err
		}
		keep = append(keep, id)
	}
	if err := q.ActionsCallStarted(ctx, db.ActionsCallStartedParams{Job: c.JobID, Keep: keep, Now: now}); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// EndCall finishes a call that never started: skipped, or failed for why.
func (s *Service) EndCall(ctx context.Context, job int64, why error) error {
	result, msg := "skipped", ""
	if why != nil {
		result, msg = "failure", why.Error()
	}
	_, err := s.q().ActionsCallFinish(ctx, db.ActionsCallFinishParams{Job: job, FromStatus: "queued", Result: result, Outputs: []byte("{}"),
		Error: msg, Now: s.now()})
	return err
}

// FinishCall finishes a call whose jobs all have, with its workflow's
// outputs.
func (s *Service) FinishCall(ctx context.Context, c *Call) error {
	rows, err := s.q().ActionsCallJobs(ctx, db.ActionsCallJobsParams{Job: c.JobID, Called: true})
	if err != nil {
		return err
	}
	rs := needResults(needRows(rows))
	result, msg := "skipped", ""
	rank := map[string]int{"skipped": 1, "success": 2, "cancelled": 3, "failure": 4}
	jobs := jobparser.JobOutputs{}
	for k, r := range rs {
		jobs[k] = r.Outputs
		if rank[r.Result] > rank[result] {
			result = r.Result
		}
	}
	exprs := map[string]string{}
	if err := json.Unmarshal(c.CallOutputs, &exprs); err != nil {
		return err
	}
	spec := &jobparser.WorkflowCallSpec{Outputs: map[string]jobparser.OutputSpec{}}
	for k, v := range exprs {
		spec.Outputs[k] = jobparser.OutputSpec{Value: v}
	}
	outs, err := jobparser.EvaluateWorkflowCallOutputs(spec, c.git, c.vars, nil, jobs)
	if err != nil {
		result, msg, outs = "failure", err.Error(), map[string]string{}
	}
	b, err := json.Marshal(outs)
	if err != nil {
		return err
	}
	_, err = s.q().ActionsCallFinish(ctx, db.ActionsCallFinishParams{Job: c.JobID, FromStatus: "running", Result: result, Outputs: b,
		Error: msg, Now: s.now()})
	return err
}
