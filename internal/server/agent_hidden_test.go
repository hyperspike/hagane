package server_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestAgentHiddenFiles: patterns an org's owner and a repo's admin set
// hide files from an agent in every code read, and from no person; an
// agent can't read or change them, nor write to a hidden path; clearing
// them shows everything again.
func TestAgentHiddenFiles(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	h.srv.Git.Push(fixture.RepoWidgets, "main", "Secrets", map[string]string{"secret/key.txt": "hunter2\n", "keep.txt": "ok\n"})

	// Who sets them.
	if r, _ := bob.SetRepoAgentHiddenPathsWithResponse(ctx, "acme", "widgets", client.SetAgentHiddenPaths{Patterns: []string{"x"}}); r.StatusCode() != http.StatusForbidden && r.StatusCode() != http.StatusNotFound {
		t.Fatalf("bob, a writer: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := agent.SetRepoAgentHiddenPathsWithResponse(ctx, "acme", "widgets", client.SetAgentHiddenPaths{Patterns: []string{}}); r.StatusCode() != http.StatusForbidden {
		t.Fatalf("the agent: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := alice.SetRepoAgentHiddenPathsWithResponse(ctx, "acme", "widgets", client.SetAgentHiddenPaths{Patterns: []string{"x\n", strings256()}}); r.StatusCode() != http.StatusBadRequest {
		t.Fatalf("a long pattern: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := alice.SetOrgAgentHiddenPathsWithResponse(ctx, "acme", client.SetAgentHiddenPaths{Patterns: []string{"*.png", "# images"}}); r.StatusCode() != 200 ||
		!slices.Equal(r.JSON200.Patterns, []string{"*.png"}) || val(r.JSON200.UpdatedBy) != "alice" {
		t.Fatalf("the org's: %d %s", r.StatusCode(), r.Body)
	}
	if got := h.srv.Last(t); got.Event != "org.agenthidden.updated" {
		t.Errorf("audit: %+v", got)
	}
	r, _ := alice.SetRepoAgentHiddenPathsWithResponse(ctx, "acme", "widgets", client.SetAgentHiddenPaths{Patterns: []string{"secret/", "cmd/", "!logo.png"}})
	if r.StatusCode() != 200 || !slices.Equal(val(r.JSON200.OrgPatterns), []string{"*.png"}) || len(r.JSON200.Patterns) != 3 {
		t.Fatalf("the repo's: %d %s", r.StatusCode(), r.Body)
	}
	if got := h.srv.Last(t); got.Event != "repo.agenthidden.updated" {
		t.Errorf("audit: %+v", got)
	}
	if g, _ := agent.GetRepoAgentHiddenPathsWithResponse(ctx, "acme", "widgets"); g.StatusCode() != http.StatusForbidden && g.StatusCode() != http.StatusNotFound {
		t.Fatalf("the agent read them: %d %s", g.StatusCode(), g.Body)
	}

	// The tree: bob sees all, the agent not cmd/, secret/ or logo.png (the
	// repo's "!" can't take back the org's pattern).
	names := func(c *client.ClientWithResponses, path *string) ([]string, int, int) {
		t.Helper()
		r, _ := c.GetTreeWithResponse(ctx, "acme", "widgets", &client.GetTreeParams{Path: path})
		if r.StatusCode() != 200 {
			return nil, 0, r.StatusCode()
		}
		var out []string
		for _, e := range r.JSON200.Entries {
			out = append(out, e.Name)
		}
		return out, val(r.JSON200.HiddenEntries), 200
	}
	all, n, _ := names(bob, nil)
	if !slices.Contains(all, "cmd") || !slices.Contains(all, "secret") || n != 0 {
		t.Fatalf("bob's tree: %v %d", all, n)
	}
	seen, n, _ := names(agent, nil)
	if slices.Contains(seen, "cmd") || slices.Contains(seen, "secret") || slices.Contains(seen, "logo.png") || !slices.Contains(seen, "keep.txt") ||
		n != 3 || len(seen) != len(all)-3 {
		t.Fatalf("the agent's tree: %v (hidden %d) of %v", seen, n, all)
	}
	if _, _, code := names(agent, ptr("cmd")); code != 404 {
		t.Errorf("a hidden directory: %d", code)
	}
	if _, _, code := names(agent, ptr("cmd/widgets")); code != 404 {
		t.Errorf("under a hidden directory: %d", code)
	}

	// Reading a hidden file is a 404, as a missing one is.
	for what, code := range map[string]int{
		"blob":  status(agent.GetBlobWithResponse(ctx, "acme", "widgets", &client.GetBlobParams{Path: "secret/key.txt"})),
		"raw":   status(agent.GetRawBlobWithResponse(ctx, "acme", "widgets", &client.GetRawBlobParams{Path: "logo.png"})),
		"blame": status(agent.GetBlameWithResponse(ctx, "acme", "widgets", &client.GetBlameParams{Path: "cmd/widgets/main.go"})),
		"log":   status(agent.ListCommitsWithResponse(ctx, "acme", "widgets", &client.ListCommitsParams{Path: ptr("secret/key.txt")})),
	} {
		if code != 404 {
			t.Errorf("%s of a hidden file: %d", what, code)
		}
	}
	if code := status(agent.GetBlobWithResponse(ctx, "acme", "widgets", &client.GetBlobParams{Path: "keep.txt"})); code != 200 {
		t.Errorf("a file not hidden: %d", code)
	}
	if code := status(bob.GetBlobWithResponse(ctx, "acme", "widgets", &client.GetBlobParams{Path: "secret/key.txt"})); code != 200 {
		t.Errorf("bob reads it: %d", code)
	}

	// A commit's files, a compare's, and their patches leave it out and
	// say so.
	tip := h.srv.Git.Tip(fixture.RepoWidgets, "main")
	cm, _ := agent.GetCommitWithResponse(ctx, "acme", "widgets", tip, nil)
	if cm.StatusCode() != 200 || len(cm.JSON200.Files) != 1 || cm.JSON200.Files[0].Path != "keep.txt" || val(cm.JSON200.HiddenFiles) != 1 {
		t.Fatalf("the agent's commit: %d %s", cm.StatusCode(), cm.Body)
	}
	if cm, _ := bob.GetCommitWithResponse(ctx, "acme", "widgets", tip, nil); len(cm.JSON200.Files) != 2 || val(cm.JSON200.HiddenFiles) != 0 {
		t.Fatalf("bob's commit: %s", cm.Body)
	}
	first := cm.JSON200.Commit.ParentIds[0]
	cmp, _ := agent.CompareCommitsWithResponse(ctx, "acme", "widgets", &client.CompareCommitsParams{Base: first, Head: tip})
	if cmp.StatusCode() != 200 || len(cmp.JSON200.Files) != 1 || val(cmp.JSON200.HiddenFiles) != 1 || cmp.JSON200.Additions != 1 {
		t.Fatalf("the agent's compare: %d %s", cmp.StatusCode(), cmp.Body)
	}
	fp, _ := agent.ListCompareFilesWithResponse(ctx, "acme", "widgets", &client.ListCompareFilesParams{BaseId: first, HeadId: tip})
	if fp.StatusCode() != 200 || len(fp.JSON200.Files) != 1 || val(fp.JSON200.HiddenFiles) != 1 {
		t.Fatalf("the agent's patches: %d %s", fp.StatusCode(), fp.Body)
	}

	// No archive, no fork, no hidden write.
	if code := status(agent.GetArchiveWithResponse(ctx, "acme", "widgets", nil)); code != http.StatusForbidden {
		t.Errorf("the agent's archive: %d", code)
	}
	if code := status(bob.GetArchiveWithResponse(ctx, "acme", "widgets", nil)); code != 200 {
		t.Errorf("bob's archive: %d", code)
	}
	content := "x"
	w, _ := agent.CommitFilesWithResponse(ctx, "acme", "widgets", client.CreateCommit{Branch: "agent/agent-bob/1", From: ptr("main"), Message: "m",
		Changes: []client.CommitChange{{Action: client.ChangeUpdate, Path: "secret/key.txt", Content: &content}}})
	if w.StatusCode() != http.StatusForbidden {
		t.Errorf("the agent's write to a hidden path: %d %s", w.StatusCode(), w.Body)
	}

	// Cleared, the agent sees it all.
	for _, c := range []func() int{
		func() int {
			return status(alice.SetRepoAgentHiddenPathsWithResponse(ctx, "acme", "widgets", client.SetAgentHiddenPaths{Patterns: []string{}}))
		},
		func() int {
			return status(alice.SetOrgAgentHiddenPathsWithResponse(ctx, "acme", client.SetAgentHiddenPaths{Patterns: []string{}}))
		},
	} {
		if code := c(); code != 200 {
			t.Fatalf("clear: %d", code)
		}
	}
	if seen, n, _ := names(agent, nil); len(seen) != len(all) || n != 0 {
		t.Fatalf("after clearing: %v %d", seen, n)
	}
	if g, _ := alice.GetRepoAgentHiddenPathsWithResponse(ctx, "acme", "widgets"); g.StatusCode() != 200 || len(g.JSON200.Patterns) != 0 {
		t.Fatalf("cleared: %d %s", g.StatusCode(), g.Body)
	}
}

func strings256() string {
	b := make([]byte, 513)
	for i := range b {
		b[i] = 'x'
	}
	return string(b)
}

// status is a response's code.
func status[R interface{ StatusCode() int }](r R, err error) int {
	if err != nil {
		return 0
	}
	return r.StatusCode()
}

// hiddenPulls opens two pull requests on widgets: #1 changes the hidden
// secret/key.txt, #2 only ok.txt.
func hiddenPulls(t *testing.T, h *harness) {
	t.Helper()
	bob := h.as(fixture.TokenBob)
	for b, file := range map[string]string{"feature/h": "secret/key.txt", "feature/ok": "ok.txt"} {
		br, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: b, From: "main"})
		want(t, "branch "+b, br, err, 201)
		h.srv.Git.Push(fixture.RepoWidgets, b, "Change "+file, map[string]string{file: "changed\n"})
	}
	for _, b := range []string{"feature/h", "feature/ok"} {
		cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "From " + b, Head: b, Base: "main"})
		want(t, "open "+b, cr, err, 201)
	}
}

