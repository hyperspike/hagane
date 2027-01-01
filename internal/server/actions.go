package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"gitea.com/gitea/runner/act/model"
	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/cache"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/wake"
)

// The Actions trigger worker (S4 A2): it reads the event outbox and runs
// the workflows that pushes and pull requests trigger. An event handled
// twice (a crash before the cursor moved) makes nothing twice: each run
// has a trigger key.

// RunActions triggers workflows until ctx ends, every interval.
//
// Events and reusable workflows' calls wake it (wake.Events, wake.Actions);
// schedules don't, so it ticks by the next minute too, when a schedule may
// come due.
func (s *Server) RunActions(ctx context.Context, svc *actions.Service, every time.Duration) {
	p := s.wake.Subscribe(wake.Events, wake.Actions)
	for {
		if err := metrics.Run(ctx, "actions_trigger", func(ctx context.Context) error { return s.TriggerActions(ctx, svc) }); err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("actions: triggering", "err", err)
		}
		if err := metrics.Run(ctx, "actions_schedules", func(ctx context.Context) error { return s.FireSchedules(ctx, svc) }); err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("actions: schedules", "err", err)
		}
		if err := metrics.Run(ctx, "actions_calls", func(ctx context.Context) error { return s.ExpandCalls(ctx, svc) }); err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("actions: called workflows", "err", err)
		}
		if !p.WaitBy(ctx, every, time.Now().Truncate(time.Minute).Add(time.Minute+time.Second)) {
			return
		}
	}
}

