package server_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"

	"github.com/hyperspike/hagane/client"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/fixture"
)

const callerCI = `name: CI
on: push
permissions: {contents: write}
jobs:
  build:
    runs-on: linux
    outputs: {version: "${{ steps.v.outputs.version }}"}
    steps: [{run: echo}]
  deploy:
    needs: build
    uses: ./.github/workflows/deploy.yml
    with:
      version: ${{ needs.build.outputs.version }}
      where: ${{ vars.REGION }}
    secrets:
      key: ${{ secrets.DEPLOY_KEY }}
      tok: ${{ secrets.GITHUB_TOKEN }}
  skipped:
    needs: build
    if: needs.build.outputs.version == 'nope'
    uses: ./.github/workflows/deploy.yml
    with: {version: x}
  after:
    needs: deploy
    runs-on: linux
    steps: [{run: "echo ${{ needs.deploy.outputs.url }}"}]
`

const deployWF = `name: Deploy
on:
  workflow_call:
    inputs:
      version: {type: string, required: true}
      where: {type: string, default: us}
      dry: {type: boolean}
    secrets:
      key: {required: true}
      tok: {}
    outputs:
      url: {value: "https://${{ inputs.where }}/${{ jobs.push.outputs.path }}"}
jobs:
  push:
    name: push ${{ inputs.version }}
    runs-on: linux
    outputs: {path: "${{ steps.p.outputs.path }}"}
    steps: [{run: "deploy ${{ inputs.version }} ${{ inputs.dry }}"}]
  check:
    needs: push
    permissions: {contents: read}
    runs-on: linux
    steps: [{run: check}]
`

// end finishes task as res, with outputs.
func (rr *rigRunner) end(t *testing.T, task *runnerv1.Task, res runnerv1.Result, outputs map[string]string) {
	t.Helper()
	req := connect.NewRequest(&runnerv1.UpdateTaskRequest{State: &runnerv1.TaskState{Id: task.Id, Result: res}, Outputs: outputs})
	rr.auth(req)
	if _, err := rr.r.rc.UpdateTask(ctx, req); err != nil {
		t.Fatal(err)
	}
	rr.r.calls(t)
}

func (r *actionsRig) calls(t *testing.T) {
	t.Helper()
	if err := r.h.srv.ExpandCalls(ctx, r.svc); err != nil {
		t.Fatal(err)
	}
}

// jobs are run number's jobs: "name status", and " !error" for a call's.
func (r *actionsRig) jobs(t *testing.T, c *client.ClientWithResponses, repo string, number int64) []string {
	t.Helper()
	l, err := c.ListRunJobsWithResponse(ctx, "acme", repo, number)
	want(t, "the run's jobs", l, err, 200)
	var out []string
	for _, j := range l.JSON200.Items {
		s := j.Name + " " + string(j.Status)
		if j.Error != nil && *j.Error != "" {
			s += " !" + *j.Error
		}
		out = append(out, s)
	}
	return out
}

func (r *actionsRig) statusOf(t *testing.T, c *client.ClientWithResponses, repo string, number int64) string {
	t.Helper()
	g, err := c.GetWorkflowRunWithResponse(ctx, "acme", repo, number)
	want(t, "the run", g, err, 200)
	return string(g.JSON200.Status)
}

func callsRig(t *testing.T) *actionsRig {
	r := newActionsRig(t)
	if _, err := r.h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	r.h.srv.Git.UserIDs = map[string]int64{"bob": 42}
	r.drain(t)
	return r
}

const (
	ok     = runnerv1.Result_RESULT_SUCCESS
	failed = runnerv1.Result_RESULT_FAILURE
)