func hideSecret(t *testing.T, h *harness, on bool) {
	t.Helper()
	ps := []string{}
	if on {
		ps = []string{"secret/"}
	}
	if r, err := h.as(fixture.TokenAlice).SetRepoAgentHiddenPathsWithResponse(ctx, "acme", "widgets", client.SetAgentHiddenPaths{Patterns: ps}); err != nil || r.StatusCode() != 200 {
		t.Fatalf("patterns %v: %v %d", ps, err, status(r, err))
	}
}

// TestAgentHiddenPulls: an agent can't comment on a hidden file, nor
// suggest a change to one, and is told it isn't there; it isn't given a
// hidden template to fill an issue or a pull request with; and it can't
// put a pull request that changes a hidden file in the merge queue, nor
// have the queue merge one it put there before the file was hidden.
func TestAgentHiddenPulls(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	h.srv.Git.Push(fixture.RepoWidgets, "main", "Templates", map[string]string{
		".github/pull_request_template.md": "Why:\n", ".github/ISSUE_TEMPLATE/bug.md": "---\nname: Bug\nabout: b\n---\nWhat broke?\n",
		"secret/key.txt": "hunter2\n"})
	hiddenPulls(t, h)
	hideSecret(t, h, true)

	// Review comments and suggestions.
	for what, r := range map[string]int{
		"a comment": status(agent.CreatePullReviewCommentWithResponse(ctx, "acme", "widgets", 1, client.CreatePullReviewComment{
			Body: "leaks", Path: ptr("secret/key.txt"), Line: ptr(1)})),
		"a suggestion": status(agent.CreatePullReviewCommentWithResponse(ctx, "acme", "widgets", 1, client.CreatePullReviewComment{
			Body: "```suggestion\nhunter3\n```", Path: ptr("secret/key.txt"), Line: ptr(1)})),
		"a review's comment": status(agent.CreatePullReviewWithResponse(ctx, "acme", "widgets", 1, client.CreatePullReview{
			Event: client.ReviewEventComment, Comments: &[]client.ReviewCommentDraft{{Body: "x", Path: "secret/key.txt", Line: 1}}})),
	} {
		if r != http.StatusNotFound {
			t.Errorf("the agent's %s on a hidden file: %d", what, r)
		}
	}
	if code := status(agent.CreatePullReviewCommentWithResponse(ctx, "acme", "widgets", 2, client.CreatePullReviewComment{
		Body: "fine", Path: ptr("ok.txt"), Line: ptr(1)})); code != 201 {
		t.Errorf("the agent's comment on a file not hidden: %d", code)
	}
	if code := status(bob.CreatePullReviewCommentWithResponse(ctx, "acme", "widgets", 1, client.CreatePullReviewComment{
		Body: "mine", Path: ptr("secret/key.txt"), Line: ptr(1)})); code != 201 {
		t.Errorf("bob's comment on the hidden file: %d", code)
	}

	// Templates: hidden, an agent isn't given them.
	r, _ := alice.SetRepoAgentHiddenPathsWithResponse(ctx, "acme", "widgets", client.SetAgentHiddenPaths{Patterns: []string{"secret/", ".github/"}})
	if r.StatusCode() != 200 {
		t.Fatalf("patterns: %d %s", r.StatusCode(), r.Body)
	}
	if tp, _ := bob.GetRepoTemplatesWithResponse(ctx, "acme", "widgets", nil); tp.StatusCode() != 200 || tp.JSON200.PullRequest == nil || len(tp.JSON200.Issues) != 1 {
		t.Fatalf("bob's templates: %d %s", tp.StatusCode(), tp.Body)
	}
	if tp, _ := agent.GetRepoTemplatesWithResponse(ctx, "acme", "widgets", nil); tp.StatusCode() != 200 || tp.JSON200.PullRequest != nil || len(tp.JSON200.Issues) != 0 {
		t.Fatalf("the agent's templates: %d %s", tp.StatusCode(), tp.Body)
	}
	if code := status(agent.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "t", Template: ptr("bug.md")})); code != http.StatusBadRequest {
		t.Errorf("the agent's issue from a hidden template: %d", code)
	}
	hideSecret(t, h, true)

	// The merge queue.
	squash := client.MergeMethodSquash
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "queue",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}},
		Rules:      []client.RulesetRule{{Type: client.RuleMergeQueue, Parameters: &client.PullRequestRuleParameters{MergeMethod: &squash}}}})
	want(t, "the ruleset", rs, err, 201)
	enqueue := func(n int64) *client.EnqueuePullResponse {
		t.Helper()
		first, err := agent.EnqueuePullWithResponse(ctx, "acme", "widgets", n, nil)
		want(t, "ask to enqueue", first, err, 202)
		if a, err := bob.ApproveApprovalWithResponse(ctx, first.JSON202.Id, client.ApprovalDecision{}); err != nil || a.StatusCode() != 200 {
			t.Fatalf("approve: %v %d", err, status(a, err))
		}
		r, err := agent.EnqueuePullWithResponse(ctx, "acme", "widgets", n, &client.EnqueuePullParams{ApprovalId: approvalHeader(first.JSON202.Id.String())})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := enqueue(1); r.StatusCode() != http.StatusForbidden || code(t, r.Body) != "hidden_from_agents" {
		t.Errorf("the agent enqueues a change to a hidden file: %d %s", r.StatusCode(), r.Body)
	}
	if r := enqueue(2); r.StatusCode() != 200 {
		t.Fatalf("the agent enqueues #2: %d %s", r.StatusCode(), r.Body)
	}
	// Enqueued while nothing was hidden, then hidden: the queue drops it.
	hideSecret(t, h, false)
	if r := enqueue(1); r.StatusCode() != 200 {
		t.Fatalf("the agent enqueues #1 with nothing hidden: %d %s", r.StatusCode(), r.Body)
	}
	hideSecret(t, h, true)
	if err := h.srv.MergeQueues(ctx); err != nil {
		t.Fatal(err)
	}
	ql, err := bob.ListMergeQueueWithResponse(ctx, "acme", "widgets", nil)
	want(t, "the queue", ql, err, 200)
	if len(ql.JSON200.Entries) != 1 || ql.JSON200.Entries[0].Number != 2 {
		t.Fatalf("the queue after a pass: %+v", ql.JSON200.Entries)
	}
	var reason string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT e.reason FROM merge_queue_entries e JOIN issues i ON i.id = e.issue_id
		WHERE i.repo_id = $1 AND i.number = 1 AND e.state = 'failed'`, fixture.RepoWidgets).Scan(&reason); err != nil || reason != "hidden_from_agents" {
		t.Errorf("#1's removal: %q %v", reason, err)
	}
}

// TestAgentHiddenAutoMerge: an agent's run can't turn on auto-merge for
// a pull request that changes a hidden file, and one it turned on before
// the file was hidden doesn't merge.
func TestAgentHiddenAutoMerge(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob := h.as(fixture.TokenBob)
	jobs, _ := jobTokens(t, h, "on: push\njobs:\n  merges:\n    runs-on: linux\n    permissions: {contents: write, pull-requests: write, issues: read}\n    steps: [{run: echo}]\n", 1)
	// The job's permissions were set as a person's run; an agent's run
	// with the same grant is the case here.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE workflow_runs SET trust = 'agent', actor_id = $1`, fixture.AgentBob); err != nil {
		t.Fatal(err)
	}
	job := h.as(jobs["merges"])
	hiddenPulls(t, h)
	hideSecret(t, h, true)
	en, err := job.EnablePullAutoMergeWithResponse(ctx, "acme", "widgets", 1, client.EnableAutoMerge{})
	if err != nil || en.StatusCode() != http.StatusForbidden || code(t, en.Body) != "hidden_from_agents" {
		t.Fatalf("the run turns on auto-merge for a hidden change: %v %d %s", err, status(en, err), en.Body)
	}
	if code := status(bob.EnablePullAutoMergeWithResponse(ctx, "acme", "widgets", 1, client.EnableAutoMerge{})); code != 200 {
		t.Fatalf("bob turns it on: %d", code)
	}
	if code := status(bob.DisablePullAutoMergeWithResponse(ctx, "acme", "widgets", 1)); code != 200 {
		t.Fatalf("bob turns it off: %d", code)
	}

	// Turned on while nothing was hidden, then hidden: it doesn't merge.
	hideSecret(t, h, false)
	en, err = job.EnablePullAutoMergeWithResponse(ctx, "acme", "widgets", 1, client.EnableAutoMerge{})
	want(t, "the run turns it on, nothing hidden", en, err, 200)
	hideSecret(t, h, true)
	if n, err := h.srv.AutoMerges(ctx); err != nil || n != 0 {
		t.Fatalf("auto-merges: %d, %v", n, err)
	}
	g, err := bob.GetPullWithResponse(ctx, "acme", "widgets", 1)
	want(t, "#1", g, err, 200)
	if g.JSON200.Merged || g.JSON200.AutoMerge != nil {
		t.Fatalf("#1 after a try: merged %v, %+v", g.JSON200.Merged, g.JSON200.AutoMerge)
	}
	tl, err := bob.ListIssueTimelineWithResponse(ctx, "acme", "widgets", 1, nil)
	want(t, "#1's timeline", tl, err, 200)
	off := false
	for _, it := range tl.JSON200.Items {
		off = off || it.Kind == client.TimelineAutoMergeDisabled && it.Data != nil && (*it.Data)["reason"] == "hidden_from_agents"
	}
	if !off {
		t.Errorf("no auto_merge_disabled for hidden_from_agents in %s", tl.Body)
	}
	// #2 changes nothing hidden: the run's auto-merge merges it.
	en, err = job.EnablePullAutoMergeWithResponse(ctx, "acme", "widgets", 2, client.EnableAutoMerge{})
	want(t, "the run turns it on for #2", en, err, 200)
	if n, err := h.srv.AutoMerges(ctx); err != nil || n != 1 {
		t.Fatalf("auto-merges of #2: %d, %v", n, err)
	}
}
