package server_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/fixture"
)

const checksJob = "jobs:\n  a:\n    runs-on: linux\n    permissions: {checks: write, contents: write}\n    steps: [{run: echo}]\n"

// expectRuns fails unless the runs for events other than push are wants.
func (r *actionsRig) expectRuns(t *testing.T, c *client.ClientWithResponses, what string, wants ...string) {
	t.Helper()
	if got := r.ran(t, c); !slices.Equal(got, wants) {
		t.Fatalf("%s:\n got %q\nwant %q", what, got, wants)
	}
}

// asJob gives the enterprise's Actions bot, a job's own token, the gitdb
// id 43, so that pushes as 43 are a job's.
func (r *actionsRig) asJob(t *testing.T) {
	t.Helper()
	if _, err := r.h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 43
		WHERE id = (SELECT actions_bot FROM enterprises WHERE id = $1)`, fixture.EnterpriseAcme); err != nil {
		t.Fatal(err)
	}
}

func token(task *runnerv1.Task) string { return task.Context.Fields["token"].GetStringValue() }

// TestRefWorkflows: on: create runs at a new branch or tag, as its push
// does; on: delete at the default branch. What a job's own token pushes
// runs neither.
func TestRefWorkflows(t *testing.T) {
	t.Parallel()
	r := callsRig(t)
	bob := r.h.as(fixture.TokenBob)
	main := r.pushFiles(t, map[string]string{
		".github/workflows/create.yml": "on: create\n" + oneJob,
		".github/workflows/delete.yml": "on:\n  delete:\n" + oneJob,
		".github/workflows/broken.yml": "on: [create\n",
	})
	run := r.runner(t, "widgets", client.RunnerStandard)

	// A branch made through the API.
	cb, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "feat", From: "main"})
	want(t, "a branch", cb, err, 201)
	r.expectRuns(t, bob, "a new branch", "create.yml create trusted")
	task := run.next(t, "create")
	e, g := taskEvent(task), task.Context.AsMap()
	if e["ref"] != "feat" || e["ref_type"] != "branch" || e["master_branch"] != "main" || e["pusher_type"] != "user" ||
		g["ref"] != "refs/heads/feat" || g["sha"] != main || g["ref_name"] != "feat" || g["actor"] != "bob" {
		t.Fatalf("the branch's event %v at %v %v", e, g["ref"], g["sha"])
	}
	run.end(t, task, ok, nil)

	// A tag pushed over git.
	r.h.srv.Git.TagAs(fixture.RepoWidgets, "v1.0.0", main, 42)
	r.expectRuns(t, bob, "a new tag", "create.yml create trusted", "create.yml create trusted")
	task = run.next(t, "create")
	if e, g := taskEvent(task), task.Context.AsMap(); e["ref"] != "v1.0.0" || e["ref_type"] != "tag" || g["ref"] != "refs/tags/v1.0.0" ||
		g["ref_type"] != "tag" {
		t.Fatalf("the tag's event %v at %v", e, g["ref"])
	}
	run.end(t, task, ok, nil)

	// Deleting runs the default branch's workflows, at its tip.
	d, err := bob.DeleteBranchWithResponse(ctx, "acme", "widgets", "feat", nil)
	want(t, "delete", d, err, 204)
	r.expectRuns(t, bob, "a deleted branch", "create.yml create trusted", "create.yml create trusted", "delete.yml delete default")
	task = run.next(t, "delete")
	if e, g := taskEvent(task), task.Context.AsMap(); e["ref"] != "feat" || e["ref_type"] != "branch" || g["ref"] != "refs/heads/main" ||
		g["sha"] != main || g["actor"] != "bob" {
		t.Fatalf("the deletion's event %v at %v %v", e, g["ref"], g["sha"])
	}
	run.end(t, task, ok, nil)

	// A job's own token makes and deletes tags: nothing runs.
	r.asJob(t)
	r.h.srv.Git.TagAs(fixture.RepoWidgets, "v2.0.0", main, 43)
	r.h.srv.Git.TagAs(fixture.RepoWidgets, "v1.0.0", "", 43)
	r.expectRuns(t, bob, "a job's tags", "create.yml create trusted", "create.yml create trusted", "delete.yml delete default")
	var byBot bool
	if err := r.h.srv.DB.Super.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM events v JOIN enterprises e ON e.actions_bot = v.actor_id
		WHERE v.type = 'push.created' AND v.payload->>'ref' = 'refs/tags/v2.0.0')`).Scan(&byBot); err != nil || !byBot {
		t.Fatalf("the job's tag isn't the bot's: %v", err)
	}
	// And someone deleting a tag runs it.
	r.h.srv.Git.TagAs(fixture.RepoWidgets, "v2.0.0", "", 42)
	r.expectRuns(t, bob, "a deleted tag", "create.yml create trusted", "create.yml create trusted", "delete.yml delete default",
		"delete.yml delete default")

	// delete's runs are no checks of main; create's check what they ran at.
	st, err := bob.GetCombinedStatusWithResponse(ctx, "acme", "widgets", main)
	want(t, "statuses", st, err, 200)
	for _, s := range st.JSON200.Statuses {
		if strings.Contains(s.Context, "(delete)") {
			t.Errorf("a status %s", s.Context)
		}
	}
}

