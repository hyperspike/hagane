package server_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/actions"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/actions/gen/runner/v1/runnerv1connect"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/store"
)

const ciWorkflow = `name: CI
on:
  push:
    branches: [main, "feature/**"]
    paths-ignore: ["docs/**"]
  pull_request:
jobs:
  build:
    runs-on: linux
    steps:
      - run: echo build
  test:
    needs: build
    runs-on: linux
    strategy:
      matrix:
        go: ["1.24", "1.25"]
    steps:
      - run: echo test
  report:
    needs: test
    if: always()
    runs-on: linux
    steps:
      - run: echo report
`

// TestActionsTrigger (S4 A2): a push runs the repo's workflow, job by job
// as their needs finish, and its statuses gate a required check.
func TestActionsTrigger(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	git := h.srv.Git
	W := fixture.RepoWidgets
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"bob": 42}
	svc := actions.NewService(&store.Store{Pool: h.srv.DB.App}, actions.Options{URL: h.ts.URL, Now: func() time.Time { return fixture.Now }})
	drain := func() {
		t.Helper()
		if err := h.srv.Pushes(ctx); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.TriggerActions(ctx, svc); err != nil {
			t.Fatal(err)
		}
	}
	drain() // both start from now
	runs := func() []string {
		t.Helper()
		rows, err := h.srv.DB.Super.Query(ctx, `SELECT event || ' ' || ref || ' ' || status || ' ' || error FROM workflow_runs ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, strings.TrimSpace(s))
		}
		return out
	}

	// A push to a branch the workflow doesn't name runs nothing; one it
	// names does; one changing only docs/ doesn't.
	git.PushAs(W, "scratch", "Add CI", map[string]string{".github/workflows/ci.yml": ciWorkflow}, 42)
	drain()
	if r := runs(); len(r) != 0 {
		t.Fatalf("a push to scratch: %v", r)
	}
	head := git.PushAs(W, "feature/x", "Add CI", map[string]string{".github/workflows/ci.yml": ciWorkflow, "README.md": "ci\n"}, 42)
	drain()
	drain() // handled twice: nothing new
	if r := runs(); !slices.Equal(r, []string{"push refs/heads/feature/x queued"}) {
		t.Fatalf("a push to feature/x: %v", r)
	}
	git.PushAs(W, "feature/x", "Docs", map[string]string{"docs/a.md": "a\n"}, 42)
	drain()
	if r := runs(); len(r) != 1 {
		t.Fatalf("a docs-only push: %v", r)
	}
	head = git.PushAs(W, "feature/x", "Code", map[string]string{"pkg/w/v.go": "package w\n"}, 42)
	drain()
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "CI", Head: "feature/x", Base: "main"})
	want(t, "open", cr, err, 201)
	drain()
	if r := runs(); len(r) != 3 || r[2] != "pull_request refs/pull/1/head queued" {
		t.Fatalf("the pull request: %v", r)
	}
	// A same-repo pull request runs at its head's mirror, as a fork's does.
	if m, _, _ := git.Ref(ctx, server.RepoKey{ID: W}, "refs/pull/1/head"); m != head {
		t.Fatalf("refs/pull/1/head is %q, not the head %q", m, head)
	}
	// A broken workflow makes a failed run, saying why.
	git.PushAs(W, "main", "Broken", map[string]string{".gitea/workflows/bad.yml": "on: push\njobs: [\n"}, 42)
	drain()
	if r := runs(); len(r) != 4 || !strings.HasPrefix(r[3], "push refs/heads/main failure ") {
		t.Fatalf("a broken workflow: %v", r)
	}

	// The required check: the pull request's test job, one of its matrix.
	ctxName := "CI / test (1.24) (pull_request)"
	cond := client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}}
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "ci", Conditions: cond,
		Rules: []client.RulesetRule{{Type: client.RequiredStatusChecks, Parameters: &client.PullRequestRuleParameters{
			RequiredStatusChecks: &[]client.RequiredStatusCheck{{Context: ctxName}}}}}})
	want(t, "the ruleset", rs, err, 201)
	statuses := func() map[string]string {
		t.Helper()
		cs, err := bob.GetCombinedStatusWithResponse(ctx, "acme", "widgets", head)
		want(t, "combined", cs, err, 200)
		out := map[string]string{}
		for _, s := range cs.JSON200.Statuses {
			out[s.Context] = string(s.State) + ": " + s.Description
		}
		return out
	}
	st := statuses()
	if len(st) != 8 || st["CI / build (pull_request)"] != "pending: Waiting to run" || st[ctxName] != "pending: Waiting for its needs" {
		t.Fatalf("statuses %v", st)
	}
	canMerge := func() bool {
		t.Helper()
		r, err := bob.GetPullWithResponse(ctx, "acme", "widgets", 1)
		want(t, "get", r, err, 200)
		return r.JSON200.ViewerCan.Merge
	}
	if canMerge() {
		t.Fatal("mergeable before CI")
	}
	// A token that may post statuses can't pass the job's check by posting
	// its context (#28): only Actions' statuses count for it.
	fake, err := bob.CreateCommitStatusWithResponse(ctx, "acme", "widgets", head, client.CreateCommitStatus{State: client.StatusSuccess,
		Context: &ctxName})
	want(t, "a posted status in the job's context", fake, err, 201)
	if fake.JSON201.Source != client.StatusFromAPI {
		t.Fatalf("a posted status's source %q", fake.JSON201.Source)
	}
	if canMerge() {
		t.Fatal("mergeable on a posted status in an Actions job's context")
	}

	// A runner runs what's queued: both runs' builds first, then the
	// tests, then the reports.
	rt, err := alice.CreateRepoRunnerTokenWithResponse(ctx, "acme", "widgets", client.CreateRunnerToken{})
	want(t, "a runner token", rt, err, 201)
	mux := http.NewServeMux()
	mux.Handle(actions.Prefix+"/", svc.Handler())
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	rc := runnerv1connect.NewRunnerServiceClient(srv.Client(), srv.URL+actions.Prefix)
	reg, err := rc.Register(ctx, connect.NewRequest(&runnerv1.RegisterRequest{Name: "r", Token: rt.JSON201.Token, Labels: []string{"linux:host"}}))
	if err != nil {
		t.Fatal(err)
	}
	auth := func(r connect.AnyRequest) {
		r.Header().Set("x-runner-uuid", reg.Msg.Runner.Uuid)
		r.Header().Set("x-runner-token", reg.Msg.Runner.Token)
	}
	// Run everything queued, in order, until nothing is: the pull
	// request's test on 1.25 fails, the rest succeed.
	type ran struct {
		name  string
		needs map[string]*runnerv1.TaskNeed
	}
	var order []ran
	for range 20 {
		req := connect.NewRequest(&runnerv1.FetchTaskRequest{})
		auth(req)
		res, err := rc.FetchTask(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		task := res.Msg.Task
		if task == nil {
			break
		}
		var name string
		for _, l := range strings.Split(string(task.WorkflowPayload), "\n") {
			if n, ok := strings.CutPrefix(strings.TrimSpace(l), "name: "); ok && n != "CI" {
				name = strings.Trim(n, `"'`)
			}
		}
		name += " " + task.Context.Fields["event_name"].GetStringValue()
		result := runnerv1.Result_RESULT_SUCCESS
		if name == "test (1.25) pull_request" {
			result = runnerv1.Result_RESULT_FAILURE
		}
		up := connect.NewRequest(&runnerv1.UpdateTaskRequest{State: &runnerv1.TaskState{Id: task.Id, Result: result},
			Outputs: map[string]string{"v": task.Context.Fields["job"].GetStringValue()}})
		auth(up)
		if _, err := rc.UpdateTask(ctx, up); err != nil {
			t.Fatal(err)
		}
		order = append(order, ran{name, task.Needs})
	}
	var names []string
	for _, r := range order {
		names = append(names, r.name)
	}
	// The fixture's clock queues everything at once: first come, first
	// served, each run's jobs as their needs finish.
	var want []string
	for _, ev := range []string{"push", "push", "pull_request"} {
		for _, j := range []string{"build", "test (1.24)", "test (1.25)", "report"} {
			want = append(want, j+" "+ev)
		}
	}
	if !slices.Equal(names, want) {
		t.Fatalf("ran %v, want %v", names, want)
	}
	if n := order[11].needs["test"]; len(order[11].needs) != 1 || n == nil || n.Result != runnerv1.Result_RESULT_FAILURE ||
		n.Outputs["v"] != "test" {
		t.Fatalf("the report's needs %v", order[11].needs)
	}
	if n := order[3].needs["test"]; n == nil || n.Result != runnerv1.Result_RESULT_SUCCESS {
		t.Fatalf("a passing report's needs %v", order[3].needs)
	}
	if n := order[9].needs["build"]; n == nil || n.Result != runnerv1.Result_RESULT_SUCCESS {
		t.Fatalf("a test's needs %v", order[9].needs)
	}
	st = statuses()
	if !strings.HasPrefix(st[ctxName], "success: Successful in") || !strings.HasPrefix(st["CI / test (1.25) (pull_request)"], "failure: Failing after") ||
		!strings.HasPrefix(st["CI / report (pull_request)"], "success") || !strings.HasPrefix(st["CI / report (push)"], "success") {
		t.Fatalf("after the runs: %v", st)
	}
	if r := runs(); !slices.Equal(r[:3], []string{"push refs/heads/feature/x success", "push refs/heads/feature/x success",
		"pull_request refs/pull/1/head failure"}) {
		t.Fatalf("runs %v", r)
	}
	// The required test passed: the pull request may merge.
	if !canMerge() {
		t.Fatal("not mergeable after CI")
	}

	// An agent's push runs the default branch's workflows (here, the
	// broken one), not its own, on agent runners.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 43 WHERE id = $1`, fixture.AgentBob); err != nil {
		t.Fatal(err)
	}
	git.UserIDs["agent-bob"] = 43
	git.PushAs(W, "agent/x", "Mine", map[string]string{".gitea/workflows/mine.yml": ciWorkflow}, 43)
	drain()
	var wf, trust, source, mainTip string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT workflow, trust, source_sha FROM workflow_runs ORDER BY id DESC LIMIT 1`).
		Scan(&wf, &trust, &source); err != nil {
		t.Fatal(err)
	}
	mainTip, _, _ = git.Branch(ctx, server.RepoKey{ID: W}, "main")
	if wf != ".gitea/workflows/bad.yml" || trust != "agent" || source != mainTip {
		t.Fatalf("the agent's run: %s %s %s (main %s)", wf, trust, source, mainTip)
	}
}

// TestJobTokens (S4 A3): each task gets a token of the enterprise's Actions
// bot, for its repo, with what its permissions: asked for, until it ends.
func TestJobTokens(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	git := h.srv.Git
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"bob": 42}
	svc := actions.NewService(&store.Store{Pool: h.srv.DB.App}, actions.Options{URL: h.ts.URL, Now: func() time.Time { return fixture.Now }})
	drain := func() {
		t.Helper()
		if err := h.srv.Pushes(ctx); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.TriggerActions(ctx, svc); err != nil {
			t.Fatal(err)
		}
	}
	drain()
	head := git.PushAs(fixture.RepoWidgets, "main", "CI", map[string]string{".github/workflows/t.yml": `on: push