// TriggerActions handles the outbox's events since the cursor, until it
// has caught up. An enterprise whose event fails (gitdb down) stops there,
// to be tried again; the others go on.
func (s *Server) TriggerActions(ctx context.Context, svc *actions.Service) error {
	for {
		evs, err := s.store.Queries().ActionsEvents(ctx, 200)
		if err != nil {
			return err
		}
		if len(evs) == 0 {
			return nil
		}
		failed := map[uuid.UUID]bool{}
		upto := map[uuid.UUID]int64{}
		var firstErr error
		for _, ev := range evs {
			if failed[ev.EnterpriseID] {
				continue
			}
			if err := s.triggerEvent(ctx, svc, ev); err != nil {
				failed[ev.EnterpriseID] = true
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			upto[ev.EnterpriseID] = ev.Seq
		}
		for eid, seq := range upto {
			if err := s.store.Queries().ActionsAdvance(ctx, db.ActionsAdvanceParams{Enterprise: eid, Upto: seq}); err != nil {
				return err
			}
		}
		if firstErr != nil {
			return firstErr
		}
	}
}

// trigger is an event Actions runs workflows for.
type trigger struct {
	event, action string
	types         []string // other names for action, a release's
	ref, sha      string
	before        string // a push's old tip, a pull request's base
	number        int64
	headRef       string
	baseRef       string
	fork          bool   // a pull request from another repo of the network
	onto          string // a merge group's base, as a full ref
	// workflow is the only workflow a schedule or a dispatch runs; nonce
	// tells its runs apart (the fire time, the dispatch's event).
	workflow, nonce string
	// names are the workflow a workflow_run is about, chain how deep the
	// run it triggers is, and filterRef the branch its branches: match.
	names     []string
	chain     int
	filterRef string
	payload   map[string]any // github.event
	// pull is a pull request as hagane_actions_pull reads it, when that's
	// how its trigger was found; author is its author, whose trust a
	// fork's runs take when someone else labeled or edited it.
	pull   *actionsPull
	author uuid.UUID
	// agent is an agent_task's agent; started, when set, takes the id of
	// the one run made (the first workflow that matches, by path).
	agent   string
	started *int64
	// byJob is a pull request a job opened or moved with its own token:
	// its pull_request runs wait for approval, as on GitHub, and nothing
	// else runs for it.
	byJob bool
}

func (s *Server) triggerEvent(ctx context.Context, svc *actions.Service, ev db.ActionsEventsRow) error {
	if ev.RepoID == uuid.Nil {
		return nil // not a repo's
	}
	if ev.Type == "repo.forked" {
		if ev.ActorID == uuid.Nil {
			return nil
		}
		return s.triggerFork(ctx, svc, ev) // the fork's event, the source's run
	}
	if ev.GitdbID == 0 && ev.DefaultBranch == "" {
		return nil // the repo is gone or archived
	}
	if ev.Type == "merge_group.checks_requested" {
		return s.triggerMergeGroup(ctx, svc, ev) // Hagane's, for those who queued
	}
	if strings.HasPrefix(ev.Type, "workflow_run.") {
		return s.triggerWorkflowRun(ctx, svc, ev) // for whoever that run was for
	}
	if ev.ActorID == uuid.Nil {
		return nil // Hagane itself, for no one: nothing runs
	}
	var ts []trigger
	switch ev.Type {
	case "repository.dispatched":
		return s.triggerDispatch(ctx, svc, ev)
	case "push.created", "push.updated":
		var p struct{ Ref, Before, After string }
		if err := json.Unmarshal(ev.Payload, &p); err != nil || p.After == "" {
			return nil
		}
		if !strings.HasPrefix(p.Ref, "refs/heads/") && !strings.HasPrefix(p.Ref, "refs/tags/") {
			return nil
		}
		if job, err := s.byJob(ctx, ev); err != nil || job {
			return s.jobPushed(ctx, ev, err, p.Ref, p.After)
		}
		ts = []trigger{{event: "push", ref: p.Ref, sha: p.After, before: p.Before}}
		// A new branch or tag is a push, and then a create, as on GitHub.
		if ev.Type == "push.created" {
			t, ok, err := s.createTrigger(ctx, ev, p.Ref, p.After)
			if err != nil {
				return err
			}
			if ok {
				ts = append(ts, t)
			}
		}
	case "push.deleted":
		return s.triggerDelete(ctx, svc, ev)
	case "pull.merged":
		// Hagane merges as itself, so the merge's push event has no actor;
		// the merge's own event carries the push, for the merger (00068).
		// A merge pushed by someone outside Hagane has none: its push ran.
		var p struct {
			Push *struct{ Ref, Before, After string }
		}
		if err := json.Unmarshal(ev.Payload, &p); err != nil || p.Push == nil || p.Push.After == "" ||
			!strings.HasPrefix(p.Push.Ref, "refs/heads/") {
			return nil
		}
		if job, err := s.byJob(ctx, ev); err != nil || job {
			return s.jobPushed(ctx, ev, err, p.Push.Ref, p.Push.After)
		}
		ts = []trigger{{event: "push", ref: p.Push.Ref, sha: p.Push.After, before: p.Push.Before}}
	case "pull.opened", "pull.synchronize", "pull.reopened":
		var p struct {
			Pull api.Pull `json:"pull"`
		}
		if err := json.Unmarshal(ev.Payload, &p); err != nil || p.Pull.Head.Sha == "" {
			return nil
		}
		job, err := s.byJob(ctx, ev)
		if err != nil {
			return err
		}
		ts = []trigger{{event: "pull_request", action: strings.TrimPrefix(ev.Type, "pull."), ref: "refs/heads/" + p.Pull.Head.Ref,
			sha: p.Pull.Head.Sha, before: p.Pull.Base.Sha, number: p.Pull.Number, headRef: p.Pull.Head.Ref, baseRef: p.Pull.Base.Ref,
			byJob: job}}
	case "pull.edited", "pull.ready_for_review", "pull.converted_to_draft", "issue.labeled", "issue.unlabeled":
		// pull_request's other types, which run only where a workflow's
		// types: names them (detect.go). A label on a pull request is an
		// issue event, as its conversation is an issue; GitHub's is a
		// pull_request event, as here.
		t, isPull, err := s.pullChanged(ctx, ev)
		switch {
		case err != nil:
			return err
		case !isPull:
			return s.triggerIssue(ctx, svc, ev) // an issue's label
		case t == nil:
			return nil
		}
		ts = []trigger{*t}
	case "release.published":
		var p struct {
			Release api.Release `json:"release"`
		}
		if err := json.Unmarshal(ev.Payload, &p); err != nil || p.Release.CommitId == "" {
			return nil
		}
		if job, err := s.byJob(ctx, ev); err != nil || job {
			return err
		}
		ts = []trigger{releaseTrigger(p.Release)}
	case "workflow.dispatched":
		var p struct {
			Workflow, Ref, Sha string
			Inputs             map[string]string
		}
		if err := json.Unmarshal(ev.Payload, &p); err != nil || p.Workflow == "" || p.Sha == "" {
			return nil
		}
		ts = []trigger{{event: "workflow_dispatch", ref: p.Ref, sha: p.Sha, workflow: p.Workflow,
			nonce: strconv.FormatInt(ev.Seq, 10), payload: map[string]any{"inputs": p.Inputs, "ref": p.Ref, "workflow": p.Workflow}}}
	default:
		if ev.Type == "agent_task.queued" {
			return s.triggerAgentTask(ctx, svc, ev)
		}
		if strings.HasPrefix(ev.Type, "issue.") || strings.HasPrefix(ev.Type, "issue_comment.") {
			return s.triggerIssue(ctx, svc, ev)
		}
		if strings.HasPrefix(ev.Type, "label.") {
			return s.triggerLabel(ctx, svc, ev)
		}
		if strings.HasPrefix(ev.Type, "check_run.") || strings.HasPrefix(ev.Type, "check_suite.") {
			return s.triggerCheck(ctx, svc, ev)
		}
		return nil
	}
	key := RepoKey{ID: ev.RepoID.String(), GitdbID: ev.GitdbID}
	ctx = AsService(ctx)

	defaultTip := s.lazyTip(ctx, key, ev.DefaultBranch)
	// Who the actor is here, and whether a pull request is a fork's, come
	// from the database: an event's payload doesn't decide trust.
	a, err := s.store.Queries().ActionsActor(ctx, db.ActionsActorParams{Repo: ev.RepoID, Actor: ev.ActorID, Number: ts[0].number})
	if err != nil {
		return err
	}
	who := actions.Actor{Kind: ev.ActorKind, Writes: a.Writes, Trusted: a.Trusted}
	trustee := ev.ActorID // whose trust a fork's pull request runs with
	if t := ts[0]; t.author != uuid.Nil && t.author != ev.ActorID && a.Fork {
		// A label, an edit or a draft's change by someone who may write
		// doesn't vouch for a fork's head: its runs take its author's
		// trust, as its pushes' do.
		b, err := s.store.Queries().ActionsActor(ctx, db.ActionsActorParams{Repo: ev.RepoID, Actor: t.author, Number: t.number})
		if err != nil {
			return err
		}
		who.Writes, who.Trusted, trustee = b.Writes, b.Trusted, t.author
	}
	if ts[0].event == "push" && ts[0].ref == "refs/heads/"+ev.DefaultBranch {
		if err := s.rebuildSchedules(ctx, key, ev, ts[0].sha); err != nil {
			return err
		}
	}
	if ts[0].number != 0 {
		t := &ts[0]
		t.fork = a.Fork
		// Every pull request runs at its head's mirror in the base, as on
		// Forgejo and GitHub: forgejo-runner write-isolates the cache of a
		// pull_request job by that ref (and fails one with any other). A
		// fork's head is mirrored when it's read; a same-repo head here.
		t.ref = pullRef(t.number)
		if t.payload, err = s.pullPayload(ctx, ev, *t); err != nil {
			return err
		}
		if !t.fork {
			if err := s.mirrorRef(ctx, key, t.number, key, t.before, t.sha); err != nil {
				return err
			}
		}
		if !t.byJob { // GitHub's exception is pull_request's alone
			target := *t
			target.event = "pull_request_target"
			ts = append(ts, target)
		}
		// workflow_policy's fork_approval: first_time trusts a fork's poster
		// once a pull request of theirs has merged here.
		if t.fork && !who.Writes && !who.Trusted && trustee != uuid.Nil {
			pol, err := s.runPolicy(ctx, ev.RepoID, ev.DefaultBranch, "refs/heads/"+t.baseRef)
			if err != nil {
				return err
			}
			if pol.ForkApproval == "first_time" {
				if who.Trusted, err = s.store.Queries().ActionsContributed(ctx, db.ActionsContributedParams{Repo: ev.RepoID,
					Actor: trustee}); err != nil {
					return err
				}
			}
		}
	}
	for _, t := range ts {
		if err := s.triggerRuns(ctx, svc, ev, key, t, actions.Trust(t.event, t.fork, who), defaultTip); err != nil {
			return err
		}
	}
	return nil
}

// lazyTip reads branch's tip once, when it's first asked for: "" when
// there's no such branch.
func (s *Server) lazyTip(ctx context.Context, key RepoKey, branch string) func() (string, error) {
	var tip string
	return func() (string, error) {
		if tip == "" {
			t, ok, err := s.git.Branch(ctx, key, branch)
			if err != nil || !ok {
				return "", err
			}
			tip = t
		}
		return tip, nil
	}
}

// triggerMergeGroup runs the merge_group workflows for a merge queue's
// new batch, on each candidate still being tested: the queue wants the
// required checks on every one. Who each run is for, and so its trust,
// comes from the queue (hagane_actions_merge_group): whoever queued the
// entry, as the push its landing makes is theirs.
func (s *Server) triggerMergeGroup(ctx context.Context, svc *actions.Service, ev db.ActionsEventsRow) error {
	var p struct {
		BaseRef    string `json:"base_ref"`
		BaseSha    string `json:"base_sha"`
		Candidates []struct{ Sha string }
	}
	if err := json.Unmarshal(ev.Payload, &p); err != nil || p.BaseRef == "" {
		return nil
	}
	shas := make([]string, len(p.Candidates))
	for i, c := range p.Candidates {
		shas[i] = c.Sha
	}
	rows, err := s.store.Queries().ActionsMergeGroup(ctx, db.ActionsMergeGroupParams{Repo: ev.RepoID, Base: p.BaseRef, Shas: shas})
	if err != nil {
		return err
	}
	key := RepoKey{ID: ev.RepoID.String(), GitdbID: ev.GitdbID}
	ctx = AsService(ctx)
	tip := s.lazyTip(ctx, key, ev.DefaultBranch)
	for _, r := range rows {
		ev.ActorID, ev.ActorKind = r.ActorID, r.ActorKind
		t := trigger{event: "merge_group", action: "checks_requested", ref: r.Ref, sha: r.Sha, before: p.BaseSha, onto: fullRef(p.BaseRef),
			payload: map[string]any{"action": "checks_requested", "merge_group": map[string]any{"head_sha": r.Sha, "head_ref": r.Ref,
				"base_sha": p.BaseSha, "base_ref": fullRef(p.BaseRef)}}}
		if err := s.triggerRuns(ctx, svc, ev, key, t, actions.Trust(t.event, false, actions.Actor{Kind: r.ActorKind}), tip); err != nil {
			return err
		}
	}
	return nil
}

// triggerRuns makes the runs t triggers, with trust d.
func (s *Server) triggerRuns(ctx context.Context, svc *actions.Service, ev db.ActionsEventsRow, key RepoKey, t trigger,
	d actions.Decision, defaultTip func() (string, error)) error {
	var source string
	switch d.From {
	case actions.FromHead:
		source = t.sha
	case actions.FromBase:
		source = t.before
		if source == "" {
			b, ok, err := s.git.Branch(ctx, key, t.baseRef)
			if err != nil || !ok {
				return err
			}
			source = b
		}
	case actions.FromDefault:
		tip, err := defaultTip()
		if err != nil || tip == "" {
			return err // no default branch: nothing runs
		}
		source = tip
	}
	// pull_request_target runs as the base: the default branch's tip is
	// its commit, so checking out by default checks out no one's change.
	ref, sha := t.ref, t.sha
	if t.event == "pull_request_target" {
		ref, sha = "refs/heads/"+ev.DefaultBranch, source
	}
	wfs, err := s.readWorkflows(ctx, key, source)
	if err != nil {
		return err
	}
	if wfs, err = s.enabledWorkflows(ctx, ev.RepoID, wfs, t.workflow); err != nil {
		return err
	}
	matchRef := t.ref
	if t.number != 0 {
		matchRef = "refs/heads/" + t.baseRef
	}
	if t.onto != "" {
		matchRef = t.onto
	}
	// The rulesets' required workflows, read from their own repos, on
	// every push, pull request and merge group: the repo's files don't
	// decide them.
	changes := t.event == "push" || t.event == "pull_request" || t.event == "merge_group"
	var required []requiredWorkflow
	if changes {
		if required, err = s.requiredWorkflows(ctx, ev, matchRef); err != nil {
			return err
		}
		for _, rw := range required {
			if rw.err == nil {
				wfs = append(wfs, actions.Workflow{Path: rw.key, Content: rw.content, Required: true, Lock: rw.lock, LockKey: rw.path})
			}
		}
	}
	if len(wfs) == 0 && len(required) == 0 {
		return nil
	}
	gh := &model.GithubContext{Event: map[string]any{}, EventName: t.event, Ref: ref, Sha: sha, HeadRef: t.headRef, BaseRef: t.baseRef}
	switch {
	case strings.HasPrefix(ref, "refs/heads/"):
		gh.RefName, gh.RefType = strings.TrimPrefix(ref, "refs/heads/"), "branch"
	case strings.HasPrefix(ref, "refs/tags/"):
		gh.RefName, gh.RefType = strings.TrimPrefix(ref, "refs/tags/"), "tag"
	case strings.HasPrefix(ref, "refs/pull/"):
		gh.RefName = strings.TrimPrefix(ref, "refs/pull/") // as GitHub has it: N/merge
	}
	if t.payload != nil {
		gh.Event = t.payload
	}
	changed := func() ([]string, bool, error) { return s.changedPaths(ctx, key, t) }
	// An agent's run, under the workflow_policy of the rulesets for its
	// ref (a pull request's base): what it may hold, and whether it waits.
	var grants actions.Grants
	var pol rules.PolicyParams
	approval := false
	if d.Trust == "agent" {
		var err error
		if pol, err = s.runPolicy(ctx, ev.RepoID, ev.DefaultBranch, matchRef); err != nil {
			return err
		}
		for _, k := range slices.Sorted(maps.Keys(pol.AgentPermissions)) {
			if pol.AgentPermissions[k] == "write" {
				grants.Write = append(grants.Write, k)
			}
		}
		grants.OIDC = pol.AgentOIDC
		if pol.AgentApproval != "" && pol.AgentApproval != "never" {
			var files []string
			known := true
			if changes {
				if files, known, err = changed(); err != nil {
					return err
				}
			}
			tier := ""
			if pol.AgentApproval == "tier" && t.event == "pull_request" {
				tier = s.runTier(ctx, ev.RepoID, key, ev.DefaultBranch, t)
			}
			approval = pol.NeedsApproval(files, known, tier)
		}
	}
	if t.byJob {
		// A job's own pull request waits for someone who may approve it.
		if d.Trust != "agent" {
			return nil // the Actions bot's runs are agent runs: no other way to hold one
		}
		approval = true
	}
	filterRef := matchRef
	if t.filterRef != "" {
		filterRef = t.filterRef
	}
	locks, err := s.lockRules(ctx, ev.RepoID, ev.DefaultBranch, matchRef)
	if err != nil {
		return err
	}
	planned, err := actions.PlanGranted(wfs, actions.Event{Name: t.event, Action: t.action, Types: t.types, Workflows: t.names, Ref: filterRef, Git: gh,
		Changed: changed, Agent: t.agent, LockRules: locks}, d.Class, d.Trust, grants)
	if err != nil {
		return err
	}
	sources := map[string]string{}
	for _, rw := range required {
		if rw.err != nil {
			// Its run fails, so the merge it gates stays blocked, and why shows.
			planned = append(planned, actions.Planned{Workflow: rw.key, Name: rw.key, Err: rw.err})
		}
		sources[rw.key] = rw.sha
	}
	for _, p := range planned {
		src := source
		if s, ok := sources[p.Workflow]; ok && s != "" {
			src = s // the required workflow's own commit
		}
		run := actions.Run{Repo: ev.RepoID, Workflow: p.Workflow, Name: p.Name, Event: t.event, Ref: ref, Sha: sha,
			Source: src, Actor: &ev.ActorID, Trust: d.Trust, Jobs: p.Jobs, Concurrency: p.Concurrency, Payload: gh.Event,
			Approval: approval, Grants: grants.Perms(), OIDC: grants.OIDC, Chain: t.chain,
			AgentInputs: pol.AgentInputsFor(p.Workflow),
			TriggerKey: strings.Join([]string{t.event, t.action, strconv.FormatInt(t.number, 10), t.ref, t.sha, p.Workflow, t.nonce}, ":")}
		if ev.ActorID == uuid.Nil {
			run.Actor = nil
		}
		if p.Err != nil {
			run.Err = p.Err.Error()
		}
		id, n, err := svc.Enqueue(ctx, run)
		if err != nil {
			return err
		}
		if id != 0 {
			slog.InfoContext(ctx, "actions: run", "repo", ev.RepoID, "run", n, "workflow", p.Workflow, "event", t.event,
				"trust", d.Trust, "jobs", len(p.Jobs))
			// What an evaluate-mode workflow_lockfile rule would have
			// stopped, recorded as other rules' would-be refusals are.
			for _, lp := range p.LockEvaluated {
				rid, err := uuid.Parse(lp.RulesetID)
				if err != nil {
					continue
				}
				if err := s.store.Queries().ActionsLockfileEvaluated(ctx, db.ActionsLockfileEvaluatedParams{Run: id, Ruleset: rid,
					Workflow: p.Workflow, Why: lp.Error(), Now: s.now()}); err != nil {
					return err
				}
			}
		}
		if t.started != nil {
			*t.started = id
			break
		}
	}
	return nil
}

// lockRules are the workflow_lockfile rules for repo's runs on ref.
func (s *Server) lockRules(ctx context.Context, repo uuid.UUID, defaultBranch, ref string) ([]actions.LockRule, error) {
	qs := s.store.Queries()
	name, err := qs.ActionsRepoName(ctx, repo)
	if err != nil {
		return nil, err
	}
	rows, err := qs.RepoRulesets(ctx, repo)
	if err != nil {
		return nil, err
	}
	return actions.LockRulesOf(rules.Lockfiles(repoRulesets(rows), rules.Repo{Name: name, DefaultBranch: defaultBranch}, ref)), nil
}

// workflowsKind is the workflow files at a commit. Each caller gets its
// own copy, since some add to it.
var workflowsKind = cache.JSON[[]actions.Workflow]("workflows", 2, 24*time.Hour)

// readWorkflows reads the workflows at commit, from the first workflow
// directory there is: cached when commit is a commit id.
func (s *Server) readWorkflows(ctx context.Context, key RepoKey, commit string) ([]actions.Workflow, error) {
	if !commitID.MatchString(commit) {
		return s.loadWorkflows(ctx, key, commit)
	}
	return cache.Get(ctx, s.results, workflowsKind, fmt.Sprintf("%d:%s", key.GitdbID, commit), func(ctx context.Context) ([]actions.Workflow, error) {
		return s.loadWorkflows(ctx, key, commit)
	})
}

// loadWorkflows is readWorkflows, from gitdb.
func (s *Server) loadWorkflows(ctx context.Context, key RepoKey, commit string) ([]actions.Workflow, error) {
	for _, dir := range actions.WorkflowDirs {
		tv, _, err := s.git.TreeView(ctx, key, commit, dir, "", 200, false)
		if isNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var out []actions.Workflow
		var lock *actions.Lockfile
		for _, e := range tv.Entries {
			if e.Mode != api.TreeEntryModeN040000 && e.Name == actions.LockfileName {
				if lock, err = s.readLockfile(ctx, key, commit, e.Path); err != nil {
					return nil, err
				}
			}
		}
		for _, e := range tv.Entries {
			if e.Mode == api.TreeEntryModeN040000 || !actions.IsWorkflowFile(e.Name) {
				continue
			}
			if e.Size > actions.MaxWorkflowSize {
				out = append(out, actions.Workflow{Path: e.Path, Content: []byte("too large: over 256 KiB")})
				continue
			}
			r, _, _, err := s.git.RawBlob(ctx, key, commit, e.Path)
			if err != nil {
				return nil, err
			}
			b, err := io.ReadAll(io.LimitReader(r, actions.MaxWorkflowSize+1))
			if err != nil {
				return nil, err
			}
			out = append(out, actions.Workflow{Path: e.Path, Content: b, Lock: lock})
		}
		return out, nil
	}
	return nil, nil
}

// readLockfile reads the workflow lockfile at path (actions.LockfileName in
// a workflow directory) at commit: nil when there's none. One over the
// parser's limit is read to just past it, so the run says it's too large.
func (s *Server) readLockfile(ctx context.Context, key RepoKey, commit, path string) (*actions.Lockfile, error) {
	r, _, _, err := s.git.RawBlob(ctx, key, commit, path)
	if isNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(r, actions.MaxLockfileSize+1))
	if err != nil {
		return nil, err
	}
	return &actions.Lockfile{Path: path, Content: b}, nil
}