// TestLabelAndForkWorkflows: on: label by type, with GitHub's changes;
// on: fork in the source, with the fork as forkee.
func TestLabelAndForkWorkflows(t *testing.T) {
	t.Parallel()
	r := callsRig(t)
	alice, bob := r.h.as(fixture.TokenAlice), r.h.as(fixture.TokenBob)
	main := r.pushFiles(t, map[string]string{
		".github/workflows/label.yml": "on:\n  label:\n    types: [created, edited]\n" + oneJob,
		".github/workflows/fork.yml":  "on: fork\n" + oneJob,
	})
	run := r.runner(t, "widgets", client.RunnerStandard)

	desc := "Broken"
	l, err := alice.CreateLabelWithResponse(ctx, "acme", "widgets", client.CreateLabel{Name: "kind/bug", Color: "#d73a4a", Description: &desc})
	want(t, "a label", l, err, 201)
	r.expectRuns(t, alice, "a label", "label.yml label default")
	task := run.next(t, "label")
	lb, _ := taskEvent(task)["label"].(map[string]any)
	if e := taskEvent(task); e["action"] != "created" || lb["name"] != "kind/bug" || lb["color"] != "d73a4a" || lb["description"] != "Broken" ||
		lb["id"] != l.JSON201.Id.String() {
		t.Fatalf("the label's event %v", e)
	}
	if g := task.Context.AsMap(); g["ref"] != "refs/heads/main" || g["sha"] != main || g["actor"] != "alice" {
		t.Fatalf("it ran at %v %v for %v", g["ref"], g["sha"], g["actor"])
	}
	run.end(t, task, ok, nil)

	name := "kind/defect"
	u, err := alice.UpdateLabelWithResponse(ctx, "acme", "widgets", l.JSON201.Id, client.UpdateLabel{Name: &name})
	want(t, "rename", u, err, 200)
	r.expectRuns(t, alice, "renamed", "label.yml label default", "label.yml label default")
	task = run.next(t, "label")
	e := taskEvent(task)
	ch, _ := e["changes"].(map[string]any)
	if was, _ := ch["name"].(map[string]any); e["action"] != "edited" || was["from"] != "kind/bug" || len(ch) != 1 ||
		e["label"].(map[string]any)["name"] != "kind/defect" {
		t.Fatalf("the edit's event %v", e)
	}
	// A job's own token makes a label: nothing runs.
	jl, err := r.h.as(token(task)).CreateLabelWithResponse(ctx, "acme", "widgets", client.CreateLabel{Name: "bot", Color: "#000000"})
	want(t, "the job's label", jl, err, 201)
	run.end(t, task, ok, nil)
	r.expectRuns(t, alice, "the job's label", "label.yml label default", "label.yml label default")
	dl, err := alice.DeleteLabelWithResponse(ctx, "acme", "widgets", l.JSON201.Id)
	want(t, "delete", dl, err, 204)
	r.expectRuns(t, alice, "deleted, which types: leaves out", "label.yml label default", "label.yml label default")

	fk, err := bob.CreateForkWithResponse(ctx, "acme", "widgets", nil, client.CreateFork{})
	want(t, "a fork", fk, err, 202)
	r.expectRuns(t, alice, "a fork", "label.yml label default", "label.yml label default", "fork.yml fork default")
	task = run.next(t, "fork")
	f, _ := taskEvent(task)["forkee"].(map[string]any)
	if f["full_name"] != "bob/widgets" || f["fork"] != true || f["owner"].(map[string]any)["login"] != "bob" ||
		!strings.HasSuffix(f["html_url"].(string), "/bob/widgets") {
		t.Fatalf("the fork's event %v", taskEvent(task))
	}
	if g := task.Context.AsMap(); g["repository"] != "acme/widgets" || g["ref"] != "refs/heads/main" || g["sha"] != main || g["actor"] != "bob" {
		t.Fatalf("it ran in %v at %v %v for %v", g["repository"], g["ref"], g["sha"], g["actor"])
	}
}

