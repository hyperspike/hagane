package actions

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"gitea.com/gitea/runner/act/model"

	"github.com/hyperspike/hagane/internal/actions/jobparser"
	"github.com/hyperspike/hagane/internal/actions/workflowpattern"
)

// WorkflowDirs are where workflows live; only the first that exists in a
// commit is read.
var WorkflowDirs = []string{".forgejo/workflows", ".gitea/workflows", ".github/workflows"}

// MaxWorkflowSize is the largest workflow file read.
const MaxWorkflowSize = 256 << 10

// IsWorkflowFile says whether a file in a workflow directory is a workflow.
func IsWorkflowFile(name string) bool {
	ext := path.Ext(name)
	return ext == ".yml" || ext == ".yaml"
}

// Workflow is a workflow file at a commit.
type Workflow struct {
	Path    string
	Content []byte
	// Required is a ruleset's required workflow (Path is its key): it
	// runs for every push and pull request it's required for, whatever its
	// on: says.
	Required bool `json:",omitempty"`
	// Lock is the workflow directory's lockfile at the commit, when it
	// has one (lockfile.go).
	Lock *Lockfile `json:",omitempty"`
	// LockKey is the workflow's path in Lock's repo, when that isn't
	// Path: a required workflow's.
	LockKey string `json:",omitempty"`
}

// Event is what happened, for matching workflows' on: against.
type Event struct {
	// Name is the GitHub event: push, pull_request, pull_request_target,
	// merge_group, release, issues, issue_comment, workflow_run,
	// repository_dispatch, create, delete, label, fork, check_run or
	// check_suite.
	Name string
	// Action is a pull_request's (opened, synchronize, reopened) or a
	// merge_group's (checks_requested), or a release's (published), or
	// what the types: of the others match.
	Action string
	// Types are the other types: names the event answers to: a release
	// published is GitHub's created and released, or prereleased, too.
	Types []string
	// Workflows are a workflow_run's: the finished (or started) run's
	// workflow, by the names workflows: may give it.
	Workflows []string
	// Ref is the full ref: a push's, or a pull request's or merge group's
	// base branch, or the branch a workflow_run's run was for.
	Ref string
	// Changed lists the paths the push or pull request changes; ok false
	// when that isn't known (a new branch, a diff too large), when paths
	// filters let it run.
	Changed func() (paths []string, ok bool, err error)
	// Git is the github context the workflows' expressions see.
	Git *model.GithubContext
	// Agent is an agent_task's agent, by login, for agents: filters.
	Agent string
	// LockRules are the workflow_lockfile rules for its runs.
	LockRules []LockRule
}

// Planned is a workflow that matched an event: its jobs, or why it can't
// run (a run is still made, failed, so the mistake shows).
type Planned struct {
	Workflow string
	Name     string
	// Concurrency is the workflow's concurrency: group, if any.
	Concurrency Concurrency
	Jobs        []Job
	Err         error
	// LockEvaluated are what evaluate-mode workflow_lockfile rules would
	// have stopped it for.
	LockEvaluated []LockProblem
}

// Plan matches each workflow against ev, and splits each that matches into
// its jobs (matrix expanded), for runners of class, with tokens as trust
// allows.
func Plan(wfs []Workflow, ev Event, class, trust string) ([]Planned, error) {
	return PlanGranted(wfs, ev, class, trust, Grants{})
}

