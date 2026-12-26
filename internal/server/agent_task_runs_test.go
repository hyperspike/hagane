package server_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/actions"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/actions/gen/runner/v1/runnerv1connect"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/store"
)

// T2 (00155): a task runs the default branch's workflow on: agent_task,
// for its agent, on an agent runner. The job gets the task's token, which
// reports usage; the run's end ends the task. A task no workflow takes
// stays queued for a claim.
func TestAgentTaskRuns(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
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

	// Without a workflow for it, a task waits to be claimed.
	cr, err := bob.CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "agent-bob", Prompt: ptr("one")})
	want(t, "task 1", cr, err, 201)
	drain()
	if g, _ := bob.GetRepoAgentTaskWithResponse(ctx, "acme", "widgets", 1); g.JSON200.State != "queued" {
		t.Fatalf("with no workflow: %s", g.Body)
	}

	git.PushAs(fixture.RepoWidgets, "main", "agents", map[string]string{
		".github/workflows/other.yml": "on:\n  agent_task:\n    agents: [someone-else]\njobs:\n  x:\n    runs-on: agents\n    steps: [{run: echo}]\n",
		".github/workflows/agent.yml": "on: agent_task\njobs:\n  work:\n    runs-on: agents\n    steps:\n      - run: echo \"${{ github.event.agent_task.prompt }}\"\n",
	}, 42)
	drain()
	cr, err = bob.CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "agent-bob", Prompt: ptr("two")})
	want(t, "task 2", cr, err, 201)
	drain()
	g, _ := bob.GetRepoAgentTaskWithResponse(ctx, "acme", "widgets", 2)
	if g.JSON200.State != "running" || g.JSON200.Runner == nil || *g.JSON200.Runner != "actions" {
		t.Fatalf("with a workflow: %s", g.Body)
	}
	// One run, of the workflow for every agent, as the agent.
	runs, err := alice.ListWorkflowRunsWithResponse(ctx, "acme", "widgets", &client.ListWorkflowRunsParams{})
	want(t, "runs", runs, err, 200)
	var agentRuns int
	for _, r := range runs.JSON200.Items {
		if r.Event == "agent_task" {
			agentRuns++
			if r.Trust != "agent" || r.Actor == nil || r.Actor.Login != "agent-bob" {
				t.Fatalf("the run: %+v", r)
			}
		}
	}
	if agentRuns != 1 {
		t.Fatalf("%d agent_task runs", agentRuns)
	}

	// An agent runner takes it, with the task's token.
	agentClass := client.RunnerClass("agent")
	rt, err := alice.CreateRepoRunnerTokenWithResponse(ctx, "acme", "widgets", client.CreateRunnerToken{Class: &agentClass})
	want(t, "an agent runner token", rt, err, 201)
	mux := http.NewServeMux()
	mux.Handle(actions.Prefix+"/", svc.Handler())
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	rc := runnerv1connect.NewRunnerServiceClient(srv.Client(), srv.URL+actions.Prefix)
	reg, err := rc.Register(ctx, connect.NewRequest(&runnerv1.RegisterRequest{Name: "a", Token: rt.JSON201.Token, Labels: []string{"agents:host"}}))
	if err != nil {
		t.Fatal(err)
	}
	auth := func(r connect.AnyRequest) {
		r.Header().Set("x-runner-uuid", reg.Msg.Runner.Uuid)
		r.Header().Set("x-runner-token", reg.Msg.Runner.Token)
	}
	req := connect.NewRequest(&runnerv1.FetchTaskRequest{})
	auth(req)
	res, err := rc.FetchTask(ctx, req)
	if err != nil || res.Msg.Task == nil {
		t.Fatalf("fetch: %v %v", res, err)
	}
	tok := res.Msg.Task.Secrets["HAGANE_AGENT_TOKEN"]
	if tok == "" {
		t.Fatal("the job has no task token")
	}
	if ev := res.Msg.Task.Context.Fields["event"].GetStructValue().Fields["agent_task"].GetStructValue(); ev.Fields["prompt"].GetStringValue() != "two" ||
		ev.Fields["branch"].GetStringValue() != "agent/agent-bob/2" {
		t.Fatalf("github.event.agent_task: %v", ev)
	}
	rep := client.AgentTaskUsageReport{Model: "m", Cost: ptr(int64(5))}
	if u, _ := h.as(tok).ReportRepoAgentTaskUsageWithResponse(ctx, "acme", "widgets", 2, rep); u.StatusCode() != 200 {
		t.Fatalf("usage with the job's token: %d %s", u.StatusCode(), u.Body)
	}

	// The run's end ends the task, and the token with it.
	up := connect.NewRequest(&runnerv1.UpdateTaskRequest{State: &runnerv1.TaskState{Id: res.Msg.Task.Id, Result: runnerv1.Result_RESULT_SUCCESS}})
	auth(up)
	if _, err := rc.UpdateTask(ctx, up); err != nil {
		t.Fatal(err)
	}
	g, _ = bob.GetRepoAgentTaskWithResponse(ctx, "acme", "widgets", 2)
	if g.JSON200.State != "succeeded" || g.JSON200.FinishedAt == nil {
		t.Fatalf("after the run: %s", g.Body)
	}
	if u, _ := h.as(tok).ReportRepoAgentTaskUsageWithResponse(ctx, "acme", "widgets", 2, rep); u.StatusCode() != 401 {
		t.Fatalf("the token after the run: %d", u.StatusCode())
	}
	// Task 1, made before the workflow, stays the agent's to claim.
	if g, _ := bob.GetRepoAgentTaskWithResponse(ctx, "acme", "widgets", 1); g.JSON200.State != "queued" {
		t.Fatalf("task 1: %s", g.Body)
	}
}
