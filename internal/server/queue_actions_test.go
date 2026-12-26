package server_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

const mergeGroupCI = `name: CI
on:
  pull_request:
  merge_group:
    branches: [main]
jobs:
  test:
    runs-on: linux
    steps: [{run: test}]
`

// TestMergeQueueActions: a merge queue whose checks are Hagane's own
// Actions. Each candidate runs the merge_group workflows and the base's
// required ones; the job that gated the pull request gates the candidate,
// and the batch lands only once both have passed.
func TestMergeQueueActions(t *testing.T) {
	t.Parallel()
	r := newActionsRig(t)
	h, git := r.h, r.h.srv.Git
	W := fixture.RepoWidgets
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"bob": 42}
	r.drain(t)
	pin := git.Push(fixture.RepoHandbook, "main", "Scan", map[string]string{".github/workflows/scan.yml": scanCI})
	scan := "acme/handbook/.github/workflows/scan.yml@" + pin
	git.PushAs(W, "main", "CI", map[string]string{".github/workflows/ci.yml": mergeGroupCI}, 42)
	r.drain(t)
	rs, err := alice.CreateOrgRulesetWithResponse(ctx, "acme", client.CreateRuleset{Name: "queue", Conditions: client.RulesetConditions{
		RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}, RepositoryName: &client.PatternCondition{Include: []string{"widgets"}}},
		Rules: []client.RulesetRule{
			{Type: client.RequiredStatusChecks, Parameters: &client.PullRequestRuleParameters{
				RequiredStatusChecks: &[]client.RequiredStatusCheck{{Context: "CI / test (pull_request)"}}}},
			{Type: client.RuleRequiredWorkflows, Parameters: &client.PullRequestRuleParameters{
				Workflows: &[]client.RequiredWorkflow{{Repository: "acme/handbook", Path: ".github/workflows/scan.yml", Ref: pin}}}},
			{Type: client.RuleMergeQueue, Parameters: &client.PullRequestRuleParameters{}}}})
	want(t, "the ruleset", rs, err, 201)

	run := r.runner(t, "widgets", client.RunnerStandard)
	finish := func() (n int) {
		t.Helper()
		for task := run.fetch(t); task != nil; task = run.fetch(t) {
			run.finish(t, task)
			n++
		}
		return n
	}
	work := func() {
		t.Helper()
		if err := h.srv.MergeQueues(ctx); err != nil {
			t.Fatal(err)
		}
		r.drain(t)
	}
	open := func(branch string) int64 {
		t.Helper()
		br, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: branch, From: "main"})
		want(t, "a branch", br, err, 201)
		git.PushAs(W, branch, branch, map[string]string{branch + ".txt": branch}, 42)
		cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: branch, Head: branch, Base: "main"})
		want(t, "a pull request", cr, err, 201)
		r.drain(t)
		finish()
		return cr.JSON201.Number
	}
	enqueue := func(c *client.ClientWithResponses, n int64) {
		t.Helper()
		q, err := c.EnqueuePullWithResponse(ctx, "acme", "widgets", n, nil)
		want(t, "enqueue", q, err, 200)
	}
	entries := func() []client.MergeQueueEntry {
		t.Helper()
		q, err := bob.ListMergeQueueWithResponse(ctx, "acme", "widgets", nil)
		want(t, "the queue", q, err, 200)
		return q.JSON200.Entries
	}
	groupRuns := func() []string {
		t.Helper()
		rows, err := h.srv.DB.Super.Query(ctx, `SELECT w.workflow, w.ref, w.sha, w.trust, p.login, w.event_payload->'merge_group'->>'base_ref'
			FROM workflow_runs w JOIN principals p ON p.id = w.actor_id WHERE w.event = 'merge_group' ORDER BY w.id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var wf, ref, sha, trust, login, base string
			if err := rows.Scan(&wf, &ref, &sha, &trust, &login, &base); err != nil {
				t.Fatal(err)
			}
			out = append(out, strings.Join([]string{wf, ref, sha, trust, login, base}, " "))
		}
		return out
	}
	runOf := func(wf string, e client.MergeQueueEntry, trust, login string) string {
		return fmt.Sprintf("%s refs/merge-queue/main/%s %s %s %s refs/heads/main", wf, e.Id, *e.CandidateSha, trust, login)
	}

	one, two := open("one"), open("two")
	enqueue(bob, one)
	enqueue(alice, two)
	work()
	es := entries()
	if len(es) != 2 || es[0].State != client.QueueBatched {
		t.Fatalf("queue %+v", es)
	}
	var wantRuns []string
	for i, login := range []string{"bob", "alice"} {
		wantRuns = append(wantRuns, runOf(".github/workflows/ci.yml", es[i], "trusted", login), runOf(scan, es[i], "trusted", login))
	}
	if got := groupRuns(); !slices.Equal(got, wantRuns) {
		t.Fatalf("merge group runs:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(wantRuns, "\n"))
	}
	work() // pending, and triggered once
	if got := groupRuns(); len(got) != 4 || len(entries()) != 2 {
		t.Fatalf("runs %v", got)
	}
	// The CI job alone doesn't land it: the required workflow counts too.
	var held []func()
	for task := run.fetch(t); task != nil; task = run.fetch(t) {
		if jobOf(task) == "scan" {
			held = append(held, func() { run.finish(t, task) })
			continue
		}
		run.finish(t, task)
	}
	work()
	if len(held) != 2 || len(entries()) != 2 {
		t.Fatalf("%d scans held, %d queued: landed without the required workflow", len(held), len(entries()))
	}
	for _, f := range held {
		f()
	}
	work()
	if tip := git.Tip(W, "main"); tip != *es[1].CandidateSha || len(entries()) != 0 {
		t.Fatalf("main at %s, want %s; %d queued", tip, *es[1].CandidateSha, len(entries()))
	}
	finish()

	// An agent's entry makes its candidate's runs, and those stacked on
	// it, the agent's: they run on agent runners, never with trust.
	three, four := open("three"), open("four")
	enqueue(bob, three)
	enqueue(bob, four)
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE merge_queue_entries e SET enqueued_by = $1 FROM issues i
		WHERE i.id = e.issue_id AND i.number = $2`, fixture.AgentBob, three); err != nil {
		t.Fatal(err)
	}
	work()
	for _, g := range groupRuns()[4:] {
		if !strings.Contains(g, " agent agent-bob ") {
			t.Errorf("a candidate holding an agent's entry ran as %s", g)
		}
	}
	if n := len(groupRuns()); n != 8 {
		t.Fatalf("%d merge group runs", n)
	}
	if n := finish(); n != 0 {
		t.Fatalf("a standard runner took %d agent jobs", n)
	}

	// A failed check takes the entry out.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE workflow_runs SET status = 'failure', finished_at = now()
		WHERE event = 'merge_group' AND status = 'queued' AND workflow = $1`, scan); err != nil {
		t.Fatal(err)
	}
	work()
	tl, err := bob.ListIssueTimelineWithResponse(ctx, "acme", "widgets", three, nil)
	want(t, "timeline", tl, err, 200)
	found := false
	for _, it := range tl.JSON200.Items {
		found = found || it.Kind == client.TimelineRemovedFromMergeQueue && strings.Contains((*it.Data)["reason"].(string), scan+" ended failure")
	}
	if !found {
		t.Fatal("the failed required workflow didn't take its entry out")
	}
}
