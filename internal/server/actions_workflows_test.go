package server_test

import (
	"slices"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

const nightlyCI = `name: Nightly
on:
  schedule:
    - cron: '0 3 * * *'
  workflow_dispatch:
    inputs:
      env: {type: choice, options: [staging, prod], required: true, description: Where}
      dry: {type: boolean, default: "true"}
jobs:
  build:
    runs-on: linux
    steps: [{run: build}]
`

const pushOnly = `name: CI
on: push
jobs:
  test:
    runs-on: linux
    steps: [{run: test}]
`

// TestActionsWorkflows (S4 A7): listing a repo's workflows; running one by
// hand, with its inputs checked; disabling one; and its schedule firing.
func TestActionsWorkflows(t *testing.T) {
	t.Parallel()
	r := newActionsRig(t)
	h, git := r.h, r.h.srv.Git
	sql := func(q string, args ...any) {
		t.Helper()
		if _, err := h.srv.DB.Super.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := h.srv.DB.Super.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	sql(`UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob)
	git.UserIDs = map[string]int64{"bob": 42}
	r.drain(t)
	git.PushAs(fixture.RepoWidgets, "main", "Workflows", map[string]string{".github/workflows/nightly.yml": nightlyCI,
		".github/workflows/ci.yml": pushOnly}, 42)
	r.drain(t)
	run := r.runner(t, "widgets", client.RunnerStandard)
	if task := run.next(t, "workflow_dispatch"); task != nil { // finishes the push's CI
		t.Fatalf("a dispatch before any: %v", task)
	}

	// The schedule, from the default branch.
	var next time.Time
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT next_at FROM workflow_schedules WHERE workflow = '.github/workflows/nightly.yml'
		AND cron = '0 3 * * *'`).Scan(&next); err != nil {
		t.Fatalf("no schedule: %v", err)
	}
	if want := time.Date(fixture.Now.Year(), fixture.Now.Month(), fixture.Now.Day(), 3, 0, 0, 0, time.UTC); !next.Equal(want) &&
		!next.Equal(want.Add(24*time.Hour)) {
		t.Fatalf("next_at %v", next)
	}

	bob := h.as(fixture.TokenBob)
	ls, err := bob.ListWorkflowsWithResponse(ctx, "acme", "widgets")
	want(t, "list", ls, err, 200)
	if len(ls.JSON200.Items) != 2 {
		t.Fatalf("workflows: %+v", ls.JSON200.Items)
	}
	ci, nightly := ls.JSON200.Items[0], ls.JSON200.Items[1]
	if ci.File != "ci.yml" || ci.Dispatch != nil || ci.State != client.WorkflowStateActive || len(ci.Schedules) != 0 {
		t.Errorf("ci: %+v", ci)
	}
	if nightly.Name != "Nightly" || nightly.Dispatch == nil || len(nightly.Dispatch.Inputs) != 2 ||
		nightly.Dispatch.Inputs[0].Name != "env" || nightly.Dispatch.Inputs[0].Type != client.WorkflowInputChoice ||
		!nightly.Dispatch.Inputs[0].Required || len(nightly.Schedules) != 1 || nightly.Schedules[0].Cron != "0 3 * * *" {
		t.Errorf("nightly: %+v %+v", nightly, nightly.Dispatch)
	}

	// Dispatch: refused, then run.
	for what, c := range map[string]struct {
		file   string
		body   client.DispatchWorkflow
		status int
	}{
		"no such workflow": {"nope.yml", client.DispatchWorkflow{}, 404},
		"no dispatch":      {"ci.yml", client.DispatchWorkflow{}, 400},
		"a missing input":  {"nightly.yml", client.DispatchWorkflow{}, 400},
		"an unknown input": {"nightly.yml", client.DispatchWorkflow{Inputs: &map[string]string{"env": "prod", "x": "1"}}, 400},
		"not a choice":     {"nightly.yml", client.DispatchWorkflow{Inputs: &map[string]string{"env": "dev"}}, 400},
		"no such ref":      {"nightly.yml", client.DispatchWorkflow{Ref: ptr("nope"), Inputs: &map[string]string{"env": "prod"}}, 400},
	} {
		res, err := bob.DispatchWorkflowWithResponse(ctx, "acme", "widgets", c.file, c.body)
		if err == nil && res.StatusCode() != c.status {
			t.Fatalf("%s: %d, want %d: %s", what, res.StatusCode(), c.status, res.Body)
		}
	}
	ro, err := h.as(fixture.TokenBobReadOnly).DispatchWorkflowWithResponse(ctx, "acme", "widgets", "nightly.yml",
		client.DispatchWorkflow{Inputs: &map[string]string{"env": "prod"}})
	want(t, "a read-only dispatch", ro, err, 403)
	dv, err := h.as(fixture.TokenDave).ListWorkflowsWithResponse(ctx, "acme", "widgets")
	want(t, "dave's list", dv, err, 404)
	d, err := bob.DispatchWorkflowWithResponse(ctx, "acme", "widgets", "nightly.yml",
		client.DispatchWorkflow{Inputs: &map[string]string{"env": "prod"}})
	want(t, "dispatch", d, err, 204)
	r.drain(t)
	task := run.next(t, "workflow_dispatch")
	if task == nil {
		t.Fatal("no dispatched run")
	}
	ev := task.Context.Fields["event"].GetStructValue().AsMap()
	in, _ := ev["inputs"].(map[string]any)
	if in["env"] != "prod" || in["dry"] != "true" || ev["ref"] != "refs/heads/main" || task.Context.Fields["actor"].GetStringValue() != "bob" {
		t.Fatalf("the dispatched task's event: %v", ev)
	}
	run.finish(t, task)
	if !slices.ContainsFunc(h.srv.Audit(t), func(a server.AuditRecord) bool {
		return a.Event == "workflow.dispatched" && a.Actor == "bob"
	}) {
		t.Error("no audit record of the dispatch")
	}

	// Disabled: no dispatch, no schedule.
	dis, err := bob.DisableWorkflowWithResponse(ctx, "acme", "widgets", "nightly.yml", nil)
	want(t, "disable", dis, err, 204)
	ls, err = bob.ListWorkflowsWithResponse(ctx, "acme", "widgets")
	want(t, "list", ls, err, 200)
	if ls.JSON200.Items[1].State != client.WorkflowStateDisabled {
		t.Errorf("nightly is %s", ls.JSON200.Items[1].State)
	}
	d, err = bob.DispatchWorkflowWithResponse(ctx, "acme", "widgets", "nightly.yml",
		client.DispatchWorkflow{Inputs: &map[string]string{"env": "prod"}})
	want(t, "a disabled dispatch", d, err, 409)
	sql(`UPDATE workflow_schedules SET next_at = $1`, fixture.Now.Add(-time.Minute))
	if err := h.srv.FireSchedules(ctx, r.svc); err != nil {
		t.Fatal(err)
	}
	if n := count(`SELECT count(*) FROM workflow_runs WHERE event = 'schedule'`); n != 0 {
		t.Fatalf("a disabled workflow's schedule fired: %d", n)
	}
	en, err := bob.EnableWorkflowWithResponse(ctx, "acme", "widgets", "nightly.yml", nil)
	want(t, "enable", en, err, 204)
	nf, err := bob.DisableWorkflowWithResponse(ctx, "acme", "widgets", "nope.yml", nil)
	want(t, "disabling no workflow", nf, err, 404)

	// The schedule fires once, as the default branch, for bob, with
	// default trust; then waits for its next time.
	for range 2 {
		if err := h.srv.FireSchedules(ctx, r.svc); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(`SELECT count(*) FROM workflow_runs WHERE event = 'schedule' AND trust = 'default' AND actor_id = $1
		AND ref = 'refs/heads/main'`, fixture.Bob); n != 1 {
		t.Fatalf("schedule runs: %d", n)
	}
	if n := count(`SELECT count(*) FROM workflow_schedules WHERE next_at > $1`, fixture.Now); n != 1 {
		t.Fatalf("the schedule didn't move on: %d", n)
	}
	var sched *runnerv1.Task
	if sched = run.next(t, "schedule"); sched == nil {
		t.Fatal("no scheduled task")
	}
	if c := sched.Context.Fields["event"].GetStructValue().AsMap()["schedule"]; c != "0 3 * * *" {
		t.Errorf("the scheduled task's event: %v", c)
	}

	// A push to the default branch without it drops the schedule.
	git.PushAs(fixture.RepoWidgets, "main", "No schedule", map[string]string{".github/workflows/nightly.yml": pushOnly}, 42)
	r.drain(t)
	if n := count(`SELECT count(*) FROM workflow_schedules`); n != 0 {
		t.Fatalf("schedules left: %d", n)
	}
}

// TestFixtureWorkflows: serve -fixture's workflows list as the UI expects,
// a dispatch of one makes a run on the fake git, and listWorkflowRuns
// filters by workflow.
func TestFixtureWorkflows(t *testing.T) {
	t.Parallel()
	r := newActionsRig(t)
	h, git := r.h, r.h.srv.Git
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"bob": 42}
	r.drain(t)
	git.SeedWorkflows(fixture.RepoWidgets, 42)
	r.drain(t)

	bob := h.as(fixture.TokenBob)
	ls, err := bob.ListWorkflowsWithResponse(ctx, "acme", "widgets")
	want(t, "list", ls, err, 200)
	byFile := map[string]client.Workflow{}
	for _, w := range ls.JSON200.Items {
		byFile[w.File] = w
	}
	ci, lint, broken := byFile["ci.yml"], byFile["lint.yml"], byFile["broken.yml"]
	if len(byFile) != 3 || ci.Name != "CI" || ci.Dispatch == nil || len(ci.Dispatch.Inputs) != 5 || len(ci.Schedules) != 2 {
		t.Fatalf("ci: %+v", ci)
	}
	types := []client.WorkflowInputType{}
	for _, in := range ci.Dispatch.Inputs {
		types = append(types, in.Type)
	}
	if !slices.Equal(types, []client.WorkflowInputType{client.WorkflowInputString, client.WorkflowInputBoolean,
		client.WorkflowInputChoice, client.WorkflowInputNumber, client.WorkflowInputEnvironment}) {
		t.Errorf("input types: %v", types)
	}
	if lint.Name != "Lint" || lint.Dispatch != nil || lint.Error != nil {
		t.Errorf("lint: %+v", lint)
	}
	if broken.Error == nil || *broken.Error == "" {
		t.Errorf("broken: %+v", broken)
	}

	d, err := bob.DispatchWorkflowWithResponse(ctx, "acme", "widgets", "ci.yml",
		client.DispatchWorkflow{Inputs: &map[string]string{"level": "full"}})
	want(t, "dispatch", d, err, 204)
	r.drain(t)
	for _, c := range []struct {
		workflow string
		events   []string
	}{
		{"ci.yml", []string{"workflow_dispatch", "push"}},
		{".github/workflows/ci.yml", []string{"workflow_dispatch", "push"}},
		{"lint.yml", []string{"push"}},
		{"workflows/ci.yml", nil},
		{"nope.yml", nil},
	} {
		runs, err := bob.ListWorkflowRunsWithResponse(ctx, "acme", "widgets", &client.ListWorkflowRunsParams{Workflow: &c.workflow})
		want(t, "runs of "+c.workflow, runs, err, 200)
		var got []string
		for _, run := range runs.JSON200.Items {
			got = append(got, run.Event)
		}
		if !slices.Equal(got, c.events) {
			t.Errorf("runs of %s: %v, want %v", c.workflow, got, c.events)
		}
	}
}
