package server_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

const scanCI = `name: Scan
on: workflow_dispatch
jobs:
  scan:
    runs-on: linux
    steps: [{run: scan}]
`

// TestActionsRequiredWorkflows (S4 A8's exit): an org's required workflow,
// pinned in another repo, runs on a repo's pull request whatever the
// repo's own files say, and blocks the merge until it succeeds; the
// repo's own workflow posting the same status doesn't satisfy it.
func TestActionsRequiredWorkflows(t *testing.T) {
	t.Parallel()
	r := newActionsRig(t)
	h, git := r.h, r.h.srv.Git
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"bob": 42}
	r.drain(t)
	// The source: acme/handbook's scan.yml, pinned at this commit. Its
	// on: names no push or pull request: required, it runs anyway.
	pin := git.Push(fixture.RepoHandbook, "main", "Scan", map[string]string{".github/workflows/scan.yml": scanCI})
	git.Push(fixture.RepoHandbook, "main", "Later", map[string]string{".github/workflows/scan.yml": "not: a workflow\n"})
	key := "acme/handbook/.github/workflows/scan.yml@" + pin

	ruleset := func(w client.RequiredWorkflow) client.CreateRuleset {
		return client.CreateRuleset{Name: "scan", Conditions: client.RulesetConditions{
			RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}, RepositoryName: &client.PatternCondition{Include: []string{"~ALL"}}},
			Rules: []client.RulesetRule{{Type: client.RuleRequiredWorkflows, Parameters: &client.PullRequestRuleParameters{
				Workflows: &[]client.RequiredWorkflow{w}}}}}
	}
	good := client.RequiredWorkflow{Repository: "acme/handbook", Path: ".github/workflows/scan.yml", Ref: pin}
	for what, c := range map[string]struct {
		w      client.RequiredWorkflow
		status int
	}{
		"a branch":             {client.RequiredWorkflow{Repository: "acme/handbook", Path: good.Path, Ref: "main"}, 400},
		"no such repo":         {client.RequiredWorkflow{Repository: "acme/nope", Path: good.Path, Ref: pin}, 400},
		"no such file":         {client.RequiredWorkflow{Repository: "acme/handbook", Path: ".github/workflows/nope.yml", Ref: pin}, 400},
		"not a workflows path": {client.RequiredWorkflow{Repository: "acme/handbook", Path: "scan.yml", Ref: pin}, 400},
		"another enterprise's": {client.RequiredWorkflow{Repository: "globex/www", Path: good.Path, Ref: pin}, 400},
	} {
		rs, err := alice.CreateOrgRulesetWithResponse(ctx, "acme", ruleset(c.w))
		want(t, what, rs, err, c.status)
	}
	rs, err := alice.CreateOrgRulesetWithResponse(ctx, "acme", ruleset(good))
	want(t, "the org's required workflow", rs, err, 201)

	// widgets has a workflow of its own named like it, which posts the
	// same status context.
	git.PushAs(fixture.RepoWidgets, "main", "Lookalike", map[string]string{".github/workflows/fake.yml": strings.Replace(scanCI,
		"on: workflow_dispatch", "on: pull_request", 1)}, 42)
	r.drain(t)
	br, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "feat", From: "main"})
	want(t, "a branch", br, err, 201)
	git.PushAs(fixture.RepoWidgets, "feat", "A change", map[string]string{"x.go": "package x"}, 42)
	r.drain(t)
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "x", Head: "feat", Base: "main"})
	if err == nil && cr.StatusCode() != 201 {
		t.Fatalf("a pull request: %d %s", cr.StatusCode(), cr.Body)
	}
	n := cr.JSON201.Number
	r.drain(t)

	runs, err := alice.ListWorkflowRunsWithResponse(ctx, "acme", "widgets", &client.ListWorkflowRunsParams{Event: ptr("pull_request")})
	want(t, "runs", runs, err, 200)
	var got []string
	for _, w := range runs.JSON200.Items {
		got = append(got, w.Workflow)
		if w.Workflow == key && (w.SourceSha == nil || *w.SourceSha != pin) {
			t.Errorf("the required run's source %v, want %s", w.SourceSha, pin)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{".github/workflows/fake.yml", key}) {
		t.Fatalf("pull request runs: %v", got)
	}
	blocked := func() []string {
		t.Helper()
		p, err := bob.GetPullWithResponse(ctx, "acme", "widgets", n)
		want(t, "the pull request", p, err, 200)
		var out []string
		for _, b := range *p.JSON200.MergeBlockers {
			out = append(out, b.Message)
		}
		return out
	}
	if b := blocked(); len(b) != 1 || !strings.Contains(b[0], key) || !strings.Contains(b[0], "queued") {
		t.Fatalf("blockers: %v", b)
	}

	// The lookalike runs first and succeeds: its status is the same
	// context, but the merge is still blocked.
	run := r.runner(t, "widgets", client.RunnerStandard)
	var scan, fake = 0, 0
	for range 2 {
		task := run.fetch(t)
		if task == nil {
			t.Fatal("too few tasks")
		}
		var wf string
		if err := h.srv.DB.Super.QueryRow(ctx, `SELECT w.workflow FROM job_tasks t JOIN workflow_jobs j ON j.id = t.job_id
			JOIN workflow_runs w ON w.id = j.run_id WHERE t.id = $1`, task.Id).Scan(&wf); err != nil {
			t.Fatal(err)
		}
		if wf == ".github/workflows/fake.yml" {
			fake++
			run.finish(t, task)
			if b := blocked(); len(b) != 1 {
				t.Fatalf("the lookalike's success unblocked it: %v", b)
			}
			continue
		}
		scan++
		defer run.finish(t, task)
	}
	if scan != 1 || fake != 1 {
		t.Fatalf("tasks: %d scan, %d lookalike", scan, fake)
	}
	mg, err := bob.MergePullWithResponse(ctx, "acme", "widgets", n, nil, client.MergePull{})
	if err != nil || mg.StatusCode() < 400 {
		t.Fatalf("merged before the required workflow: %v %v", mg.StatusCode(), err)
	}
}