func TestReusableWorkflow(t *testing.T) {
	t.Parallel()
	r := callsRig(t)
	alice := r.h.as(fixture.TokenAlice)
	for n, v := range map[string]string{"DEPLOY_KEY": "s3cr3t-deploy", "OTHER": "s3cr3t-other"} {
		s, err := alice.PutRepoSecretWithResponse(ctx, "acme", "widgets", n, client.PutActionsSecret{Value: v})
		want(t, "secret", s, err, 201)
	}
	v, err := alice.PutRepoVariableWithResponse(ctx, "acme", "widgets", "REGION", client.PutActionsVariable{Value: "eu"})
	want(t, "variable", v, err, 201)
	sha := r.h.srv.Git.PushAs(fixture.RepoWidgets, "main", "CI", map[string]string{".github/workflows/ci.yml": callerCI,
		".github/workflows/deploy.yml": deployWF}, 42)
	r.drain(t)
	r.calls(t)
	run := r.runner(t, "widgets", client.RunnerStandard)
	check := func(what string, want ...string) {
		t.Helper()
		if got := r.jobs(t, alice, "widgets", 1); !slices.Equal(got, want) {
			t.Fatalf("%s:\n got %q\nwant %q", what, got, want)
		}
	}
	check("before", "build queued", "deploy blocked", "skipped blocked", "after blocked")

	b := run.fetch(t)
	if x := run.fetch(t); x != nil {
		t.Fatalf("a runner took %s", jobOf(x))
	}
	run.end(t, b, ok, map[string]string{"version": "1.2"})
	check("expanded", "build success", "deploy running", "skipped skipped", "after blocked", "deploy / push 1.2 queued", "deploy / check blocked")

	push := run.fetch(t)
	if jobOf(push) != "push" || !strings.Contains(string(push.WorkflowPayload), "deploy ${{ '1.2' }} ${{ false }}") {
		t.Fatalf("the called job %s", push.WorkflowPayload)
	}
	if push.Secrets["KEY"] != "s3cr3t-deploy" || push.Secrets["TOK"] == "" || push.Secrets["TOK"] != push.Secrets["GITHUB_TOKEN"] ||
		push.Secrets["DEPLOY_KEY"] != "" || push.Secrets["OTHER"] != "" {
		t.Fatalf("its secrets %v", keys(push.Secrets))
	}
	if p := r.taskPerms(t, push); !slices.Contains(p, "repo.branches.write") {
		t.Fatalf("its permissions %v, not its caller's", p)
	}
	run.end(t, push, ok, map[string]string{"path": "app"})
	chk := run.fetch(t)
	if n := chk.Needs["push"]; jobOf(chk) != "check" || n == nil || n.Outputs["path"] != "app" {
		t.Fatalf("check needs %v", chk.Needs)
	}
	if p := r.taskPerms(t, chk); slices.Contains(p, "repo.branches.write") {
		t.Fatalf("check's permissions %v", p)
	}
	run.end(t, chk, failed, nil)
	check("failed", "build success", "deploy failure", "skipped skipped", "after skipped", "deploy / push 1.2 success", "deploy / check failure")
	if s := r.statusOf(t, alice, "widgets", 1); s != "failure" {
		t.Fatalf("the run is %s", s)
	}
	st, err := alice.GetCombinedStatusWithResponse(ctx, "acme", "widgets", sha)
	want(t, "statuses", st, err, 200)
	for _, w := range []string{"CI / deploy / check (push)", "CI / deploy (push)"} {
		if !strings.Contains(string(st.Body), w) {
			t.Errorf("no status %q", w)
		}
	}

	// Running the failed jobs again leaves the call's others alone.
	rr, err := alice.RerunFailedJobsWithResponse(ctx, "acme", "widgets", 1)
	want(t, "rerun failed", rr, err, 201)
	r.calls(t)
	check("again", "build success", "deploy running", "skipped skipped", "after blocked", "deploy / push 1.2 success", "deploy / check queued")
	run.end(t, run.fetch(t), ok, nil)
	after := run.fetch(t)
	if n := after.Needs["deploy"]; jobOf(after) != "after" || n == nil || n.Outputs["url"] != "https://eu/app" || n.Result != ok {
		t.Fatalf("after needs %v", after.Needs)
	}
	run.end(t, after, ok, nil)
	if s := r.statusOf(t, alice, "widgets", 1); s != "success" {
		t.Fatalf("the run is %s", s)
	}

	// Running everything again expands the call again, with what it's
	// passed now; a job it had under another name is skipped.
	ra, err := alice.RerunWorkflowRunWithResponse(ctx, "acme", "widgets", 1)
	want(t, "rerun", ra, err, 201)
	r.calls(t)
	check("all again", "build queued", "deploy blocked", "skipped blocked", "after blocked", "deploy / push 1.2 blocked", "deploy / check blocked")
	run.end(t, run.fetch(t), ok, map[string]string{"version": "1.3"})
	check("expanded again", "build success", "deploy running", "skipped skipped", "after blocked", "deploy / push 1.2 skipped", "deploy / check blocked", "deploy / push 1.3 queued")
	cn, err := alice.CancelWorkflowRunWithResponse(ctx, "acme", "widgets", 1)
	want(t, "cancel", cn, err, 202)
	r.calls(t)
	check("cancelled", "build success", "deploy cancelled", "skipped skipped", "after cancelled", "deploy / push 1.2 skipped", "deploy / check cancelled", "deploy / push 1.3 cancelled")
}

