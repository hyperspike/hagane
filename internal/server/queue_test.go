package server_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// TestMergeQueue: a branch with a merge queue takes pull requests only
// through it; a batch lands the prefix that passed its checks, and a
// failed entry leaves the queue. Auto-merge queues instead of merging.
func TestMergeQueue(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	git := h.srv.Git
	W := fixture.RepoWidgets
	cond := client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}}
	bad, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "x", Conditions: cond,
		Rules: []client.RulesetRule{{Type: client.RuleMergeQueue, Parameters: &client.PullRequestRuleParameters{
			RequiredApprovingReviewCount: ptr(1)}}}})
	want(t, "review parameters on merge_queue", bad, err, 400)
	squash := client.MergeMethodSquash
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "queue", Conditions: cond,
		Rules: []client.RulesetRule{
			{Type: client.RequiredStatusChecks, Parameters: &client.PullRequestRuleParameters{RequiredStatusChecks: &[]client.RequiredStatusCheck{{Context: "ci"}}}},
			{Type: client.RuleMergeQueue, Parameters: &client.PullRequestRuleParameters{MergeMethod: &squash}}}})
	want(t, "the ruleset", rs, err, 201)
	if p := rs.JSON201.Rules[1].Parameters; p == nil || *p.MergeMethod != squash || *p.MaxEntriesToBuild != 5 || *p.CheckResponseTimeoutMinutes != 60 {
		t.Fatalf("queue rule %+v", rs.JSON201.Rules[1])
	}

	br, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "feature/y", From: "main"})
	want(t, "branch", br, err, 201)
	git.Push(W, "feature/y", "Y", map[string]string{"y.txt": "y\n"})
	var heads []string
	for _, b := range []string{"feature/x", "feature/y"} {
		cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "From " + b, Head: b, Base: "main"})
		want(t, "open "+b, cr, err, 201)
		heads = append(heads, cr.JSON201.Head.Sha)
	}
	status := func(sha string, state client.StatusState) {
		t.Helper()
		r, err := bob.CreateCommitStatusWithResponse(ctx, "acme", "widgets", sha, client.CreateCommitStatus{State: state, Context: ptr("ci")})
		want(t, "ci "+string(state), r, err, 201)
	}
	work := func() {
		t.Helper()
		if err := h.srv.MergeQueues(ctx); err != nil {
			t.Fatal(err)
		}
	}
	queue := func() []client.MergeQueueEntry {
		t.Helper()
		r, err := bob.ListMergeQueueWithResponse(ctx, "acme", "widgets", nil)
		want(t, "the queue", r, err, 200)
		return r.JSON200.Entries
	}

	m, err := bob.MergePullWithResponse(ctx, "acme", "widgets", 1, nil, client.MergePull{})
	want(t, "merge directly", m, err, 409)
	if code(t, m.Body) != "merge_queue" {
		t.Fatalf("problem %s", m.Body)
	}
	g, err := bob.GetPullWithResponse(ctx, "acme", "widgets", 1)
	want(t, "get", g, err, 200)
	if g.JSON200.ViewerCan.Merge || g.JSON200.ViewerCan.Enqueue == nil || !*g.JSON200.ViewerCan.Enqueue {
		t.Fatalf("viewer_can %+v", g.JSON200.ViewerCan)
	}
	q, err := bob.EnqueuePullWithResponse(ctx, "acme", "widgets", 1, nil)
	want(t, "enqueue before ci", q, err, 409)
	if code(t, q.Body) != "merge_blocked" {
		t.Fatalf("problem %s", q.Body)
	}
	status(heads[0], client.StatusSuccess)
	status(heads[1], client.StatusSuccess)
	for n := int64(1); n <= 2; n++ {
		q, err := bob.EnqueuePullWithResponse(ctx, "acme", "widgets", n, nil)
		want(t, "enqueue", q, err, 200)
		if q.JSON200.Position != int(n) || q.JSON200.State != client.QueueQueued || q.JSON200.Method != squash {
			t.Fatalf("entry %+v", q.JSON200)
		}
	}
	q, err = bob.EnqueuePullWithResponse(ctx, "acme", "widgets", 1, nil)
	want(t, "again", q, err, 409)

	// One batch: both candidates, stacked, published.
	work()
	es := queue()
	if len(es) != 2 || es[0].State != client.QueueBatched || es[1].State != client.QueueBatched || es[0].CandidateSha == nil ||
		es[1].CandidateSha == nil || *es[0].CandidateSha == *es[1].CandidateSha {
		t.Fatalf("batched %+v", es)
	}
	cand0, cand1 := *es[0].CandidateSha, *es[1].CandidateSha
	if sha, ok, _ := git.Ref(ctx, server.RepoKey{ID: W}, "refs/merge-queue/main/"+es[1].Id.String()); !ok || sha != cand1 {
		t.Fatalf("candidate ref %q %v", sha, ok)
	}
	work() // pending: nothing changes
	if es := queue(); len(es) != 2 || es[0].State != client.QueueBatched {
		t.Fatalf("waiting %+v", es)
	}
	// #1's candidate passes, #2's fails: #1 lands, #2 leaves the queue.
	status(cand0, client.StatusSuccess)
	status(cand1, client.StatusFailure)
	work()
	if tip := git.Tip(W, "main"); tip != cand0 {
		t.Fatalf("main at %s, want %s", tip, cand0)
	}
	g, err = bob.GetPullWithResponse(ctx, "acme", "widgets", 1)
	want(t, "get #1", g, err, 200)
	if !g.JSON200.Merged || g.JSON200.MergedBy == nil || g.JSON200.MergedBy.Login != "bob" || g.JSON200.Issue.State != client.Closed ||
		*g.JSON200.MergeCommitSha != cand0 {
		t.Fatalf("#1: merged %v by %+v, %s", g.JSON200.Merged, g.JSON200.MergedBy, g.JSON200.Issue.State)
	}
	if es := queue(); len(es) != 0 {
		t.Fatalf("queue %+v", es)
	}
	tl, err := bob.ListIssueTimelineWithResponse(ctx, "acme", "widgets", 2, nil)
	want(t, "timeline #2", tl, err, 200)
	found := false
	for _, it := range tl.JSON200.Items {
		if it.Kind == client.TimelineRemovedFromMergeQueue && strings.Contains((*it.Data)["reason"].(string), "ci is failure") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no removal for #2 in %+v", tl.JSON200.Items)
	}
	work() // the batch's refs go
	if _, ok, _ := git.Ref(ctx, server.RepoKey{ID: W}, "refs/merge-queue/main/"+es[1].Id.String()); ok {
		t.Fatal("the candidate ref is left")
	}

	// Auto-merge on #2 queues it, as alice; dequeuing and queuing again.
	en, err := alice.EnablePullAutoMergeWithResponse(ctx, "acme", "widgets", 2, client.EnableAutoMerge{})
	want(t, "auto-merge", en, err, 200)
	if n, err := h.srv.AutoMerges(ctx); err != nil || n != 0 {
		t.Fatalf("auto-merges %d %v", n, err)
	}
	es = queue()
	if len(es) != 1 || es[0].Number != 2 || es[0].EnqueuedBy.Login != "alice" {
		t.Fatalf("queued by auto-merge: %+v", es)
	}
	work()
	dq, err := alice.DequeuePullWithResponse(ctx, "acme", "widgets", 2)
	want(t, "dequeue", dq, err, 204)
	dq, err = alice.DequeuePullWithResponse(ctx, "acme", "widgets", 2)
	want(t, "dequeue again", dq, err, 204)
	if es := queue(); len(es) != 0 {
		t.Fatalf("after dequeue %+v", es)
	}
	q, err = alice.EnqueuePullWithResponse(ctx, "acme", "widgets", 2, nil)
	want(t, "enqueue #2", q, err, 200)
	work()
	es = queue()
	if len(es) != 1 || es[0].CandidateSha == nil {
		t.Fatalf("rebatched %+v", es)
	}
	status(*es[0].CandidateSha, client.StatusSuccess)
	work()
	g, err = bob.GetPullWithResponse(ctx, "acme", "widgets", 2)
	want(t, "get #2", g, err, 200)
	if !g.JSON200.Merged || g.JSON200.MergedBy.Login != "alice" || git.Tip(W, "main") != *es[0].CandidateSha {
		t.Fatalf("#2: merged %v by %+v", g.JSON200.Merged, g.JSON200.MergedBy)
	}
	audited := map[string]int{}
	for _, a := range h.srv.Audit(t) {
		if a.Event == "pull.merged" && a.Operation == "mergeQueue" {
			audited[a.Actor]++
		}
	}
	if audited["bob"] != 1 || audited["alice"] != 1 {
		t.Fatalf("queue merges audited %v", audited)
	}
	ev, err := alice.ListRepoEventsWithResponse(ctx, "acme", "widgets", &client.ListRepoEventsParams{Limit: ptr(100)})
	want(t, "events", ev, err, 200)
	kinds := map[string]int{}
	for _, e := range ev.JSON200.Items {
		kinds[e.Type]++
	}
	if kinds["merge_group.checks_requested"] != 3 || kinds["pull.merged"] != 2 || kinds["pull.enqueued"] != 4 || kinds["pull.dequeued"] != 2 {
		t.Fatalf("events %v", kinds)
	}
	// Each landing's push, on its batch's last entry, for the trigger
	// worker to run as the enqueuer's (00068).
	var pushes int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM events WHERE type = 'pull.merged' AND payload->'push'->>'ref' = 'refs/heads/main'
		AND payload->'push'->>'after' = payload->>'sha' AND payload->'push'->>'before' = payload->'pull'->'base'->>'sha'`).Scan(&pushes); err != nil || pushes != 2 {
		t.Fatalf("queue merges' pushes: %d %v", pushes, err)
	}
}
