package server_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/fixture"
)

const oneJob = "jobs:\n  a:\n    runs-on: linux\n    permissions: {issues: write}\n    steps: [{run: echo}]\n"

func taskEvent(task *runnerv1.Task) map[string]any {
	e, _ := task.Context.AsMap()["event"].(map[string]any)
	return e
}

// ran are the runs for the events that aren't push, oldest first, as "workflow event trust".
func (r *actionsRig) ran(t *testing.T, c *client.ClientWithResponses) []string {
	t.Helper()
	r.drain(t)
	l, err := c.ListWorkflowRunsWithResponse(ctx, "acme", "widgets", nil)
	want(t, "runs", l, err, 200)
	var out []string
	for _, x := range l.JSON200.Items {
		if x.Event != "push" {
			w := x.Workflow[strings.LastIndex(x.Workflow, "/")+1:]
			out = append(out, w+" "+x.Event+" "+string(x.Trust))
		}
	}
	slices.Reverse(out)
	return out
}

func (r *actionsRig) pushFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	sha := r.h.srv.Git.PushAs(fixture.RepoWidgets, "main", "Workflows", files, 42)
	r.drain(t)
	return sha
}

// TestIssueWorkflows: on: issues and on: issue_comment, with GitHub's
// payloads; never for a confidential issue, nor for what a job did itself.
func TestIssueWorkflows(t *testing.T) {
	t.Parallel()
	r := callsRig(t)
	bob := r.h.as(fixture.TokenBob)
	sha := r.pushFiles(t, map[string]string{
		".github/workflows/opened.yml":  "on:\n  issues:\n    types: [opened, labeled]\n" + oneJob,
		".github/workflows/comment.yml": "on: issue_comment\n" + oneJob,
		".github/workflows/broken.yml":  "on: [issues\n",
	})
	run := r.runner(t, "widgets", client.RunnerStandard)
	expect := func(what string, wants ...string) {
		t.Helper()
		if got := r.ran(t, bob); !slices.Equal(got, wants) {
			t.Fatalf("%s:\n got %q\nwant %q", what, got, wants)
		}
	}
	open := func(title, body string, confidential bool) int64 {
		t.Helper()
		i, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: title, Body: &body, Confidential: &confidential})
		want(t, "open", i, err, 201)
		return i.JSON201.Number
	}
	secret := open("Hidden", "xyzzy", true)
	expect("a confidential issue")
	c, err := bob.CreateIssueCommentWithResponse(ctx, "acme", "widgets", secret, client.IssueCommentBody{Body: "plugh"})
	want(t, "comment", c, err, 201)
	expect("its comment")

	// A body too long for a run is cut, not refused.
	n := open("Crash", "It "+strings.Repeat("é\"", 20000), false)
	expect("an issue", "opened.yml issues default")
	task := run.fetch(t)
	e := taskEvent(task)
	is, _ := e["issue"].(map[string]any)
	body, _ := is["body"].(string)
	if e["action"] != "opened" || is["number"] != float64(n) || is["title"] != "Crash" || !strings.HasPrefix(body, "It é") ||
		len(body) > 40<<10 || is["pull_request"] != nil || is["user"].(map[string]any)["login"] != "bob" ||
		!strings.HasSuffix(is["html_url"].(string), "/acme/widgets/issues/"+strconv.FormatInt(n, 10)) {
		is["body"] = len(body)
		t.Fatalf("the event %v", e)
	}
	if g := task.Context.AsMap(); g["sha"] != sha || g["ref"] != "refs/heads/main" || g["actor"] != "bob" {
		t.Fatalf("it ran at %v %v for %v", g["sha"], g["ref"], g["actor"])
	}

	c, err = bob.CreateIssueCommentWithResponse(ctx, "acme", "widgets", n, client.IssueCommentBody{Body: "/retest"})
	want(t, "comment", c, err, 201)
	expect("a comment", "opened.yml issues default", "comment.yml issue_comment default")
	run.end(t, task, ok, nil)
	task = run.fetch(t)
	if e := taskEvent(task); e["comment"].(map[string]any)["body"] != "/retest" || e["issue"].(map[string]any)["title"] != "Crash" {
		t.Fatalf("the comment's event %v", e)
	}
	// The job comments with its own token: that runs nothing.
	c, err = r.h.as(task.Context.Fields["token"].GetStringValue()).CreateIssueCommentWithResponse(ctx, "acme", "widgets", n,
		client.IssueCommentBody{Body: "On it."})
	want(t, "the job's comment", c, err, 201)
	expect("the job's comment", "opened.yml issues default", "comment.yml issue_comment default")
	// Made confidential before the worker saw it: nothing runs.
	c, err = bob.CreateIssueCommentWithResponse(ctx, "acme", "widgets", n, client.IssueCommentBody{Body: "A password"})
	want(t, "comment", c, err, 201)
	yes := true
	u, err := bob.UpdateIssueWithResponse(ctx, "acme", "widgets", n, client.UpdateIssue{Confidential: &yes})
	want(t, "hide", u, err, 200)
	expect("hidden since", "opened.yml issues default", "comment.yml issue_comment default")

	// They're no checks of the commit.
	st, err := bob.GetCombinedStatusWithResponse(ctx, "acme", "widgets", sha)
	want(t, "statuses", st, err, 200)
	for _, s := range st.JSON200.Statuses {
		if strings.Contains(s.Context, "issue") {
			t.Errorf("a status %s", s.Context)
		}
	}
}