jobs:
  reader:
    runs-on: linux
    steps: [{run: echo}]
  writer:
    runs-on: linux
    permissions:
      statuses: write
    steps: [{run: echo}]
`}, 42)
	drain()

	rt, err := alice.CreateRepoRunnerTokenWithResponse(ctx, "acme", "widgets", client.CreateRunnerToken{})
	want(t, "a runner token", rt, err, 201)
	mux := http.NewServeMux()
	mux.Handle(actions.Prefix+"/", svc.Handler())
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	rc := runnerv1connect.NewRunnerServiceClient(srv.Client(), srv.URL+actions.Prefix)
	reg, err := rc.Register(ctx, connect.NewRequest(&runnerv1.RegisterRequest{Name: "r", Token: rt.JSON201.Token, Labels: []string{"linux:host"}}))
	if err != nil {
		t.Fatal(err)
	}
	auth := func(r connect.AnyRequest) {
		r.Header().Set("x-runner-uuid", reg.Msg.Runner.Uuid)
		r.Header().Set("x-runner-token", reg.Msg.Runner.Token)
	}
	tasks := map[string]*runnerv1.Task{}
	for range 2 {
		req := connect.NewRequest(&runnerv1.FetchTaskRequest{})
		auth(req)
		res, err := rc.FetchTask(ctx, req)
		if err != nil || res.Msg.Task == nil {
			t.Fatalf("fetch: %v %v", res, err)
		}
		tasks[res.Msg.Task.Context.Fields["job"].GetStringValue()] = res.Msg.Task
	}
	tokenOf := func(job string) string {
		t.Helper()
		task := tasks[job]
		tok := task.Context.Fields["token"].GetStringValue()
		if !strings.HasPrefix(tok, actions.JobTokenPrefix) || task.Secrets["GITHUB_TOKEN"] != tok || task.Secrets["GITEA_TOKEN"] != tok {
			t.Fatalf("%s's token %q, secrets %v", job, tok, task.Secrets)
		}
		return tok
	}
	reader, writer := h.as(tokenOf("reader")), h.as(tokenOf("writer"))
	status := func(c *client.ClientWithResponses, name string, code int) {
		t.Helper()
		r, err := c.CreateCommitStatusWithResponse(ctx, "acme", "widgets", head, client.CreateCommitStatus{State: client.StatusSuccess,
			Context: &name})
		want(t, name, r, err, code)
	}
	g, err := reader.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "the reader reads", g, err, 200)
	if g.JSON200.CloneUrl != nil {
		t.Errorf("a clone_url without git: %s", *g.JSON200.CloneUrl)
	}
	status(reader, "the reader writes a status", 403)
	status(writer, "the writer writes a status", 201)
	br, err := writer.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "x", From: "main"})
	want(t, "the writer pushes (contents: read)", br, err, 403)

	var actor, kind, run string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT actor_login, actor_kind, run FROM audit_log WHERE event = 'status.created'`).
		Scan(&actor, &kind, &run); err != nil {
		t.Fatal(err)
	}
	if actor != "actions-acme" || kind != "bot" || !strings.HasPrefix(run, "actions:") {
		t.Fatalf("audit: %s %s %s", actor, kind, run)
	}

	// The writer finishes: its token is dead; the reader's still works.
	up := connect.NewRequest(&runnerv1.UpdateTaskRequest{State: &runnerv1.TaskState{Id: tasks["writer"].Id, Result: runnerv1.Result_RESULT_SUCCESS}})
	auth(up)
	if _, err := rc.UpdateTask(ctx, up); err != nil {
		t.Fatal(err)
	}
	status(writer, "the finished writer writes", 401)
	g, err = reader.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "the reader still reads", g, err, 200)
	// Removing the runner cancels the reader's task, and its token.
	del, err := alice.DeleteRepoRunnerWithResponse(ctx, "acme", "widgets", reg.Msg.Runner.Id, nil)
	want(t, "remove the runner", del, err, 204)
	g, err = reader.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "the cancelled reader reads", g, err, 401)
}

