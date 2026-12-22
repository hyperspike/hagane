package actions

import (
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
}

// Event is what happened, for matching workflows' on: against.
type Event struct {
	// Name is the GitHub event: push, pull_request or pull_request_target.
	Name string
	// Action is a pull_request's: opened, synchronize, reopened.
	Action string
	// Ref is the full ref: a push's, or a pull request's base branch.
	Ref string
	// Changed lists the paths the push or pull request changes; ok false
	// when that isn't known (a new branch, a diff too large), when paths
	// filters let it run.
	Changed func() (paths []string, ok bool, err error)
	// Git is the github context the workflows' expressions see.
	Git *model.GithubContext
}

// Planned is a workflow that matched an event: its jobs, or why it can't
// run (a run is still made, failed, so the mistake shows).
type Planned struct {
	Workflow string
	Name     string
	Jobs     []Job
	Err      error
}

// Plan matches each workflow against ev, and splits each that matches into
// its jobs (matrix expanded), for runners of class, with tokens as trust
// allows.
func Plan(wfs []Workflow, ev Event, class, trust string) ([]Planned, error) {
	var out []Planned
	for _, wf := range wfs {
		w, err := jobparser.ReadWorkflow(wf.Content)
		if err != nil {
			out = append(out, Planned{Workflow: wf.Path, Name: wf.Path, Err: err})
			continue
		}
		events, err := jobparser.ParseRawOn(&w.RawOn)
		if err != nil {
			out = append(out, Planned{Workflow: wf.Path, Name: workflowName(w.Name, wf.Path), Err: err})
			continue
		}
		matched := false
		for _, e := range events {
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
		p.Jobs, p.Err = jobsOf(wf.Content, ev.Git, class, trust)
		out = append(out, p)
	}
	return out, nil
}

func workflowName(name, file string) string {
	if name != "" {
		return name
	}
	return path.Base(file)
}

// jobsOf splits a workflow into single-job workflows.
func jobsOf(content []byte, git *model.GithubContext, class, trust string) ([]Job, error) {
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
			return nil, fmt.Errorf("job %s: reusable workflows (uses:) aren't supported yet", id)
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
		perms, err := JobPermissions(&swf.RawPermissions, &job.RawPermissions, trust)
		if err != nil {
			return nil, fmt.Errorf("job %s: %w", id, err)
		}
		jobs = append(jobs, Job{Key: key, Name: name, Payload: payload, RunsOn: job.RunsOn(), Class: class,
			Needs: job.Needs(), If: strings.TrimSpace(job.If.Value), Permissions: perms,
			IDToken: JobIDToken(&swf.RawPermissions, &job.RawPermissions, trust), Timeout: timeoutOf(job.TimeoutMinutes)})
	}
	if len(jobs) == 0 {
		return nil, fmt.Errorf("no jobs")
	}
	return jobs, checkNeeds(jobs)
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
	default:
		return false, nil
	}
	return pathFilter(acts, ev)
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
