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

// policy.yaml's acceptance, as a concurrency group the planner evaluates
// against the run's github.event.
const labelWorkflow = `name: Labels
on:
  pull_request:
    types: [labeled, unlabeled]
concurrency:
  group: accepted-${{ contains(github.event.pull_request.labels.*.name, 'security-review') }}
` + oneJob

// tasks takes every task the runner is handed, finishing each, by its
// workflow's name.
func (rr *rigRunner) tasks(t *testing.T) map[string]*runnerv1.Task {
	t.Helper()
	out := map[string]*runnerv1.Task{}
	for task := rr.fetch(t); task != nil; task = rr.fetch(t) {
		out[task.Context.Fields["workflow"].GetStringValue()] = task
		rr.finish(t, task)
	}
	return out
}

// TestPullRequestTypes (#23): a label, an edit and a draft's change start
// the pull_request runs of the workflows whose types: name them, and only
// those; every pull_request run's github.event is GitHub's, with the
// labels policy.yaml reads, and github.head_ref and base_ref are set.
func TestPullRequestTypes(t *testing.T) {
	t.Parallel()
	r := callsRig(t)
	bob := r.h.as(fixture.TokenBob)
	r.pushFiles(t, map[string]string{
		".github/workflows/ci.yml":     "name: CI\non: pull_request\n" + oneJob,
		".github/workflows/labels.yml": labelWorkflow,
		".github/workflows/ready.yml":  "name: Ready\non:\n  pull_request:\n    types: [ready_for_review, edited]\n" + oneJob,
		".github/workflows/issues.yml": "name: Issues\non:\n  issues:\n    types: [labeled]\n" + oneJob,
	})
	run := r.runner(t, "widgets", client.RunnerStandard)
	lb, err := bob.CreateLabelWithResponse(ctx, "acme", "widgets", client.CreateLabel{Name: "security-review", Color: "#d73a4a"})
	want(t, "a label", lb, err, 201)
	br, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "loosen", From: "main"})
	want(t, "a branch", br, err, 201)
	head := r.h.srv.Git.PushAs(fixture.RepoWidgets, "loosen", "Loosen", map[string]string{"api.yaml": "x\n"}, 42)
	r.drain(t)
	draft := true
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Loosen a scope", Head: "loosen", Base: "main",
		Draft: &draft})
	want(t, "the pull request", cr, err, 201)
	n := cr.JSON201.Number
	r.expectRuns(t, bob, "opened", "ci.yml pull_request trusted")
	task := run.tasks(t)["CI"]
	g := task.Context.AsMap()
	e := taskEvent(task)
	pr, _ := e["pull_request"].(map[string]any)
	headB, _ := pr["head"].(map[string]any)
	headRepo, _ := headB["repo"].(map[string]any)
	baseB, _ := pr["base"].(map[string]any)
	if g["head_ref"] != "loosen" || g["base_ref"] != "main" || e["action"] != "opened" || e["number"] != float64(n) ||
		pr["number"] != float64(n) || pr["title"] != "Loosen a scope" || pr["draft"] != true || pr["state"] != "open" ||
		pr["user"].(map[string]any)["login"] != "bob" || headB["ref"] != "loosen" || headB["sha"] != head ||
		headRepo["full_name"] != "acme/widgets" || headRepo["name"] != "widgets" || headRepo["owner"].(map[string]any)["login"] != "acme" ||
		baseB["ref"] != "main" || baseB["repo"].(map[string]any)["full_name"] != "acme/widgets" ||
		!strings.HasSuffix(pr["html_url"].(string), "/acme/widgets/pulls/"+strconv.FormatInt(n, 10)) ||
		e["repository"].(map[string]any)["full_name"] != "acme/widgets" || e["sender"].(map[string]any)["login"] != "bob" {
		t.Fatalf("head_ref %v, base_ref %v, the event %v", g["head_ref"], g["base_ref"], e)
	}
	if ls, _ := pr["labels"].([]any); len(ls) != 0 {
		t.Fatalf("labels %v", ls)
	}

	// The label: Labels runs, accepted; CI doesn't, nor does the issues
	// workflow (the pull request's label is pull_request's).
	al, err := bob.AddIssueLabelsWithResponse(ctx, "acme", "widgets", n, client.IssueLabelNames{Labels: []string{"security-review"}})
	want(t, "label it", al, err, 200)
	r.expectRuns(t, bob, "labeled", "ci.yml pull_request trusted", "labels.yml pull_request trusted")
	task = run.tasks(t)["Labels"]
	e = taskEvent(task)
	pr, _ = e["pull_request"].(map[string]any)
	ls, _ := pr["labels"].([]any)
	if e["action"] != "labeled" || e["label"].(map[string]any)["name"] != "security-review" || len(ls) != 1 ||
		ls[0].(map[string]any)["name"] != "security-review" || task.Context.AsMap()["base_ref"] != "main" ||
		task.Context.AsMap()["ref"] != "refs/pull/"+strconv.FormatInt(n, 10)+"/head" || task.Context.AsMap()["sha"] != head {
		t.Fatalf("the labeled event %v, context %v", e, task.Context.AsMap())
	}
	if gr := r.concurrencyGroups(t); !slices.Equal(gr, []string{"accepted-true"}) {
		t.Fatalf("the label's group %q", gr)
	}

	// Taken off: Labels again, not accepted.
	rl, err := bob.RemoveIssueLabelWithResponse(ctx, "acme", "widgets", n, lb.JSON201.Id)
	want(t, "unlabel it", rl, err, 200)
	r.expectRuns(t, bob, "unlabeled", "ci.yml pull_request trusted", "labels.yml pull_request trusted", "labels.yml pull_request trusted")
	if e := taskEvent(run.tasks(t)["Labels"]); e["action"] != "unlabeled" || e["label"].(map[string]any)["name"] != "security-review" {
		t.Fatalf("the unlabeled event %v", e)
	}
	if gr := r.concurrencyGroups(t); !slices.Equal(gr, []string{"accepted-true", "accepted-false"}) {
		t.Fatalf("the groups %q", gr)
	}

	// Ready for review, then a new title: Ready, twice.
	no, title := false, "Loosen one scope"
	u, err := bob.UpdatePullWithResponse(ctx, "acme", "widgets", n, client.UpdatePull{Draft: &no})
	want(t, "ready", u, err, 200)
	u, err = bob.UpdatePullWithResponse(ctx, "acme", "widgets", n, client.UpdatePull{Title: &title})
	want(t, "retitle", u, err, 200)
	r.expectRuns(t, bob, "ready and edited", "ci.yml pull_request trusted", "labels.yml pull_request trusted",
		"labels.yml pull_request trusted", "ready.yml pull_request trusted", "ready.yml pull_request trusted")
	tasks := 0
	for task := run.fetch(t); task != nil; task = run.fetch(t) {
		e := taskEvent(task)
		switch e["action"] {
		case "ready_for_review":
		case "edited":
			if e["pull_request"].(map[string]any)["title"] != title || e["changes"].(map[string]any)["title"] == nil {
				t.Errorf("the edit %v", e)
			}
		default:
			t.Errorf("the event %v", e)
		}
		tasks++
		run.finish(t, task)
	}
	if tasks != 2 {
		t.Fatalf("%d tasks", tasks)
	}

	// An issue's label is still the issues event's.
	is, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "A bug"})
	want(t, "an issue", is, err, 201)
	al, err = bob.AddIssueLabelsWithResponse(ctx, "acme", "widgets", is.JSON201.Number, client.IssueLabelNames{Labels: []string{"security-review"}})
	want(t, "label the issue", al, err, 200)
	r.expectRuns(t, bob, "the issue's label", "ci.yml pull_request trusted", "labels.yml pull_request trusted",
		"labels.yml pull_request trusted", "ready.yml pull_request trusted", "ready.yml pull_request trusted", "issues.yml issues default")
}