// TestActionsAPI (S4 A4): secrets and variables reach a trusted run's
// tasks, audited and masked; runs, jobs and logs through the API; cancel
// and rerun.
func TestActionsAPI(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	git := h.srv.Git
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"bob": 42}
	svc := actions.NewService(&store.Store{Pool: h.srv.DB.App}, actions.Options{URL: h.ts.URL, Now: func() time.Time { return fixture.Now },
		Secrets: h.srv.Secrets})

	// Secrets and variables.
	sec := func(c *client.ClientWithResponses, org bool, name, value string, code int) {
		t.Helper()
		if org {
			r, err := c.PutOrgSecretWithResponse(ctx, "acme", name, client.PutActionsSecret{Value: value})
			want(t, "org secret "+name, r, err, code)
			return
		}
		r, err := c.PutRepoSecretWithResponse(ctx, "acme", "widgets", name, client.PutActionsSecret{Value: value})
		want(t, "secret "+name, r, err, code)
	}
	sec(alice, false, "deploy_key", "s3cr3t-deploy", 201)
	sec(alice, false, "DEPLOY_KEY", "s3cr3t-deploy-2", 204)
	sec(alice, false, "GITHUB_TOKEN", "x", 400)
	sec(alice, false, "EMPTY", "", 400)
	sec(bob, false, "BOBS", "x", 403)
	sec(h.as(fixture.TokenAgentBob), false, "AGENTS", "x", 403)
	sec(alice, true, "ORG_TOKEN", "org-s3cr3t", 201)
	sec(dave, true, "DAVES", "x", 403)
	for _, v := range []struct {
		org         bool
		name, value string
	}{{true, "REGION", "us"}, {false, "REGION", "eu"}, {true, "TEAM", "core"}} {
		var code int
		var err error
		if v.org {
			r, e := alice.PutOrgVariableWithResponse(ctx, "acme", v.name, client.PutActionsVariable{Value: v.value})
			code, err = r.StatusCode(), e
		} else {
			r, e := alice.PutRepoVariableWithResponse(ctx, "acme", "widgets", v.name, client.PutActionsVariable{Value: v.value})
			code, err = r.StatusCode(), e
		}
		if err != nil || code != 201 {
			t.Fatalf("variable %s: %d %v", v.name, code, err)
		}
	}
	ls, err := alice.ListRepoSecretsWithResponse(ctx, "acme", "widgets")
	want(t, "list secrets", ls, err, 200)
	if len(ls.JSON200.Items) != 1 || ls.JSON200.Items[0].Name != "DEPLOY_KEY" || strings.Contains(string(ls.Body), "s3cr3t") {
		t.Fatalf("secrets %s", ls.Body)
	}
	bl, err := bob.ListRepoSecretsWithResponse(ctx, "acme", "widgets")
	want(t, "bob lists secrets", bl, err, 403)
	var sealed string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT sealed FROM actions_secrets WHERE name = 'DEPLOY_KEY'`).Scan(&sealed); err != nil ||
		strings.Contains(sealed, "s3cr3t") {
		t.Fatalf("stored %q %v", sealed, err)
	}

	// A push runs a workflow of two jobs.
	drain := func() {
		t.Helper()
		if err := h.srv.Pushes(ctx); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.TriggerActions(ctx, svc); err != nil {
			t.Fatal(err)
		}
	}
	drain()
	head := git.PushAs(fixture.RepoWidgets, "main", "CI", map[string]string{".github/workflows/ci.yml": `name: CI