// TestCheckWorkflows: on: check_run and on: check_suite, for check runs
// posted through the API. Actions' own jobs' runs, and what a job posts
// with its own token, run nothing: no workflow starts itself.
func TestCheckWorkflows(t *testing.T) {
	t.Parallel()
	r := callsRig(t)
	alice := r.h.as(fixture.TokenAlice)
	sha := r.pushFiles(t, map[string]string{
		".github/workflows/check.yml": "on:\n  check_run:\n    types: [created, completed, rerequested]\n" + checksJob,
		".github/workflows/suite.yml": "on:\n  check_suite:\n    types: [completed]\n" + oneJob,
		".github/workflows/ci.yml":    "on: push\n" + oneJob,
	})
	run := r.runner(t, "widgets", client.RunnerStandard)
	// CI's job is a check run, which makes no events.
	ci := run.next(t, "push")
	run.end(t, ci, ok, nil)
	r.expectRuns(t, alice, "Actions' own check runs")

	queued := client.CheckQueued
	lint, err := alice.CreateCheckRunWithResponse(ctx, "acme", "widgets", client.CreateCheckRun{Name: "lint", HeadSha: sha, Status: &queued})
	want(t, "lint", lint, err, 201)
	r.expectRuns(t, alice, "a check run", "check.yml check_run default")
	task := run.next(t, "check_run")
	e := taskEvent(task)
	cr, _ := e["check_run"].(map[string]any)
	suite, _ := cr["check_suite"].(map[string]any)
	if e["action"] != "created" || cr["name"] != "lint" || cr["head_sha"] != sha || cr["status"] != "queued" || cr["conclusion"] != nil ||
		cr["id"] != lint.JSON201.Id.String() || cr["app"].(map[string]any)["slug"] != "alice" || suite["id"] == "" ||
		!strings.HasSuffix(cr["html_url"].(string), "/acme/widgets/checks/"+lint.JSON201.Id.String()) {
		t.Fatalf("the check run's event %v", e)
	}
	if g := task.Context.AsMap(); g["ref"] != "refs/heads/main" || g["sha"] != sha || g["actor"] != "alice" {
		t.Fatalf("it ran at %v %v for %v", g["ref"], g["sha"], g["actor"])
	}

	// The job posts and completes a check run with its own token: nothing
	// runs, for the run nor for its suite.
	success, failure := client.ConclusionSuccess, client.ConclusionFailure
	jc, err := r.h.as(token(task)).CreateCheckRunWithResponse(ctx, "acme", "widgets", client.CreateCheckRun{Name: "from a job", HeadSha: sha,
		Conclusion: &success})
	want(t, "the job's check run", jc, err, 201)
	run.end(t, task, ok, nil)
	r.expectRuns(t, alice, "the job's check run", "check.yml check_run default")

	// One created completed is created and completed; its suite isn't, as
	// lint is still queued.
	tc, err := alice.CreateCheckRunWithResponse(ctx, "acme", "widgets", client.CreateCheckRun{Name: "test", HeadSha: sha, Conclusion: &success})
	want(t, "test", tc, err, 201)
	r.expectRuns(t, alice, "a completed check run", "check.yml check_run default", "check.yml check_run default", "check.yml check_run default")
	// lint completes, and so does alice's suite.
	up, err := alice.UpdateCheckRunWithResponse(ctx, "acme", "widgets", lint.JSON201.Id, client.UpdateCheckRun{Conclusion: &failure})
	want(t, "lint done", up, err, 200)
	r.expectRuns(t, alice, "the suite", "check.yml check_run default", "check.yml check_run default", "check.yml check_run default",
		"check.yml check_run default", "suite.yml check_suite default")
	var actions []string
	for {
		task := run.fetch(t)
		if task == nil {
			break
		}
		e := taskEvent(task)
		if s, ok := e["check_suite"].(map[string]any); ok && task.Context.Fields["event_name"].GetStringValue() == "check_suite" {
			if e["action"] != "completed" || s["conclusion"] != "failure" || s["status"] != "completed" || s["head_sha"] != sha ||
				s["latest_check_runs_count"] != float64(2) || s["app"].(map[string]any)["slug"] != "alice" || s["id"] != suite["id"] {
				t.Fatalf("the suite's event %v", e)
			}
			actions = append(actions, "suite")
		} else {
			cr := e["check_run"].(map[string]any)
			actions = append(actions, cr["name"].(string)+" "+e["action"].(string))
		}
		run.end(t, task, ok, nil)
	}
	slices.Sort(actions)
	if !slices.Equal(actions, []string{"lint completed", "suite", "test completed", "test created"}) {
		t.Fatalf("the events: %v", actions)
	}

	// Asked for again.
	rr, err := alice.RerequestCheckRunWithResponse(ctx, "acme", "widgets", lint.JSON201.Id)
	want(t, "rerequest", rr, err, 204)
	r.expectRuns(t, alice, "rerequested", "check.yml check_run default", "check.yml check_run default", "check.yml check_run default",
		"check.yml check_run default", "suite.yml check_suite default", "check.yml check_run default")
	if e := taskEvent(run.next(t, "check_run")); e["action"] != "rerequested" || e["check_run"].(map[string]any)["name"] != "lint" {
		t.Fatalf("the rerequest's event %v", e)
	}
	// An Actions job's is rerun as a job; a reader can't ask.
	runs, err := alice.ListCommitCheckRunsWithResponse(ctx, "acme", "widgets", sha)
	want(t, "check runs", runs, err, 200)
	var job *client.CheckRun
	for i, c := range runs.JSON200.CheckRuns {
		if c.WorkflowJob != nil {
			job = &runs.JSON200.CheckRuns[i]
		}
	}
	if job == nil {
		t.Fatalf("no job's check run in %s", runs.Body)
	}
	rj, err := alice.RerequestCheckRunWithResponse(ctx, "acme", "widgets", job.Id)
	want(t, "a job's", rj, err, 409)
	rd, err := r.h.as(fixture.TokenDave).RerequestCheckRunWithResponse(ctx, "acme", "widgets", lint.JSON201.Id)
	if err != nil || rd.StatusCode() != 403 && rd.StatusCode() != 404 {
		t.Fatalf("a reader's: %v %v", rd.StatusCode(), err)
	}

	// None of these runs is a check of main.
	st, err := alice.GetCombinedStatusWithResponse(ctx, "acme", "widgets", sha)
	want(t, "statuses", st, err, 200)
	for _, s := range st.JSON200.Statuses {
		if strings.Contains(s.Context, "(check_") {
			t.Errorf("a status %s", s.Context)
		}
	}
}
