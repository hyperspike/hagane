package server_test

import (
	"strconv"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

const queueCI = `name: Deploy
on: push
concurrency: ${{ github.workflow }}-${{ github.ref }}
jobs:
  go:
    runs-on: linux
    steps: [{run: deploy}]
`

const cancelCI = `name: CI
on: push
jobs:
  test:
    runs-on: linux
    concurrency: {group: "test-${{ github.ref_name }}", cancel-in-progress: true}
    steps: [{run: test}]
`

const cancelRunCI = `name: Preview
on: push
concurrency: {group: preview, cancel-in-progress: true}
jobs:
  build:
    runs-on: linux
    steps: [{run: build}]
  publish:
    runs-on: linux
    needs: build
    steps: [{run: publish}]
`

// concurrencyRig is a rig with a workflow pushed, and a function to push
// again (a new commit, so a new run).
func concurrencyRig(t *testing.T, workflow string) (*actionsRig, func()) {
	r := newActionsRig(t)
	if _, err := r.h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	r.h.srv.Git.UserIDs = map[string]int64{"bob": 42}
	r.drain(t)
	n := 0
	push := func() {
		t.Helper()
		n++
		r.h.srv.Git.PushAs(fixture.RepoWidgets, "main", "push "+strconv.Itoa(n),
			map[string]string{".github/workflows/ci.yml": workflow, "n.txt": strconv.Itoa(n)}, 42)
		r.drain(t)
	}
	push()
	return r, push
}

func (r *actionsRig) runStatus(t *testing.T, number int) string {
	t.Helper()
	var s string
	if err := r.h.srv.DB.Super.QueryRow(ctx, `SELECT status FROM workflow_runs WHERE number = $1`, number).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// TestActionsConcurrency (S4 A7): a workflow's group runs one run at a
// time and keeps the newest waiting; a job's group with cancel-in-progress
// cancels the one running.
func TestActionsConcurrency(t *testing.T) {
	t.Parallel()
	t.Run("queue", func(t *testing.T) {
		r, push := concurrencyRig(t, queueCI)
		var group string
		if err := r.h.srv.DB.Super.QueryRow(ctx, `SELECT concurrency_group FROM workflow_runs WHERE number = 1`).Scan(&group); err != nil ||
			group != "Deploy-refs/heads/main" {
			t.Fatalf("the group: %q %v", group, err)
		}
		run := r.runner(t, "widgets", client.RunnerStandard)
		first := run.fetch(t)
		if first == nil || first.Context.Fields["run_number"].GetStringValue() != "1" {
			t.Fatalf("first: %v", first)
		}
		push() // run 2 waits behind run 1
		if task := run.fetch(t); task != nil {
			t.Fatalf("run 2 ran beside run 1: %v", task.Context.Fields["run_number"])
		}
		push() // run 3 replaces run 2
		if s := r.runStatus(t, 2); s != "cancelled" {
			t.Fatalf("run 2 is %s", s)
		}
		if s := r.runStatus(t, 1); s != "running" {
			t.Fatalf("run 1 is %s", s)
		}
		if task := run.fetch(t); task != nil {
			t.Fatal("run 3 ran beside run 1")
		}
		run.finish(t, first)
		third := run.fetch(t)
		if third == nil || third.Context.Fields["run_number"].GetStringValue() != "3" {
			t.Fatalf("after run 1: %v", third)
		}
		run.finish(t, third)
		if s := r.runStatus(t, 3); s != "success" {
			t.Fatalf("run 3 is %s", s)
		}
	})
	t.Run("cancel-in-progress", func(t *testing.T) {
		r, push := concurrencyRig(t, cancelCI)
		run := r.runner(t, "widgets", client.RunnerStandard)
		first := run.fetch(t)
		if first == nil {
			t.Fatal("no first task")
		}
		push() // its test job cancels run 1's, running
		if s := r.runStatus(t, 1); s != "cancelled" {
			t.Fatalf("run 1 is %s", s)
		}
		var revoked bool
		if err := r.h.srv.DB.Super.QueryRow(ctx, `SELECT revoked_at IS NOT NULL FROM credentials WHERE task_id = $1`, first.Id).
			Scan(&revoked); err != nil || !revoked {
			t.Fatalf("the cancelled task's token: %v %v", revoked, err)
		}
		second := run.fetch(t)
		if second == nil || second.Context.Fields["run_number"].GetStringValue() != "2" {
			t.Fatalf("second: %v", second)
		}
		var group string
		if err := r.h.srv.DB.Super.QueryRow(ctx, `SELECT concurrency_group FROM workflow_jobs WHERE run_id = $1`,
			second.Context.Fields["run_id"].GetStringValue()).Scan(&group); err != nil || group != "test-main" {
			t.Fatalf("the job's group: %q %v", group, err)
		}
	})
	t.Run("run cancel-in-progress", func(t *testing.T) {
		r, push := concurrencyRig(t, cancelRunCI)
		run := r.runner(t, "widgets", client.RunnerStandard)
		if first := run.fetch(t); first == nil {
			t.Fatal("no first task")
		}
		push()
		if s := r.runStatus(t, 1); s != "cancelled" {
			t.Fatalf("run 1 is %s", s)
		}
		var publish string
		if err := r.h.srv.DB.Super.QueryRow(ctx, `SELECT j.status FROM workflow_jobs j JOIN workflow_runs w ON w.id = j.run_id
			WHERE w.number = 1 AND j.job_key = 'publish'`).Scan(&publish); err != nil || publish != "cancelled" {
			t.Fatalf("run 1's blocked job: %s %v", publish, err)
		}
		second := run.fetch(t)
		if second == nil || second.Context.Fields["run_number"].GetStringValue() != "2" {
			t.Fatalf("second: %v", second)
		}
	})
}
