package actions_test

import (
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/actions"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestFailFast: when one of a fail-fast matrix's jobs fails, its siblings
// still queued or running are cancelled (the running one's runner is told
// so), and a job that needs the matrix is skipped; a matrix with
// fail-fast off runs on, and another job's failure doesn't touch the
// matrix.
func TestFailFast(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	widgets := uuid.MustParse(fixture.RepoWidgets)
	tok, err := e.token(fixture.Alice, nil, &widgets, "standard")
	if err != nil {
		t.Fatal(err)
	}
	r := e.register(tok, "runner", []string{"hagane-test"}, false)
	payload := []byte("jobs: {build: {runs-on: x, steps: [{run: echo}]}}")
	job := func(key, name string, failFast bool, needs ...string) actions.Job {
		return actions.Job{Key: key, Name: name, Payload: payload, RunsOn: []string{"hagane-test"}, Class: "standard",
			Needs: needs, FailFast: failFast}
	}
	enqueue := func(jobs ...actions.Job) int64 {
		t.Helper()
		id, _, err := e.svc.Enqueue(ctx, actions.Run{Repo: widgets, Workflow: ".github/workflows/ci.yml", Name: "CI",
			Event: "push", Ref: "refs/heads/main", Sha: "abc123", Source: "abc123", Trust: "trusted", Jobs: jobs})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	statuses := func(run int64) map[string]string {
		t.Helper()
		rows, err := e.d.Super.Query(ctx, `SELECT name, status FROM workflow_jobs WHERE run_id = $1`, run)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var n, s string
			if err := rows.Scan(&n, &s); err != nil {
				t.Fatal(err)
			}
			out[n] = s
		}
		return out
	}
	// take takes the run's next task; finish reports its result, and
	// returns the result Hagane answers with.
	take := func() *runnerv1.Task {
		t.Helper()
		task := r.fetch(t, 0).Task
		if task == nil {
			t.Fatal("no task")
		}
		return task
	}
	finish := func(task *runnerv1.Task, res runnerv1.Result) runnerv1.Result {
		t.Helper()
		req := connect.NewRequest(&runnerv1.UpdateTaskRequest{State: &runnerv1.TaskState{Id: task.Id, Result: res}})
		r.call(req)
		out, err := r.c.UpdateTask(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return out.Msg.State.Result
	}
	check := func(what string, run int64, want map[string]string) {
		t.Helper()
		got := statuses(run)
		for n, s := range want {
			if got[n] != s {
				t.Errorf("%s: %s is %s, want %s (%v)", what, n, got[n], s, got)
			}
		}
	}

	// Fail-fast on: two of three running, one fails.
	run := enqueue(job("build", "build (a)", true), job("build", "build (b)", true), job("build", "build (c)", true),
		job("lint", "lint", false), job("after", "after", false, "build"))
	a, b := take(), take()
	if res := finish(a, runnerv1.Result_RESULT_FAILURE); res != runnerv1.Result_RESULT_FAILURE {
		t.Fatalf("the failed task: %v", res)
	}
	check("fail-fast", run, map[string]string{"build (a)": "failure", "build (b)": "cancelled", "build (c)": "cancelled",
		"lint": "queued", "after": "skipped"})
	// The sibling's runner hears it was cancelled at its next report.
	if res := finish(b, runnerv1.Result_RESULT_SUCCESS); res != runnerv1.Result_RESULT_CANCELLED {
		t.Errorf("the running sibling: %v", res)
	}
	finish(take(), runnerv1.Result_RESULT_SUCCESS) // lint
	if s := e.runStatus(run); s != "failure" {
		t.Errorf("the run is %s", s)
	}

	// Fail-fast off: the rest run on; another job's failure doesn't cancel
	// a fail-fast matrix either.
	run = enqueue(job("build", "build (a)", false), job("build", "build (b)", false),
		job("lint", "lint", true), job("test", "test (a)", true), job("test", "test (b)", true))
	a = take()
	finish(a, runnerv1.Result_RESULT_FAILURE)
	check("fail-fast off", run, map[string]string{"build (a)": "failure", "build (b)": "queued", "lint": "queued",
		"test (a)": "queued", "test (b)": "queued"})
	for range 4 {
		task := take()
		res := runnerv1.Result_RESULT_SUCCESS
		if task.Context.Fields["job"].GetStringValue() == "lint" {
			res = runnerv1.Result_RESULT_FAILURE // a one-job "matrix": it has no siblings
		}
		finish(task, res)
	}
	check("fail-fast off", run, map[string]string{"build (b)": "success", "lint": "failure", "test (a)": "success",
		"test (b)": "success"})
}