// changedPaths are what a push or pull request changes, when known: not
// for a new branch, nor a diff too large to list.
func (s *Server) changedPaths(ctx context.Context, key RepoKey, t trigger) ([]string, bool, error) {
	if t.before == "" || strings.Trim(t.before, "0") == "" {
		return nil, false, nil
	}
	cv, _, err := s.git.CompareView(ctx, key, t.before, t.sha, t.event == "pull_request", false)
	if err != nil {
		return nil, false, err
	}
	if cv.CommitsTruncated {
		return nil, false, nil
	}
	paths := make([]string, len(cv.Files))
	for i, f := range cv.Files {
		paths[i] = f.Path
	}
	return paths, true, nil
}

// enabledWorkflows are wfs less the repo's disabled workflows; only the
// one named when only is set.
func (s *Server) enabledWorkflows(ctx context.Context, repo uuid.UUID, wfs []actions.Workflow, only string) ([]actions.Workflow, error) {
	off, err := s.store.Queries().ActionsDisabled(ctx, repo)
	if err != nil {
		return nil, err
	}
	out := wfs[:0:0]
	for _, w := range wfs {
		if !slices.Contains(off, w.Path) && (only == "" || w.Path == only) {
			out = append(out, w)
		}
	}
	return out, nil
}

// rebuildSchedules replaces the repo's schedules with the default
// branch's, now at sha (pushed by ev's actor).
func (s *Server) rebuildSchedules(ctx context.Context, key RepoKey, ev db.ActionsEventsRow, sha string) error {
	wfs, err := s.readWorkflows(ctx, key, sha)
	if err != nil {
		return err
	}
	now := s.now()
	var paths, crons []string
	var nexts []time.Time
	for _, sc := range actions.Schedules(wfs) {
		n, err := actions.NextRun(sc.Cron, now)
		if err != nil {
			continue
		}
		paths, crons, nexts = append(paths, sc.Workflow), append(crons, sc.Cron), append(nexts, n)
	}
	actor := &ev.ActorID
	_, err = s.store.Queries().ActionsSchedulesSet(ctx, db.ActionsSchedulesSetParams{Repo: ev.RepoID, Sha: sha, Actor: actor,
		Workflows: orNone(paths), Crons: orNone(crons), Nexts: orNoneT(nexts)})
	return err
}

