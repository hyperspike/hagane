package server_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// jobTokenJob may do with its token all that TestJobTokenTriggers does.
const jobTokenJob = "jobs:\n  a:\n    runs-on: linux\n" +
	"    permissions: {contents: write, pull-requests: write, issues: write, actions: write}\n    steps: [{run: echo}]\n"

// TestJobTokenTriggers: as on GitHub, what a job does with its own token
// runs no workflows, whether it pushes over git, commits, merges or
// publishes through the API. workflow_dispatch and repository_dispatch
// run; a pull request it opens or moves runs pull_request held for
// approval, and not pull_request_target. Its push to the default branch
// still moves the schedules.
func TestJobTokenTriggers(t *testing.T) {
	t.Parallel()
	r := callsRig(t)
	alice := r.h.as(fixture.TokenAlice)
	git := r.h.srv.Git
	r.pushFiles(t, map[string]string{
		".github/workflows/push.yml":     "on: push\n" + oneJob,
		".github/workflows/pr.yml":       "on: pull_request\n" + oneJob,
		".github/workflows/target.yml":   "on: pull_request_target\n" + oneJob,
		".github/workflows/release.yml":  "on: release\n" + oneJob,
		".github/workflows/dispatch.yml": "on: workflow_dispatch\n" + jobTokenJob,
		".github/workflows/repo.yml":     "on: repository_dispatch\n" + oneJob,
	})
	// every run, oldest first, as "workflow event trust status".
	all := func() []string {
		t.Helper()
		r.drain(t)
		l, err := alice.ListWorkflowRunsWithResponse(ctx, "acme", "widgets", nil)
		want(t, "runs", l, err, 200)
		var out []string
		for _, x := range l.JSON200.Items {
			out = append(out, x.Workflow[strings.LastIndex(x.Workflow, "/")+1:]+" "+x.Event+" "+string(x.Trust)+" "+string(x.Status))
		}
		slices.Reverse(out)
		return out
	}
	seen := len(all())
	expect := func(what string, wants ...string) {
		t.Helper()
		got := all()[seen:]
		if !slices.Equal(got, wants) {
			t.Fatalf("%s:\n got %q\nwant %q", what, got, wants)
		}
		seen += len(got)
	}

	// A job of alice's, whose token does the rest.
	d, err := alice.DispatchWorkflowWithResponse(ctx, "acme", "widgets", "dispatch.yml", client.DispatchWorkflow{})
	want(t, "dispatch", d, err, 204)
	expect("alice's dispatch", "dispatch.yml workflow_dispatch trusted queued")
	run := r.runner(t, "widgets", client.RunnerStandard)
	task := run.next(t, "workflow_dispatch")
	if task == nil {
		t.Fatal("no dispatched run")
	}
	defer run.end(t, task, ok, nil)
	job := r.h.as(token(task))
	r.asJob(t)

	// A branch through the API; over git, to it and to the default
	// branch, with a schedule added.
	cb, err := job.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "feat", From: "main"})
	want(t, "a job's branch", cb, err, 201)
	git.PushAs(fixture.RepoWidgets, "feat", "a job's push", map[string]string{"a.txt": "a"}, 43)
	git.PushAs(fixture.RepoWidgets, "main", "a job's schedule", map[string]string{
		".github/workflows/nightly.yml": "on:\n  schedule:\n    - cron: '0 3 * * *'\n" + oneJob}, 43)
	expect("a job's git pushes")
	var schedules int
	if err := r.h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM workflow_schedules s JOIN repos r ON r.id = s.repo_id
		WHERE r.name = 'widgets' AND s.workflow LIKE '%nightly.yml'`).Scan(&schedules); err != nil || schedules != 1 {
		t.Fatalf("the job's push didn't move the schedules: %d %v", schedules, err)
	}

	// Through the API: a commit.
	text := "b"
	c, err := job.CommitFilesWithResponse(ctx, "acme", "widgets", client.CreateCommit{Branch: "feat", Message: "b",
		Changes: []client.CommitChange{{Action: client.ChangeCreate, Path: "b.txt", Content: &text}}})
	want(t, "a job's commit", c, err, 201)
	expect("a job's commit")

	// A pull request: pull_request waits for approval; nothing else runs.
	cr, err := job.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "a job's", Head: "feat", Base: "main"})
	want(t, "a job's pull request", cr, err, 201)
	expect("a job's pull request", "pr.yml pull_request agent waiting")
	git.PushAs(fixture.RepoWidgets, "feat", "more", map[string]string{"c.txt": "c"}, 43)
	expect("a job's push to its pull request", "pr.yml pull_request agent waiting")
	l, err := alice.ListWorkflowRunsWithResponse(ctx, "acme", "widgets", nil)
	want(t, "runs", l, err, 200)
	ap, err := alice.ApproveWorkflowRunWithResponse(ctx, "acme", "widgets", l.JSON200.Items[0].Number, client.ApproveWorkflowRun{Always: ptr(true)})
	want(t, "approve the bot always", ap, err, 409)
	ap, err = alice.ApproveWorkflowRunWithResponse(ctx, "acme", "widgets", l.JSON200.Items[0].Number, client.ApproveWorkflowRun{})
	want(t, "approve once", ap, err, 200)

	// Its merge, and a release it publishes.
	mg, err := job.MergePullWithResponse(ctx, "acme", "widgets", cr.JSON201.Number, nil, client.MergePull{})
	want(t, "a job's merge", mg, err, 200)
	rl, err := job.CreateReleaseWithResponse(ctx, "acme", "widgets", nil, client.CreateRelease{Tag: "v1", Target: ptr("main")})
	want(t, "a job's release", rl, err, 201)
	expect("a job's merge and release")

	// The dispatches run, as the job's.
	jd, err := job.DispatchWorkflowWithResponse(ctx, "acme", "widgets", "dispatch.yml", client.DispatchWorkflow{})
	want(t, "a job's dispatch", jd, err, 204)
	rd, err := job.DispatchRepositoryWithResponse(ctx, "acme", "widgets", client.DispatchRepository{EventType: "go"})
	want(t, "a job's repository dispatch", rd, err, 204)
	expect("a job's dispatches", "dispatch.yml workflow_dispatch agent queued", "repo.yml repository_dispatch agent queued")

	// Someone else's push still runs.
	git.PushAs(fixture.RepoWidgets, "main", "bob's", map[string]string{"d.txt": "d"}, 42)
	expect("bob's push", "push.yml push trusted queued")
}