// concurrencyGroups are the Labels runs' groups, oldest first.
func (r *actionsRig) concurrencyGroups(t *testing.T) []string {
	t.Helper()
	rows, err := r.h.srv.DB.Super.Query(ctx, `SELECT concurrency_group FROM workflow_runs WHERE name = 'Labels' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			t.Fatal(err)
		}
		out = append(out, g)
	}
	return out
}

// TestPullRequestLabelFork (#23): alice labeling dave's fork pull request
// doesn't vouch for his head: the run takes dave's trust, untrusted, and
// waits for approval, reading the base's workflow.
func TestPullRequestLabelFork(t *testing.T) {
	t.Parallel()
	r := newActionsRig(t)
	h, git := r.h, r.h.srv.Git
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	S := fixture.RepoSite
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 44 WHERE id = $1`, fixture.Dave); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"dave": 44}
	r.drain(t)
	git.Push(S, "main", "CI", map[string]string{".github/workflows/labels.yml": labelWorkflow})
	r.drain(t)
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO orgs (id, enterprise_id, login, name, gitdb_org)
		VALUES ('88888888-8888-4888-8888-888888888888', $1, 'daves', 'Dave''s', 'daves')`, fixture.EnterpriseAcme); err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO org_members (org_id, principal_id, role_id)
		SELECT '88888888-8888-4888-8888-888888888888', $1, r.id FROM roles r WHERE r.enterprise_id IS NULL AND r.level = 'org' AND r.name = 'owner'`,
		fixture.Dave); err != nil {
		t.Fatal(err)
	}
	fk, err := dave.CreateForkWithResponse(ctx, "acme", "site", nil, client.CreateFork{Organization: ptr("daves")})
	want(t, "dave forks", fk, err, 202)
	F := fk.JSON202.Id.String()
	br, err := dave.CreateBranchWithResponse(ctx, "daves", "site", client.CreateBranch{Name: "fix", From: "main"})
	want(t, "a branch in the fork", br, err, 201)
	head := git.PushAs(F, "fix", "Faster CI", map[string]string{".github/workflows/labels.yml": evilCI}, 44)
	r.drain(t)
	cr, err := dave.CreatePullWithResponse(ctx, "acme", "site", client.CreatePull{Title: "CI", Head: "fix", Base: "main", HeadRepo: ptr("daves/site")})
	want(t, "dave's pull request", cr, err, 201)
	r.drain(t)
	lb, err := alice.CreateLabelWithResponse(ctx, "acme", "site", client.CreateLabel{Name: "security-review", Color: "#d73a4a"})
	want(t, "a label", lb, err, 201)
	al, err := alice.AddIssueLabelsWithResponse(ctx, "acme", "site", cr.JSON201.Number, client.IssueLabelNames{Labels: []string{"security-review"}})
	want(t, "alice labels it", al, err, 200)
	r.drain(t)

	runs, err := alice.ListWorkflowRunsWithResponse(ctx, "acme", "site", nil)
	want(t, "runs", runs, err, 200)
	var pr *client.WorkflowRun
	for i, w := range runs.JSON200.Items {
		if w.Event == "pull_request" {
			if pr != nil {
				t.Fatalf("two pull_request runs: %s", runs.Body)
			}
			pr = &runs.JSON200.Items[i]
		}
	}
	if pr == nil || pr.Trust != client.TrustUntrusted || pr.Status != client.RunWaiting || pr.Sha != head ||
		pr.Name != "Labels" {
		t.Fatalf("the label's run %s", runs.Body)
	}
}