// TestReusableWorkflowErrors: a call that can't be made fails its job,
// saying why; and what another repo's workflow must be to be called.
func TestReusableWorkflowErrors(t *testing.T) {
	t.Parallel()
	r := callsRig(t)
	alice, git := r.h.as(fixture.TokenAlice), r.h.srv.Git
	lib := func(perms, group string) string {
		return "on: {workflow_call: {inputs: {n: {type: number}}}}\n" + group + "jobs:\n  j: {runs-on: linux, " + perms + "steps: [{run: x}]}\n"
	}
	git.Push(fixture.RepoHandbook, "main", "Lib", map[string]string{".github/workflows/lib.yml": lib("", ""), "lib.yml": lib("", ""),
		".github/workflows/nested.yml": "on: workflow_call\njobs:\n  in: {uses: ./.github/workflows/lib.yml}\n"})
	git.Push(fixture.RepoWidgets, "main", "Lib", map[string]string{".github/workflows/lib.yml": lib("", "")})
	n := int64(0)
	call := func(repo, name, job string, files map[string]string) []string {
		t.Helper()
		if files == nil {
			files = map[string]string{}
		}
		n++
		files[".github/workflows/ci.yml"] = fmt.Sprintf("on: push\n# %d\njobs:\n  c: {%s}\n", n, job)
		git.PushAs(repo, "main", "CI", files, 42)
		r.drain(t)
		r.calls(t)
		return r.jobs(t, alice, name, n)
	}
	site := func(job string, files map[string]string) []string { return call(fixture.RepoSite, "site", job, files) }
	const h, wd = "acme/handbook/.github/workflows/", "acme/widgets/.github/workflows/"
	for _, c := range []struct{ job, why string }{
		{"uses: " + h + "lib.yml@main", "no repository acme/handbook"}, // internal, from a public repo
		{"uses: " + wd + "lib.yml@main", "no repository acme/widgets"}, // private
		{"uses: acme/nowhere/.github/workflows/lib.yml@main", "no repository acme/nowhere"},
		{"uses: ./.github/workflows/none.yml", "there's no .github/workflows/none.yml"},
	} {
		got := site(c.job, nil)
		if len(got) != 1 || !strings.HasPrefix(got[0], "c failure !") || !strings.Contains(got[0], c.why) {
			t.Errorf("%s: %q", c.job, got)
		}
	}
	for _, c := range []struct{ job, perms, group, why string }{
		{"uses: ./.github/workflows/l.yml, with: {x: 1}", "", "", `no input "x"`},
		{"uses: ./.github/workflows/l.yml, with: {n: one}", "", "", "expects number"},
		{"uses: ./.github/workflows/l.yml", "permissions: {contents: write}, ", "", "asks for repo.branches.write"},
		{"uses: ./.github/workflows/l.yml, concurrency: g", "concurrency: g, ", "", "wait for itself"},
		{"uses: ./.github/workflows/ci.yml", "", "", "doesn't declare"},
	} {
		got := site(c.job, map[string]string{".github/workflows/l.yml": lib(c.perms, c.group)})
		if len(got) != 1 || !strings.HasPrefix(got[0], "c failure !") || !strings.Contains(strings.Replace(got[0], "does not", "doesn't", 1), c.why) {
			t.Errorf("%s: %q", c.job, got)
		}
	}
	// A workflow that calls itself stops at the depth limit.
	got := site("uses: ./.github/workflows/l.yml", map[string]string{".github/workflows/l.yml": "on: workflow_call\njobs:\n  l: {uses: ./.github/workflows/l.yml}\n"})
	if len(got) != 10 || !strings.Contains(got[9], "10 deep") || r.statusOf(t, alice, "site", n) != "failure" {
		t.Errorf("a workflow calling itself: %d %q", len(got), got[len(got)-1])
	}
	// A mistake plain in the workflow fails the run before anything runs.
	if got := site("uses: ./lib.yml", nil); len(got) != 0 {
		t.Errorf("a workflow outside the directories: %q", got)
	}

	// An internal repo's workflow, from a private one: called through a
	// tag, with its own ./ meaning its own repo.
	n = 0
	git.Tag(fixture.RepoHandbook, "v1", git.Push(fixture.RepoHandbook, "main", "More", map[string]string{"a": "b"}))
	if got := call(fixture.RepoWidgets, "widgets", "uses: "+h+"nested.yml@v1", nil); !slices.Equal(got,
		[]string{"c running", "c / in running", "c / in / j queued"}) {
		t.Fatalf("a nested call: %q", got)
	}
	run := r.runner(t, "widgets", client.RunnerStandard)
	task := run.fetch(t)
	var ref string
	if err := r.h.srv.DB.Super.QueryRow(ctx, `SELECT workflow_ref FROM workflow_jobs WHERE name = 'c / in / j'`).Scan(&ref); err != nil ||
		ref != "acme/handbook/.github/workflows/lib.yml@refs/tags/v1" {
		t.Fatalf("workflow_ref %q %v", ref, err)
	}
	run.end(t, task, ok, nil)
	if s := r.statusOf(t, alice, "widgets", 1); s != "success" {
		t.Fatalf("the run is %s", s)
	}
}