// TestWorkflowRunTrigger: on: workflow_run follows the workflows it names,
// and no more than three deep.
func TestWorkflowRunTrigger(t *testing.T) {
	t.Parallel()
	r := callsRig(t)
	bob := r.h.as(fixture.TokenBob)
	sha := r.pushFiles(t, map[string]string{
		".github/workflows/ci.yml":     "name: CI\non: push\n" + oneJob,
		".github/workflows/after.yml":  "name: After\non:\n  workflow_run:\n    workflows: [CI]\n    types: [completed]\n    branches: [main]\n" + oneJob,
		".github/workflows/other.yml":  "name: Other\non:\n  workflow_run:\n    workflows: [CI]\n    types: [completed]\n    branches: [release]\n" + oneJob,
		".github/workflows/loop.yml":   "name: Loop\non:\n  workflow_run:\n    workflows: [After, Loop]\n    types: [completed]\n" + oneJob,
		".github/workflows/unsaid.yml": "name: Unsaid\non: workflow_run\n" + oneJob,
	})
	run := r.runner(t, "widgets", client.RunnerStandard)
	if got := r.ran(t, bob); len(got) != 0 {
		t.Fatalf("before CI finished: %v", got)
	}
	run.end(t, run.fetch(t), failed, nil)
	if got := r.ran(t, bob); !slices.Equal(got, []string{"after.yml workflow_run default"}) {
		t.Fatalf("after CI: %v", got)
	}
	task := run.fetch(t)
	e := taskEvent(task)
	w, _ := e["workflow_run"].(map[string]any)
	if e["action"] != "completed" || w["name"] != "CI" || w["conclusion"] != "failure" || w["head_sha"] != sha || w["head_branch"] != "main" ||
		w["event"] != "push" || w["actor"].(map[string]any)["login"] != "bob" || w["run_number"] != float64(1) {
		t.Fatalf("the event %v", e)
	}
	run.end(t, task, ok, nil)
	for range 6 {
		r.drain(t)
		task := run.fetch(t)
		if task == nil {
			break
		}
		run.end(t, task, ok, nil)
	}
	if got := r.ran(t, bob); !slices.Equal(got, []string{"after.yml workflow_run default", "loop.yml workflow_run default", "loop.yml workflow_run default"}) {
		t.Fatalf("the chain: %v", got)
	}
}

// TestRepositoryDispatch: on: repository_dispatch, by type, with its payload.
func TestRepositoryDispatch(t *testing.T) {
	t.Parallel()
	r := callsRig(t)
	bob := r.h.as(fixture.TokenBob)
	r.pushFiles(t, map[string]string{
		".github/workflows/deploy.yml": "on:\n  repository_dispatch:\n    types: [deploy]\n" + oneJob,
		".github/workflows/any.yml":    "on: repository_dispatch\n" + oneJob,
	})
	send := func(c *client.ClientWithResponses, typ string, payload map[string]any, code int) {
		t.Helper()
		body := client.DispatchRepository{EventType: typ}
		if payload != nil {
			body.ClientPayload = &payload
		}
		d, err := c.DispatchRepositoryWithResponse(ctx, "acme", "widgets", body)
		want(t, "dispatch "+typ, d, err, code)
	}
	send(bob, "build", nil, 204)
	if got := r.ran(t, bob); !slices.Equal(got, []string{"any.yml repository_dispatch default"}) {
		t.Fatalf("build: %v", got)
	}
	run := r.runner(t, "widgets", client.RunnerStandard)
	run.end(t, run.fetch(t), ok, nil)
	send(bob, "deploy", map[string]any{"env": "prod", "n": 3}, 204)
	if got := r.ran(t, bob); len(got) != 3 {
		t.Fatalf("deploy: %v", got)
	}
	e := taskEvent(run.fetch(t))
	if p, _ := e["client_payload"].(map[string]any); e["action"] != "deploy" || p["env"] != "prod" || p["n"] != float64(3) {
		t.Fatalf("the event %v", e)
	}
	send(bob, "", nil, 400)
	send(bob, "x", map[string]any{"a": strings.Repeat("a", 33<<10)}, 400)
	send(bob, "x", map[string]any{"a": "\x00"}, 400)
	// Dense JSON grows as Postgres spaces it out, and still fits.
	dense := make([]int, 16000)
	send(bob, "dense", map[string]any{"a": dense}, 204)
	if got := r.ran(t, bob); len(got) != 4 {
		t.Fatalf("dense: %v", got)
	}
	// Reading isn't enough.
	send(r.h.as(fixture.TokenDave), "deploy", nil, 404)
}