// TestActionsRequiredWorkflowsPass: once the required run succeeds, the
// merge goes through, and the merge's push to main runs as the merger's
// (Hagane merges as itself: 00068).
func TestActionsRequiredWorkflowsPass(t *testing.T) {
	t.Parallel()
	r := newActionsRig(t)
	h, git := r.h, r.h.srv.Git
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"bob": 42}
	r.drain(t)
	pin := git.Push(fixture.RepoHandbook, "main", "Scan", map[string]string{".github/workflows/scan.yml": scanCI})
	key := "acme/handbook/.github/workflows/scan.yml@" + pin
	git.PushAs(fixture.RepoWidgets, "main", "CI on main", map[string]string{".github/workflows/main.yml": "name: Main\non:\n  push:\n    branches: [main]\njobs:\n  m: {runs-on: linux, steps: [{run: m}]}\n"}, 42)
	r.drain(t)
	rs, err := alice.CreateOrgRulesetWithResponse(ctx, "acme", client.CreateRuleset{Name: "scan", Conditions: client.RulesetConditions{
		RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}, RepositoryName: &client.PatternCondition{Include: []string{"~ALL"}}},
		Rules: []client.RulesetRule{{Type: client.RuleRequiredWorkflows, Parameters: &client.PullRequestRuleParameters{
			Workflows: &[]client.RequiredWorkflow{{Repository: "acme/handbook", Path: ".github/workflows/scan.yml", Ref: pin}}}}}})
	want(t, "the ruleset", rs, err, 201)
	br, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "feat", From: "main"})
	want(t, "a branch", br, err, 201)
	git.PushAs(fixture.RepoWidgets, "feat", "A change", map[string]string{"x.go": "package x"}, 42)
	r.drain(t)
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "x", Head: "feat", Base: "main"})
	want(t, "a pull request", cr, err, 201)
	r.drain(t)
	run := r.runner(t, "widgets", client.RunnerStandard)
	ran := 0
	for task := run.fetch(t); task != nil; task = run.fetch(t) {
		run.finish(t, task)
		ran++
	}
	if ran != 2 { // main's push (before the rule): Main; the pull request's scan
		t.Fatalf("ran %d tasks", ran)
	}
	p, err := bob.GetPullWithResponse(ctx, "acme", "widgets", cr.JSON201.Number)
	want(t, "the pull request", p, err, 200)
	if p.JSON200.MergeBlockers != nil && len(*p.JSON200.MergeBlockers) != 0 || !p.JSON200.ViewerCan.Merge {
		t.Fatalf("still blocked: %+v", p.JSON200.MergeBlockers)
	}
	mg, err := bob.MergePullWithResponse(ctx, "acme", "widgets", cr.JSON201.Number, nil, client.MergePull{})
	want(t, "merge", mg, err, 200)
	r.drain(t)
	for _, wf := range []string{key, ".github/workflows/main.yml"} {
		var n int
		if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM workflow_runs WHERE repo_id = $1 AND event = 'push'
			AND workflow = $2 AND ref = 'refs/heads/main' AND sha = $3 AND actor_id = $4`, fixture.RepoWidgets, wf,
			*mg.JSON200.MergeCommitSha, fixture.Bob).Scan(&n); err != nil || n != 1 {
			t.Errorf("the merge's push ran %s %d times: %v", wf, n, err)
		}
	}
}