// TestStepSummaries: what steps write to their summaries is served
// rendered, with the job's secrets masked.
func TestStepSummaries(t *testing.T) {
	t.Parallel()
	r := callsRig(t)
	alice := r.h.as(fixture.TokenAlice)
	s, err := alice.PutRepoSecretWithResponse(ctx, "acme", "widgets", "KEY", client.PutActionsSecret{Value: "s3cr3t-key"})
	want(t, "secret", s, err, 201)
	r.h.srv.Git.PushAs(fixture.RepoWidgets, "main", "CI", map[string]string{".github/workflows/ci.yml": "on: push\njobs:\n  a: {runs-on: linux, steps: [{run: x}]}\n"}, 42)
	r.drain(t)
	run := r.runner(t, "widgets", client.RunnerStandard)
	task := run.fetch(t)
	req := connect.NewRequest(&runnerv1.UpdateStepSummaryRequest{TaskId: task.Id, Summaries: []*runnerv1.StepSummary{
		{StepNumber: 0, Content: "## Built\n\ns3cr3t-key <script>alert(1)</script>"}}})
	run.auth(req)
	if _, err := r.rc.UpdateStepSummary(ctx, req); err != nil {
		t.Fatal(err)
	}
	l, err := alice.ListRunSummariesWithResponse(ctx, "acme", "widgets", 1)
	want(t, "summaries", l, err, 200)
	if len(l.JSON200.Items) != 1 || l.JSON200.Items[0].JobName != "a" || !strings.Contains(l.JSON200.Items[0].BodyHtml, "Built</h2>") ||
		strings.Contains(string(l.Body), "s3cr3t") || strings.Contains(l.JSON200.Items[0].BodyHtml, "<script") {
		t.Fatalf("summaries %s", l.Body)
	}
	n, err := r.h.as(fixture.TokenDave).ListRunSummariesWithResponse(ctx, "acme", "widgets", 1)
	want(t, "dave's", n, err, 404)
}
