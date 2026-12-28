package server_test

import (
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/actions"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/fixture"
)

const housekeepCI = `name: CI
on: {push: {paths: [.github/workflows/ci.yml]}}
jobs:
  zombie:
    runs-on: linux
    steps: [{run: hang}]
  slow:
    runs-on: linux
    timeout-minutes: 5
    steps: [{run: sleep}]
  stuck:
    runs-on: nowhere
    steps: [{run: never}]
`

const housekeepOther = `name: Other
on: push
jobs:
  once:
    runs-on: linux
    steps: [{run: echo}]
`

// TestActionsHousekeeping (S4 A7): a round fails zombie and timed-out
// tasks and cancels abandoned jobs, removes offline and spent ephemeral
// runners, deletes expired artifacts and their blobs, and runs past
// retention unless a legal hold covers them.
func TestActionsHousekeeping(t *testing.T) {
	t.Parallel()
	r := newActionsRig(t)
	h, git := r.h, r.h.srv.Git
	sql := func(q string, args ...any) {
		t.Helper()
		if _, err := h.srv.DB.Super.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	sql(`UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob)
	git.UserIDs = map[string]int64{"bob": 42}
	r.drain(t)
	git.PushAs(fixture.RepoWidgets, "main", "CI", map[string]string{".github/workflows/ci.yml": housekeepCI}, 42)
	r.drain(t)

	a := r.runner(t, "widgets", client.RunnerStandard)
	tasks := map[string]*runnerv1.Task{}
	for range 2 {
		task := a.fetch(t)
		if task == nil {
			t.Fatal("too few tasks")
		}
		tasks[jobOf(task)] = task
	}
	zombie, slow := tasks["zombie"], tasks["slow"]
	if zombie == nil || slow == nil {
		t.Fatalf("tasks: %v", tasks)
	}
	var timeout int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT timeout_minutes FROM workflow_jobs WHERE job_key = 'slow'`).Scan(&timeout); err != nil ||
		timeout != 5 {
		t.Fatalf("slow's timeout: %d %v", timeout, err)
	}
	now := fixture.Now
	// Nothing is due yet.
	if n, err := r.svc.Housekeep(ctx); err != nil || n != (actions.Housekept{}) {
		t.Fatalf("a round with nothing due: %+v %v", n, err)
	}
	sql(`UPDATE job_tasks SET updated_at = $2 WHERE id = $1`, zombie.Id, now.Add(-11*time.Minute))
	sql(`UPDATE job_tasks SET started_at = $2 WHERE id = $1`, slow.Id, now.Add(-6*time.Minute))
	sql(`UPDATE workflow_jobs SET queued_at = $1 WHERE job_key = 'stuck'`, now.Add(-25*time.Hour))
	// An expired artifact, its blob in the store.
	sql(`INSERT INTO workflow_artifacts (enterprise_id, org_id, repo_id, run_id, job_id, attempt, name, status, size, blocks, created_at, expires_at)
	     SELECT j.enterprise_id, p.org_id, j.repo_id, j.run_id, j.id, 1, 'old', 'uploaded', 3, '{b}', $1, $1
	     FROM workflow_jobs j JOIN repos p ON p.id = j.repo_id WHERE j.job_key = 'zombie'`, now.Add(-time.Hour))
	sql(`INSERT INTO artifact_blocks (artifact_id, block_id, size, blob_key) SELECT id, 'b', 3, 'artifacts/old/b' FROM workflow_artifacts`)
	if err := h.srv.Blobs.Put(ctx, "artifacts/old/b", strings.NewReader("old"), 3); err != nil {
		t.Fatal(err)
	}

	n, err := r.svc.Housekeep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n.Zombies != 1 || n.TimedOut != 1 || n.Abandoned != 1 || n.Artifacts != 1 || n.Runners != 0 || n.Runs != 0 {
		t.Fatalf("round one: %+v", n)
	}
	status := func(q string, args ...any) string {
		t.Helper()
		var s string
		if err := h.srv.DB.Super.QueryRow(ctx, q, args...).Scan(&s); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return s
	}
	for job, want := range map[string]string{"zombie": "failure", "slow": "failure", "stuck": "cancelled"} {
		if got := status(`SELECT status FROM workflow_jobs WHERE job_key = $1`, job); got != want {
			t.Errorf("%s is %s, want %s", job, got, want)
		}
	}
	if got := status(`SELECT status FROM workflow_runs WHERE workflow = '.github/workflows/ci.yml'`); got != "failure" {
		t.Errorf("the run is %s", got)
	}
	if got := status(`SELECT count(*) FILTER (WHERE revoked_at IS NULL)::text FROM credentials WHERE task_id IN ($1, $2)`,
		zombie.Id, slow.Id); got != "0" {
		t.Errorf("%s stopped tasks' tokens still work", got)
	}
	if _, err := h.srv.Blobs.Get(ctx, "artifacts/old/b"); err == nil {
		t.Error("the expired artifact's blob is still there")
	}
	// The runner, told its task is over, stops it.
	req := connect.NewRequest(&runnerv1.UpdateTaskRequest{State: &runnerv1.TaskState{Id: zombie.Id}})
	a.auth(req)
	if res, err := r.rc.UpdateTask(ctx, req); err != nil || res.Msg.State.Result != runnerv1.Result_RESULT_FAILURE {
		t.Fatalf("the zombie's runner: %v %v", res, err)
	}

	// Runners: an ephemeral one goes once its task has; one unseen for
	// 14 days goes, as on GitHub, and not after a day.
	git.PushAs(fixture.RepoWidgets, "main", "Other", map[string]string{".github/workflows/other.yml": housekeepOther}, 42)
	r.drain(t)
	b := r.runner(t, "widgets", client.RunnerStandard)
	sql(`UPDATE runners SET ephemeral = true WHERE uuid = $1`, b.uuid)
	once := b.next(t, "push")
	if once == nil || jobOf(once) != "once" {
		t.Fatalf("once: %v", once)
	}
	if n, _ := r.svc.Housekeep(ctx); n.Runners != 0 {
		t.Fatalf("a busy runner was removed: %+v", n)
	}
	b.finish(t, once)
	sql(`UPDATE runners SET last_seen_at = $2 WHERE uuid = $1`, a.uuid, now.Add(-13*24*time.Hour))
	if n, _ = r.svc.Housekeep(ctx); n.Runners != 1 {
		t.Fatalf("round three, a runner unseen for 13 days: %+v", n)
	}
	sql(`UPDATE runners SET last_seen_at = $2 WHERE uuid = $1`, a.uuid, now.Add(-15*24*time.Hour))
	if n, _ = r.svc.Housekeep(ctx); n.Runners != 1 {
		t.Fatalf("round four: %+v", n)
	}
	if got := status(`SELECT count(*)::text FROM runners WHERE deleted_at IS NULL`); got != "0" {
		t.Errorf("%s runners left", got)
	}

	// Retention: a run finished over a year ago goes, unless held.
	sql(`UPDATE workflow_runs SET finished_at = $1 WHERE workflow = '.github/workflows/ci.yml'`, now.Add(-366*24*time.Hour))
	if n, _ = r.svc.Housekeep(ctx); n.Runs != 1 {
		t.Fatalf("retention: %+v", n)
	}
	sql(`INSERT INTO legal_holds (enterprise_id, scope, org_id, repo_name, repo_ids, reason, created_at)
	     SELECT enterprise_id, 'repo', org_id, 'widgets', ARRAY[id], 'litigation', $2 FROM repos WHERE id = $1`, fixture.RepoWidgets, now)
	sql(`UPDATE workflow_runs SET finished_at = $1 WHERE workflow = '.github/workflows/other.yml'`, now.Add(-366*24*time.Hour))
	if n, _ = r.svc.Housekeep(ctx); n.Runs != 0 {
		t.Fatalf("a held run was deleted: %+v", n)
	}
	if got := status(`SELECT count(*)::text FROM workflow_runs`); got != "1" {
		t.Errorf("%s runs left", got)
	}
}
