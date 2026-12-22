package server_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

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
	if r := runs(); len(r) != 3 || r[2] != "pull_request refs/heads/feature/x queued" {
		t.Fatalf("the pull request: %v", r)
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
		"pull_request refs/heads/feature/x failure"}) {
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
	del, err := alice.DeleteRepoRunnerWithResponse(ctx, "acme", "widgets", reg.Msg.Runner.Id)
	want(t, "remove the runner", del, err, 204)
	g, err = reader.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "the cancelled reader reads", g, err, 401)
}