func orNone(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func orNoneT(v []time.Time) []time.Time {
	if v == nil {
		return []time.Time{}
	}
	return v
}

// FireSchedules runs the schedules due now: each as the default branch's
// tip when it was last pushed, for whoever pushed it, with default trust
// (an agent's push, agent trust). A schedule missed while Hagane was down
// fires once, then keeps its cron.
func (s *Server) FireSchedules(ctx context.Context, svc *actions.Service) error {
	ctx = AsService(ctx)
	now := s.now()
	due, err := s.store.Queries().ActionsSchedulesDue(ctx, db.ActionsSchedulesDueParams{Now: now, Lim: 100})
	if err != nil {
		return err
	}
	var errs []error
	for _, sc := range due {
		next, err := actions.NextRun(sc.Cron, now)
		if err != nil {
			continue
		}
		ok, err := s.store.Queries().ActionsScheduleClaim(ctx, db.ActionsScheduleClaimParams{ID: sc.ID, At: sc.NextAt, Next: next})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !ok {
			continue // another server fired it
		}
		ref := "refs/heads/" + sc.DefaultBranch
		ev := db.ActionsEventsRow{RepoID: sc.RepoID, ActorID: sc.ActorID, ActorKind: sc.ActorKind, GitdbID: sc.GitdbID,
			DefaultBranch: sc.DefaultBranch}
		d := actions.Decision{Trust: "default", Class: "standard", From: actions.FromHead}
		if sc.ActorKind == "bot" || sc.ActorKind == "agent" {
			d = actions.Trust("schedule", false, actions.Actor{Kind: sc.ActorKind})
		}
		t := trigger{event: "schedule", ref: ref, sha: sc.Sha, workflow: sc.Workflow,
			nonce: sc.Cron + "@" + strconv.FormatInt(sc.NextAt.Unix(), 10), payload: map[string]any{"schedule": sc.Cron}}
		key := RepoKey{ID: sc.RepoID.String(), GitdbID: sc.GitdbID}
		tip := func() (string, error) { return sc.Sha, nil }
		if err := s.triggerRuns(ctx, svc, ev, key, t, d, tip); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// runPolicy is the workflow_policy for repo's runs on ref: what its org's
// policy file grants (when the policy repo is protected), held to the
// tightening of the rulesets that apply.
func (s *Server) runPolicy(ctx context.Context, repo uuid.UUID, defaultBranch, ref string) (rules.PolicyParams, error) {
	qs := s.store.Queries()
	name, err := qs.ActionsRepoName(ctx, repo)
	if err != nil {
		return rules.PolicyParams{}, err
	}
	rows, err := qs.RepoRulesets(ctx, repo)
	if err != nil {
		return rules.PolicyParams{}, err
	}
	rrepo := rules.Repo{Name: name, DefaultBranch: defaultBranch}
	tighten, _ := rules.Policy(repoRulesets(rows), rrepo, ref)
	var loosen rules.PolicyParams
	prs, err := qs.ActionsPolicyRepo(ctx, repo)
	if err != nil {
		return rules.PolicyParams{}, err
	}
	if len(prs) > 0 {
		pr := prs[0]
		st, err := s.policyStatus(ctx, pr.ID, RepoKey{ID: pr.ID.String(), GitdbID: pr.GitdbID}, pr.Name, pr.DefaultBranch)
		if err != nil {
			return rules.PolicyParams{}, err
		}
		if st.problem != "" {
			slog.WarnContext(ctx, "actions: the org's policy file loosens nothing", "repo", repo, "policy_repo", pr.Name, "why", st.problem)
		}
		loosen, _ = rules.Policy(st.sets, rrepo, ref)
	}
	return rules.Combine(tighten.Tightening(), loosen), nil
}

// policyState is an org's policy file as it stands: its rulesets when it
// counts, else why it doesn't.
type policyState struct {
	sets    []rules.Ruleset
	problem string
}

// policyStatus reads the policy repo's policy file at its default branch's
// tip. It counts only while that branch is guarded out of the org's reach:
// an active enterprise ruleset with no bypass actors (00070), whose
// pull_request rule needs an approval and code owner review, and CODEOWNERS
// naming owners for the file. So no one, org owners included, changes it
// alone: what an org owner can change (the repo's rulesets, CODEOWNERS
// without a review, which repo is named) gains nothing.
func (s *Server) policyStatus(ctx context.Context, id uuid.UUID, key RepoKey, name, defaultBranch string) (policyState, error) {
	qs := s.store.Queries()
	rows, err := qs.RepoRulesets(ctx, id)
	if err != nil {
		return policyState{}, err
	}
	guards, err := qs.ActionsPolicyGuards(ctx, id)
	if err != nil {
		return policyState{}, err
	}
	guarded := false
	for _, r := range rules.PullRequests(repoRulesets(rows), rules.Repo{Name: name, DefaultBranch: defaultBranch}, "refs/heads/"+defaultBranch) {
		if r.Checks == nil && !r.Evaluate && r.Level == "enterprise" && r.Params.RequiredApprovals >= 1 && r.Params.CodeOwners &&
			slices.Contains(guards, uuid.MustParse(r.RulesetID)) {
			guarded = true
		}
	}
	if !guarded {
		return policyState{problem: "the policy repo's default branch isn't guarded by an active enterprise ruleset, with no bypass actors, " +
			"whose pull_request rule needs an approval and code owner review"}, nil
	}
	tip, ok, err := s.git.Branch(ctx, key, defaultBranch)
	if err != nil {
		return policyState{}, err
	}
	if !ok {
		return policyState{problem: "the policy repo has no default branch"}, nil
	}
	if st, ok := s.policies.Get(id.String() + "@" + tip); ok {
		return st, nil
	}
	st, err := s.readPolicy(ctx, key, tip)
	if err != nil {
		return policyState{}, err
	}
	s.policies.Add(id.String()+"@"+tip, st)
	return st, nil
}

// readPolicy is the policy file at commit tip, as it stands there (so
// cacheable by commit).
func (s *Server) readPolicy(ctx context.Context, key RepoKey, tip string) (policyState, error) {
	owners, _, err := s.codeOwnersIn(ctx, key, tip)
	if err != nil {
		return policyState{}, err
	}
	if len(owners.Owners(rules.PolicyFile)) == 0 {
		return policyState{problem: "CODEOWNERS names no owner of " + rules.PolicyFile}, nil
	}
	body, _, _, err := s.git.RawBlob(ctx, key, tip, rules.PolicyFile)
	if isNotFound(err) {
		return policyState{problem: "no " + rules.PolicyFile}, nil
	}
	if err != nil {
		return policyState{}, err
	}
	b, err := io.ReadAll(io.LimitReader(body, 256<<10+1))
	if err != nil {
		return policyState{}, err
	}
	if len(b) > 256<<10 {
		return policyState{problem: rules.PolicyFile + " is over 256 KiB"}, nil
	}
	sets, err := rules.ParsePolicyFile(b, actions.PermissionKeys())
	if err != nil {
		return policyState{problem: err.Error()}, nil
	}
	return policyState{sets: sets}, nil
}

// maxPolicies is how many policy files, by policy repo and commit, this
// process keeps: a commit's file never changes, so entries never go stale,
// only unused.
const maxPolicies = 256

// requiredWorkflow is a required workflow as read for a run: its content
// at its pinned ref, and that ref's commit; or why it couldn't be read.
type requiredWorkflow struct {
	key, sha, path string
	content        []byte
	lock           *actions.Lockfile
	err            error
}

// requiredWorkflows are the required workflows of ev's repo's rulesets for
// runs on ref, each read from its own repo.
func (s *Server) requiredWorkflows(ctx context.Context, ev db.ActionsEventsRow, ref string) ([]requiredWorkflow, error) {
	qs := s.store.Queries()
	name, err := qs.ActionsRepoName(ctx, ev.RepoID)
	if err != nil {
		return nil, err
	}
	rows, err := qs.RepoRulesets(ctx, ev.RepoID)
	if err != nil {
		return nil, err
	}
	var out []requiredWorkflow
	seen := map[string]bool{}
	for _, r := range rules.RequiredFor(repoRulesets(rows), rules.Repo{Name: name, DefaultBranch: ev.DefaultBranch}, ref) {
		k := r.Key()
		if seen[k] {
			continue
		}
		seen[k] = true
		rw := requiredWorkflow{key: k, path: r.Path}
		rw.content, rw.sha, rw.lock, rw.err = s.readRequired(ctx, ev.RepoID, r.RequiredWorkflow)
		if rw.err != nil && !errors.Is(rw.err, errRequired) {
			return nil, rw.err
		}
		out = append(out, rw)
	}
	return out, nil
}

var errRequired = errors.New("required workflow")

// readRequired reads w from its repo, which must be in repo's enterprise:
// its content, its ref's commit, and its workflow directory's lockfile there. A missing repo, ref or file is an
// errRequired, which fails the run.
func (s *Server) readRequired(ctx context.Context, repo uuid.UUID, w rules.RequiredWorkflow) ([]byte, string, *actions.Lockfile, error) {
	owner, name, _ := strings.Cut(w.Repository, "/")
	src, err := s.store.Queries().ActionsRequiredSource(ctx, db.ActionsRequiredSourceParams{Repo: repo, Owner: owner, Name: name})
	if err != nil {
		return nil, "", nil, err
	}
	if len(src) == 0 {
		return nil, "", nil, fmt.Errorf("%w %s: no repository %s here", errRequired, w.Key(), w.Repository)
	}
	key := RepoKey{ID: src[0].ID.String(), GitdbID: src[0].GitdbID}
	sha := w.Ref
	if tag, ok := strings.CutPrefix(w.Ref, "refs/tags/"); ok {
		c, found, err := s.git.Ref(ctx, key, "refs/tags/"+tag)
		if err != nil {
			return nil, "", nil, err
		}
		if !found {
			return nil, "", nil, fmt.Errorf("%w %s: no tag %s", errRequired, w.Key(), tag)
		}
		sha = c
	}
	body, _, _, err := s.git.RawBlob(ctx, key, sha, w.Path)
	if isNotFound(err) {
		return nil, "", nil, fmt.Errorf("%w %s: no %s at %s", errRequired, w.Key(), w.Path, w.Ref)
	}
	if err != nil {
		return nil, "", nil, err
	}
	b, err := io.ReadAll(io.LimitReader(body, actions.MaxWorkflowSize+1))
	if err != nil {
		return nil, "", nil, err
	}
	if len(b) > actions.MaxWorkflowSize {
		return nil, "", nil, fmt.Errorf("%w %s: over 256 KiB", errRequired, w.Key())
	}
	// Its own repo's lockfile covers it, as a called workflow's does.
	lock, err := s.readLockfile(ctx, key, sha, path.Join(path.Dir(w.Path), actions.LockfileName))
	if err != nil {
		return nil, "", nil, err
	}
	return b, sha, lock, nil
}