// PlanGranted is Plan for a run g applies to (an agent run under a
// workflow_policy).
func PlanGranted(wfs []Workflow, ev Event, class, trust string, g Grants) ([]Planned, error) {
	var out []Planned
	for _, wf := range wfs {
		w, err := jobparser.ReadWorkflow(wf.Content)
		if err != nil {
			if !quiet(ev.Name) {
				out = append(out, Planned{Workflow: wf.Path, Name: wf.Path, Err: err})
			}
			continue
		}
		events, err := jobparser.ParseRawOn(&w.RawOn)
		if err != nil {
			if !quiet(ev.Name) {
				out = append(out, Planned{Workflow: wf.Path, Name: workflowName(w.Name, wf.Path), Err: err})
			}
			continue
		}
		matched := wf.Required
		for _, e := range events {
			if matched {
				break
			}
			ok, err := matches(e, ev)
			if err != nil {
				return nil, err
			}
			if ok {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		p := Planned{Workflow: wf.Path, Name: workflowName(w.Name, wf.Path)}
		// github.workflow is this workflow's name.
		var git *model.GithubContext
		if ev.Git != nil {
			g := *ev.Git
			g.Workflow = p.Name
			git = &g
		}
		if p.Concurrency, p.Err = concurrencyOf(w.RawConcurrency, "", nil, git); p.Err == nil {
			p.Jobs, p.Err = jobsOf(wf.Content, git, class, trust, g, nil)
		}
		if p.Err == nil {
			var lp *lockPlan
			if lp, p.LockEvaluated, p.Err = openLock(wf.Lock, cmp.Or(wf.LockKey, wf.Path), ev.LockRules); lp != nil {
				p.Err = lp.pinJobs(p.Jobs)
			}
			if p.Err != nil {
				p.Jobs = nil
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// quiet says a workflow that doesn't parse makes no failed run for event:
// the push that broke it made one already. A branch or tag's create comes
// with its push.
func quiet(event string) bool { return OnDefault(event) || event == "create" }

func workflowName(name, file string) string {
	if name != "" {
		return name
	}
	return path.Base(file)
}

// jobsOf splits a workflow into single-job workflows. held are the calling
// job's permissions, when the workflow is called.
func jobsOf(content []byte, git *model.GithubContext, class, trust string, g Grants, held *held) ([]Job, error) {
	opts := []jobparser.ParseOption{}
	if git != nil {
		opts = append(opts, jobparser.WithGitContext(git))
	}
	swfs, err := jobparser.Parse(content, opts...)
	if err != nil {
		return nil, err
	}
	var jobs []Job
	seen := map[string]bool{}
	for _, swf := range swfs {
		id, job := swf.Job()
		if job == nil {
			continue
		}
		if job.Uses != "" {
			if _, err := ParseUses(job.Uses); err != nil {
				return nil, fmt.Errorf("job %s: %w", id, err)
			}
			if _, _, err := jobparser.ParseCallerSecrets(job.RawSecrets); err != nil {
				return nil, fmt.Errorf("job %s: %w", id, err)
			}
		}
		payload, err := swf.Marshal()
		if err != nil {
			return nil, fmt.Errorf("job %s: %w", id, err)
		}
		// A matrix's jobs share their id (what needs: names), each with
		// its own name.
		key, name := id, job.Name
		if name == "" {
			name = id
		}
		if seen[key+"\x00"+name] {
			return nil, fmt.Errorf("job %s: two jobs are named %q", id, name)
		}
		seen[key+"\x00"+name] = true
		cc, err := concurrencyOf(job.RawConcurrency, id, job, git)
		if err != nil {
			return nil, fmt.Errorf("job %s: %w", id, err)
		}
		perms, err := GrantedPermissions(&swf.RawPermissions, &job.RawPermissions, trust, g)
		if err != nil {
			return nil, fmt.Errorf("job %s: %w", id, err)
		}
		idToken := GrantedIDToken(&swf.RawPermissions, &job.RawPermissions, trust, g)
		if held != nil {
			if perms, idToken, err = held.within(&swf.RawPermissions, &job.RawPermissions, perms, idToken); err != nil {
				return nil, fmt.Errorf("job %s: %w", id, err)
			}
		}
		j := Job{Key: key, Name: name, Payload: payload, RunsOn: job.RunsOn(), Class: class,
			Needs: job.Needs(), If: strings.TrimSpace(job.If.Value), Permissions: perms,
			IDToken: idToken, Timeout: timeoutOf(job.TimeoutMinutes), Concurrency: cc, FailFast: job.FailFast()}
		if j.Environment, j.EnvironmentURL, err = job.Environment(); err != nil {
			return nil, fmt.Errorf("job %s: %w", id, err)
		}
		if err := checkEnvironment(j.Environment); err != nil {
			return nil, fmt.Errorf("job %s: %w", id, err)
		}
		if strings.Contains(j.EnvironmentURL, "${{") || !strings.HasPrefix(j.EnvironmentURL, "https://") && !strings.HasPrefix(j.EnvironmentURL, "http://") {
			j.EnvironmentURL = "" // known only to the runner, or not a link the SPA should show
		}
		if job.Uses != "" {
			if j.Environment != "" {
				return nil, fmt.Errorf("job %s: a job that calls a workflow has no environment; give its jobs one", id)
			}
			j.Uses, j.RunsOn, j.Timeout = strings.TrimSpace(job.Uses), nil, 0 // Hagane's, not a runner's
		}
		jobs = append(jobs, j)
	}
	if len(jobs) == 0 {
		return nil, fmt.Errorf("no jobs")
	}
	return jobs, checkNeeds(jobs)
}

// checkEnvironment refuses an environment name the store can't keep:
// at most 255 characters, none a comma, backslash or control character,
// and not starting with a slash.
func checkEnvironment(name string) error {
	if name == "" {
		return nil
	}
	if len(name) > 255 || strings.HasPrefix(name, "/") || strings.ContainsAny(name, ",\\") ||
		strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return fmt.Errorf("environment %q isn't a name an environment can have (255 characters at most, no commas, backslashes or control characters)", name)
	}
	return nil
}

// checkNeeds refuses needs on jobs that don't exist, and cycles: either
// would leave jobs waiting for ever.
func checkNeeds(jobs []Job) error {
	needs := map[string][]string{}
	for _, j := range jobs {
		needs[j.Key] = j.Needs
	}
	for _, j := range jobs {
		for _, n := range j.Needs {
			if _, ok := needs[n]; !ok {
				return fmt.Errorf("job %s needs %s, which isn't a job", j.Key, n)
			}
		}
	}
	const (
		visiting = 1
		done     = 2
	)
	state := map[string]int{}
	var visit func(k string, path []string) error
	visit = func(k string, path []string) error {
		switch state[k] {
		case visiting:
			return fmt.Errorf("jobs need each other: %s", strings.Join(append(path, k), " → "))
		case done:
			return nil
		}
		state[k] = visiting
		for _, n := range needs[k] {
			if err := visit(n, append(path, k)); err != nil {
				return err
			}
		}
		state[k] = done
		return nil
	}
	keys := slices.Sorted(maps.Keys(needs))
	for _, k := range keys {
		if err := visit(k, nil); err != nil {
			return err
		}
	}
	return nil
}

// matches says whether ev triggers e, with GitHub's filter semantics: for
// a push, branches and tags filters pick the refs (a workflow with only
// tags filters runs on no branch, and the other way round) and paths
// filters only apply to branches; for a pull request, branches filters
// match its base, and types its action (opened, synchronize and reopened
// by default).
func matches(e *jobparser.Event, ev Event) (bool, error) {
	if e.Name != ev.Name {
		return false, nil
	}
	acts := e.Acts()
	branch, isBranch := strings.CutPrefix(ev.Ref, "refs/heads/")
	tag, isTag := strings.CutPrefix(ev.Ref, "refs/tags/")
	_, hasB := acts["branches"]
	_, hasBI := acts["branches-ignore"]
	_, hasT := acts["tags"]
	_, hasTI := acts["tags-ignore"]
	switch ev.Name {
	case "schedule", "workflow_dispatch":
		// No filters: the schedule's or the dispatch's workflow is the one
		// asked for.
		return true, nil
	case "create", "delete", "fork":
		// No filters, as on GitHub: a workflow sees the ref in
		// github.event.ref and ref_type, and decides with if:.
		return true, nil
	case "push":
		switch {
		case isBranch && (hasT || hasTI) && !(hasB || hasBI):
			return false, nil
		case isTag && (hasB || hasBI) && !(hasT || hasTI):
			return false, nil
		}
		if isBranch && !refFilter(acts, "branches", branch) {
			return false, nil
		}
		if isTag && !refFilter(acts, "tags", tag) {
			return false, nil
		}
		if isTag {
			return true, nil
		}
	case "pull_request", "pull_request_target":
		types := acts["types"]
		if len(types) == 0 {
			types = []string{"opened", "synchronize", "reopened"}
		}
		if !slices.Contains(types, ev.Action) {
			return false, nil
		}
		if !refFilter(acts, "branches", branch) {
			return false, nil
		}
	case "merge_group":
		// No paths filters, as on GitHub: the queue waits for the checks.
		if types := acts["types"]; len(types) > 0 && !slices.Contains(types, ev.Action) {
			return false, nil
		}
		return refFilter(acts, "branches", branch), nil
	case "release":
		types := acts["types"]
		return len(types) == 0 || slices.ContainsFunc(types, func(t string) bool { return t == ev.Action || slices.Contains(ev.Types, t) }), nil
	case "agent_task":
		// agents: narrows it to some agents' tasks (00155); without it,
		// every agent's.
		agents := acts["agents"]
		return len(agents) == 0 || slices.ContainsFunc(agents, func(a string) bool { return strings.EqualFold(a, ev.Agent) }), nil
	case "issues", "issue_comment", "repository_dispatch", "label", "check_run", "check_suite":
		types := acts["types"]
		return len(types) == 0 || slices.Contains(types, ev.Action), nil
	case "workflow_run":
		// workflows: is required, as on GitHub: without it a workflow would
		// run for every run, its own included.
		if types := acts["types"]; len(types) > 0 && !slices.Contains(types, ev.Action) {
			return false, nil
		}
		if !slices.ContainsFunc(acts["workflows"], func(w string) bool { return slices.Contains(ev.Workflows, w) }) {
			return false, nil
		}
		return refFilter(acts, "branches", branch), nil
	default:
		return false, nil
	}
	return pathFilter(acts, ev)
}

// OnDefault says event runs the default branch's workflows, at its tip,
// for something that isn't a change to the repo's code. A workflow that
// doesn't parse makes no failed run for one: the push that broke it did,
// and there may be many of these.
func OnDefault(event string) bool {
	if event == "agent_task" {
		return true
	}
	switch event {
	case "issues", "issue_comment", "workflow_run", "repository_dispatch", "delete", "label", "fork", "check_run", "check_suite":
		return true
	}
	return false
}

// Listens are the events the workflows that parse run on.
func Listens(wfs []Workflow) map[string]bool {
	out := map[string]bool{}
	for _, wf := range wfs {
		w, err := jobparser.ReadWorkflow(wf.Content)
		if err != nil {
			continue
		}
		events, err := jobparser.ParseRawOn(&w.RawOn)
		if err != nil {
			continue
		}
		for _, e := range events {
			out[e.Name] = true
		}
	}
	return out
}

// refFilter applies a kind's include and -ignore filters to name.
func refFilter(acts map[string][]string, kind, name string) bool {
	if inc, ok := acts[kind]; ok {
		ps, err := workflowpattern.CompilePatterns(inc...)
		if err != nil || workflowpattern.Skip(ps, []string{name}) {
			return false
		}
	}
	if exc, ok := acts[kind+"-ignore"]; ok {
		ps, err := workflowpattern.CompilePatterns(exc...)
		if err != nil || workflowpattern.Filter(ps, []string{name}) {
			return false
		}
	}
	return true
}

func pathFilter(acts map[string][]string, ev Event) (bool, error) {
	inc, hasInc := acts["paths"]
	exc, hasExc := acts["paths-ignore"]
	if !hasInc && !hasExc {
		return true, nil
	}
	if ev.Changed == nil {
		return true, nil
	}
	files, ok, err := ev.Changed()
	if err != nil {
		return false, err
	}
	if !ok {
		return true, nil
	}
	if hasInc {
		ps, err := workflowpattern.CompilePatterns(inc...)
		if err != nil || workflowpattern.Skip(ps, files) {
			return false, nil
		}
	}
	if hasExc {
		ps, err := workflowpattern.CompilePatterns(exc...)
		if err != nil || workflowpattern.Filter(ps, files) {
			return false, nil
		}
	}
	return true, nil
}

// timeoutOf is a job's timeout-minutes: MaxTimeout when it's unset, an
// expression (which only the runner can evaluate), or out of range.
func timeoutOf(v string) int {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 1 || n > MaxTimeout {
		return MaxTimeout
	}
	return n
}

// Concurrency is a workflow's or job's concurrency: (§7): at most one run
// or job of a repo's group runs, and one waits; a newer one cancels the
// one waiting, and with CancelInProgress the one running too.
type Concurrency struct {
	Group            string
	CancelInProgress bool
}

// MaxGroup is the longest concurrency group, as on GitHub.
const MaxGroup = 400

// concurrencyOf evaluates rc (nil: none) with the github context, and the
// job's matrix when it's a job's. It's evaluated when the run is planned,
// so needs' outputs (and vars) read as empty.
func concurrencyOf(rc *model.RawConcurrency, id string, job *jobparser.Job, git *model.GithubContext) (Concurrency, error) {
	if rc == nil || (rc.Group == "" && rc.RawExpression == "") {
		return Concurrency{}, nil
	}
	// The interpreter looks the job up among the results; a workflow's
	// concurrency is evaluated as a job of no needs.
	var needs []string
	if job != nil {
		needs = job.Needs()
	}
	if id == "" {
		id = "__workflow"
	}
	results := map[string]*jobparser.JobResult{id: {Needs: needs}}
	group, cancel, err := jobparser.EvaluateConcurrency(rc, id, job, gitMap(git), results, nil, nil)
	if err != nil {
		return Concurrency{}, fmt.Errorf("concurrency: %w", err)
	}
	group = strings.TrimSpace(group)
	if len(group) > MaxGroup {
		return Concurrency{}, fmt.Errorf("concurrency: the group is longer than %d bytes", MaxGroup)
	}
	return Concurrency{Group: group, CancelInProgress: cancel && group != ""}, nil
}

// gitMap is the github context as EvaluateConcurrency takes it.
func gitMap(g *model.GithubContext) map[string]any {
	if g == nil {
		return map[string]any{}
	}
	return map[string]any{"workflow": g.Workflow, "run_id": g.RunID, "run_number": g.RunNumber, "actor": g.Actor,
		"repository": g.Repository, "event_name": g.EventName, "sha": g.Sha, "ref": g.Ref, "ref_name": g.RefName,
		"ref_type": g.RefType, "head_ref": g.HeadRef, "base_ref": g.BaseRef, "job": g.Job,
		"repository_owner": g.RepositoryOwner, "event": g.Event}
}