on: push
jobs:
  a:
    runs-on: linux
    steps: [{name: Build, run: echo}, {run: echo two}]
  b:
    needs: a
    runs-on: linux
    steps: [{run: echo}]
`}, 42)
	drain()

	rt, err := alice.CreateRepoRunnerTokenWithResponse(ctx, "acme", "widgets", client.CreateRunnerToken{})
	want(t, "a runner token", rt, err, 201)
	mux := http.NewServeMux()
	mux.Handle(actions.Prefix+"/", svc.Handler())
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	rc := runnerv1connect.NewRunnerServiceClient(srv.Client(), srv.URL+actions.Prefix)
	reg, err := rc.Register(ctx, connect.NewRequest(&runnerv1.RegisterRequest{Name: "r", Token: rt.JSON201.Token, Labels: []string{"linux:host"}}))
	if err != nil {
		t.Fatal(err)
	}
	auth := func(r connect.AnyRequest) {
		r.Header().Set("x-runner-uuid", reg.Msg.Runner.Uuid)
		r.Header().Set("x-runner-token", reg.Msg.Runner.Token)
	}
	fetch := func() *runnerv1.Task {
		t.Helper()
		req := connect.NewRequest(&runnerv1.FetchTaskRequest{})
		auth(req)
		res, err := rc.FetchTask(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return res.Msg.Task
	}
	task := fetch()
	if task == nil || task.Secrets["DEPLOY_KEY"] != "s3cr3t-deploy-2" || task.Secrets["ORG_TOKEN"] != "org-s3cr3t" ||
		task.Vars["REGION"] != "eu" || task.Vars["TEAM"] != "core" {
		t.Fatalf("task %+v", task)
	}
	var detail string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT detail->>'secrets' FROM audit_log WHERE event = 'actions.secrets.delivered'
		AND run LIKE 'actions:%'`).Scan(&detail); err != nil || detail != `["DEPLOY_KEY", "ORG_TOKEN"]` {
		t.Fatalf("delivery audit %q %v", detail, err)
	}
	// Its log is masked of its secrets, as is an output holding one.
	lg := connect.NewRequest(&runnerv1.UpdateLogRequest{TaskId: task.Id, Index: 0, Rows: []*runnerv1.LogRow{
		{Content: "deploying with s3cr3t-deploy-2 to eu"}, {Content: "nothing secret"}}})
	auth(lg)
	if _, err := rc.UpdateLog(ctx, lg); err != nil {
		t.Fatal(err)
	}
	up := connect.NewRequest(&runnerv1.UpdateTaskRequest{State: &runnerv1.TaskState{Id: task.Id,
		Steps: []*runnerv1.StepState{{Id: 0, Result: runnerv1.Result_RESULT_SUCCESS}, {Id: 1}}},
		Outputs: map[string]string{"leak": "key=org-s3cr3t", "ok": "fine"}})
	auth(up)
	if _, err := rc.UpdateTask(ctx, up); err != nil {
		t.Fatal(err)
	}

	runs, err := bob.ListWorkflowRunsWithResponse(ctx, "acme", "widgets", nil)
	want(t, "bob lists runs", runs, err, 200)
	if len(runs.JSON200.Items) != 1 || runs.JSON200.Items[0].Number != 1 || runs.JSON200.Items[0].Status != client.RunRunning ||
		runs.JSON200.Items[0].Sha != head || runs.JSON200.Items[0].Actor == nil || runs.JSON200.Items[0].Actor.Login != "bob" {
		t.Fatalf("runs %s", runs.Body)
	}
	dr, err := dave.ListWorkflowRunsWithResponse(ctx, "acme", "widgets", nil)
	want(t, "dave lists runs", dr, err, 404)
	jobs, err := bob.ListRunJobsWithResponse(ctx, "acme", "widgets", 1)
	want(t, "jobs", jobs, err, 200)
	if len(jobs.JSON200.Items) != 2 || jobs.JSON200.Items[0].Status != client.JobRunning || jobs.JSON200.Items[1].Status != client.JobBlocked {
		t.Fatalf("jobs %s", jobs.Body)
	}
	// Steps are named from the workflow: the runner sends no names.
	if st := jobs.JSON200.Items[0].Steps; st == nil || len(*st) != 2 || deref((*st)[0].Name) != "Build" || deref((*st)[1].Name) != "Run echo two" {
		t.Fatalf("steps %s", jobs.Body)
	}
	jobA := jobs.JSON200.Items[0].Id
	lr, err := bob.GetJobLogsWithResponse(ctx, "acme", "widgets", jobA, nil)
	want(t, "the log", lr, err, 200)
	if len(lr.JSON200.Lines) != 2 || lr.JSON200.Lines[0].Content != "deploying with *** to eu" || lr.JSON200.Complete {
		t.Fatalf("log %s", lr.Body)
	}
	more, err := bob.GetJobLogsWithResponse(ctx, "acme", "widgets", jobA, &client.GetJobLogsParams{Cursor: &lr.JSON200.NextCursor})
	want(t, "the rest of the log", more, err, 200)
	if len(more.JSON200.Lines) != 0 {
		t.Fatalf("more %s", more.Body)
	}
	// Following the log: what's there at once, then what the runner sends
	// next, until the log is complete; dave can't follow it.
	feed, stop := context.WithCancel(ctx)
	defer stop()
	go h.srv.RunJobLogFeed(feed)
	if r, err := dave.StreamJobLogs(ctx, "acme", "widgets", jobA, nil); err != nil || r.StatusCode != 404 {
		t.Fatalf("dave follows: %v %v", r, err)
	} else {
		r.Body.Close()
	}
	sr, err := bob.StreamJobLogs(ctx, "acme", "widgets", jobA, &client.StreamJobLogsParams{Cursor: &lr.JSON200.NextCursor})
	if err != nil || sr.StatusCode != 200 || sr.Header.Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("follow: %v %v", sr, err)
	}
	defer sr.Body.Close()
	dec := json.NewDecoder(sr.Body)
	var chunk client.JobLog
	if err := dec.Decode(&chunk); err != nil || len(chunk.Lines) != 0 || chunk.Complete {
		t.Fatalf("the first chunk: %+v %v", chunk, err)
	}
	lg = connect.NewRequest(&runnerv1.UpdateLogRequest{TaskId: task.Id, Index: 2, Rows: []*runnerv1.LogRow{{Content: "done"},
		{Content: "::warning file=./src/a.go,line=3,endLine=4,title=Vet::bad%0Athing"}}, NoMore: true})
	auth(lg)
	if _, err := rc.UpdateLog(ctx, lg); err != nil {
		t.Fatal(err)
	}
	var got []string
	for !chunk.Complete {
		chunk = client.JobLog{}
		if err := dec.Decode(&chunk); err != nil {
			t.Fatalf("following: %v (got %q)", err, got)
		}
		for _, l := range chunk.Lines {
			got = append(got, l.Content)
		}
	}
	if len(got) != 2 || got[0] != "done" {
		t.Fatalf("followed: %q", got)
	}
	if err := dec.Decode(&chunk); err != io.EOF {
		t.Fatalf("the stream goes on after the log is complete: %v", err)
	}
	// The job is a check run of the commit, which its workflow command
	// annotated; its commit status names it.
	crs, err := bob.ListCommitCheckRunsWithResponse(ctx, "acme", "widgets", head)
	want(t, "the commit's check runs", crs, err, 200)
	var jobRun *client.CheckRun
	for i, c := range crs.JSON200.CheckRuns {
		if c.WorkflowJob != nil && c.WorkflowJob.JobId == jobA {
			jobRun = &crs.JSON200.CheckRuns[i]
		}
	}
	if jobRun == nil || jobRun.Status != client.CheckInProgress || jobRun.Annotations.Warning != 1 || jobRun.Creator != nil {
		t.Fatalf("the job's check run: %s", crs.Body)
	}
	an, err := bob.ListCheckRunAnnotationsWithResponse(ctx, "acme", "widgets", jobRun.Id, nil)
	want(t, "its annotations", an, err, 200)
	if a := an.JSON200.Items; len(a) != 1 || a[0].Path != "src/a.go" || a[0].StartLine != 3 || a[0].EndLine != 4 || a[0].Title != "Vet" ||
		a[0].Message != "bad\nthing" || a[0].AnnotationLevel != client.AnnotationWarning {
		t.Fatalf("annotations %s", an.Body)
	}
	cst, err := bob.GetCombinedStatusWithResponse(ctx, "acme", "widgets", head)
	want(t, "the combined status", cst, err, 200)
	named := false
	for _, x := range cst.JSON200.Statuses {
		named = named || (x.CheckRunId != nil && *x.CheckRunId == jobRun.Id && x.Context == jobRun.Name)
	}
	if !named {
		t.Fatalf("no status names the job's run: %s", cst.Body)
	}
	if ur, err := bob.UpdateCheckRunWithResponse(ctx, "acme", "widgets", jobRun.Id, client.UpdateCheckRun{
		Conclusion: ptr(client.ConclusionSuccess)}); err != nil || ur.StatusCode() != 403 {
		t.Fatalf("bob updates the job's run: %v %d %s", err, ur.StatusCode(), ur.Body)
	}
	var outputs string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT outputs::text FROM workflow_jobs WHERE id = $1`, jobA).Scan(&outputs); err != nil ||
		outputs != `{"ok": "fine"}` {
		t.Fatalf("outputs %s %v", outputs, err)
	}

	// Cancel: bob (write) may, dave can't see it; the runner learns.
	dc, err := dave.CancelWorkflowRunWithResponse(ctx, "acme", "widgets", 1)
	want(t, "dave cancels", dc, err, 404)
	rd, err := h.as(fixture.TokenBob).GetWorkflowRunWithResponse(ctx, "acme", "widgets", 1)
	want(t, "get", rd, err, 200)
	cn, err := bob.CancelWorkflowRunWithResponse(ctx, "acme", "widgets", 1)
	want(t, "bob cancels", cn, err, 202)
	if cn.JSON202.Status != client.RunCancelled {
		t.Fatalf("cancelled %s", cn.Body)
	}
	up = connect.NewRequest(&runnerv1.UpdateTaskRequest{State: &runnerv1.TaskState{Id: task.Id}})
	auth(up)
	res, err := rc.UpdateTask(ctx, up)
	if err != nil || res.Msg.State.Result != runnerv1.Result_RESULT_CANCELLED {
		t.Fatalf("the runner's view: %v %v", res, err)
	}
	again, err := bob.CancelWorkflowRunWithResponse(ctx, "acme", "widgets", 1)
	want(t, "cancel again", again, err, 409)
	st, err := bob.GetCombinedStatusWithResponse(ctx, "acme", "widgets", head)
	want(t, "statuses", st, err, 200)
	for _, s := range st.JSON200.Statuses {
		if s.State != client.StatusError || !strings.HasPrefix(s.Description, "Cancelled") {
			t.Errorf("status %s: %s %s", s.Context, s.State, s.Description)
		}
	}

	// Rerun the failed (here, cancelled) jobs: a new attempt, a new task.
	rr, err := bob.RerunFailedJobsWithResponse(ctx, "acme", "widgets", 1)
	want(t, "rerun", rr, err, 201)
	if rr.JSON201.Attempt != 2 || rr.JSON201.Status != client.RunQueued {
		t.Fatalf("rerun %s", rr.Body)
	}
	busy, err := bob.RerunWorkflowRunWithResponse(ctx, "acme", "widgets", 1)
	want(t, "rerun while it runs", busy, err, 409)
	second := fetch()
	if second == nil || second.Context.Fields["job"].GetStringValue() != "a" || second.Id == task.Id {
		t.Fatalf("the second task %+v", second)
	}
	var events []string
	for _, a := range h.srv.Audit(t) {
		if strings.HasPrefix(a.Event, "workflow.run.") || strings.HasPrefix(a.Event, "actions.") {
			events = append(events, a.Event)
		}
	}
	if !slices.Contains(events, "workflow.run.cancelled") || !slices.Contains(events, "workflow.run.rerun") ||
		!slices.Contains(events, "actions.secret.set") || !slices.Contains(events, "actions.variable.set") {
		t.Fatalf("audit %v", events)
	}

	// The rerun's a fails, so b is cancelled and the run done.
	done := connect.NewRequest(&runnerv1.UpdateTaskRequest{State: &runnerv1.TaskState{Id: second.Id, Result: runnerv1.Result_RESULT_FAILURE}})
	auth(done)
	if _, err := rc.UpdateTask(ctx, done); err != nil {
		t.Fatal(err)
	}

	// A run that isn't trusted gets neither secrets nor variables.
	actor := uuid.MustParse(fixture.Bob)
	if _, _, err := svc.Enqueue(ctx, actions.Run{Repo: uuid.MustParse(fixture.RepoWidgets), Workflow: "f.yml", Name: "fork",
		Event: "pull_request", Ref: "refs/pull/1/head", Sha: head, Source: head, Actor: &actor, Trust: "fork",
		Jobs: []actions.Job{{Key: "f", Name: "f", Payload: []byte("{}"), RunsOn: []string{"linux"}, Class: "standard"}}}); err != nil {
		t.Fatal(err)
	}
	tk := fetch()
	if tk == nil || tk.Context.Fields["job"].GetStringValue() != "f" {
		t.Fatalf("the fork's task %+v", tk)
	}
	if len(tk.Vars) != 0 || tk.Secrets["DEPLOY_KEY"] != "" || tk.Secrets["GITHUB_TOKEN"] == "" {
		t.Fatalf("the fork's task: secrets %v vars %v", keys(tk.Secrets), tk.Vars)
	}

	// Removing them.
	d1, err := alice.DeleteRepoSecretWithResponse(ctx, "acme", "widgets", "deploy_key")
	want(t, "delete the secret", d1, err, 204)
	d2, err := alice.DeleteRepoSecretWithResponse(ctx, "acme", "widgets", "DEPLOY_KEY")
	want(t, "delete it again", d2, err, 404)
	d3, err := alice.DeleteOrgVariableWithResponse(ctx, "acme", "TEAM")
	want(t, "delete the org's variable", d3, err, 204)
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
