package server_test

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// TestPulls: pull requests on widgets (bob writes, alice owns, dave can't
// see it): opening, the shared conversation, review requests, reviews and
// their decision, line comments and threads, a moved head, dismissal,
// merging by each method, conflicts, updating the branch, a renamed
// branch, and the outbox.
func TestPulls(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	git := h.srv.Git
	W := fixture.RepoWidgets
	branch := func(name string) {
		t.Helper()
		r, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: name, From: "main"})
		want(t, "branch "+name, r, err, 201)
	}
	open := func(c *client.ClientWithResponses, head, base string, status int) client.Pull {
		t.Helper()
		r, err := c.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "From " + head, Head: head, Base: base})
		want(t, "open "+head+" into "+base, r, err, status)
		if r.JSON201 != nil {
			return *r.JSON201
		}
		return client.Pull{}
	}
	get := func(n int64) client.Pull {
		t.Helper()
		r, err := bob.GetPullWithResponse(ctx, "acme", "widgets", n)
		want(t, "get", r, err, 200)
		return *r.JSON200
	}

	// Opening: feature/x is two commits ahead of main.
	p := open(bob, "feature/x", "main", 201)
	if p.Number != 1 || p.Head.Sha != git.Tip(W, "feature/x") || p.Base.Sha != git.Tip(W, "main") || p.Commits != 2 ||
		p.Behind != 0 || p.Mergeable == nil || !*p.Mergeable || p.ChangedFiles != 2 || p.Issue.Author.Login != "bob" ||
		p.Issue.PullRequest == nil || !*p.Issue.PullRequest || !p.ViewerCan.Merge || p.ViewerCan.Review || p.ReviewDecision != client.DecisionNone {
		t.Fatalf("pull %+v", p)
	}
	if a := h.srv.Last(t); a.Event != "pull.created" || a.Actor != "bob" {
		t.Fatalf("audit %+v", a)
	}
	open(bob, "feature/x", "main", 409)  // one's open
	open(bob, "main", "main", 400)       // the same branch
	open(bob, "nope", "main", 400)       // no such branch
	open(bob, "main", "feature/x", 400)  // nothing to merge
	open(dave, "feature/x", "main", 404) // can't see widgets
	l, err := h.as(fixture.TokenBobReadOnly).ListPullsWithResponse(ctx, "acme", "widgets", nil)
	want(t, "a repo:read token", l, err, 403)

	// The conversation is the issue's, at the same number; issues lists
	// leave pull requests out.
	gi, err := alice.GetIssueWithResponse(ctx, "acme", "widgets", 1, nil)
	want(t, "the pull request as an issue", gi, err, 200)
	if gi.JSON200.PullRequest == nil || !*gi.JSON200.PullRequest || gi.JSON200.Title != "From feature/x" {
		t.Fatalf("issue %+v", gi.JSON200)
	}
	ic, err := alice.CreateIssueCommentWithResponse(ctx, "acme", "widgets", 1, client.IssueCommentBody{Body: "Looking now."})
	want(t, "a conversation comment", ic, err, 201)
	li, err := alice.ListIssuesWithResponse(ctx, "acme", "widgets", nil)
	want(t, "issues", li, err, 200)
	if len(li.JSON200.Items) != 0 {
		t.Fatalf("issues list a pull request: %+v", li.JSON200.Items)
	}
	ui, err := bob.UpdateIssueWithResponse(ctx, "acme", "widgets", 1, client.UpdateIssue{State: ptr(client.Closed)})
	want(t, "close it as an issue", ui, err, 200)
	ui, err = bob.UpdateIssueWithResponse(ctx, "acme", "widgets", 1, client.UpdateIssue{State: ptr(client.Open)})
	want(t, "reopen it as an issue", ui, err, 409)
	up, err := bob.UpdatePullWithResponse(ctx, "acme", "widgets", 1, client.UpdatePull{State: ptr(client.Open)})
	want(t, "reopen it as a pull request", up, err, 200)

	// Review requests.
	rr, err := bob.RequestPullReviewersWithResponse(ctx, "acme", "widgets", 1, client.PullReviewerLogins{Reviewers: &[]string{"alice"}})
	want(t, "ask alice", rr, err, 200)
	if len(rr.JSON200.RequestedReviewers) != 1 || rr.JSON200.RequestedReviewers[0].Login != "alice" {
		t.Fatalf("requested %+v", rr.JSON200.RequestedReviewers)
	}
	for who, wantCode := range map[string]string{"bob": "own_pull", "dave": "unreviewable", "agentbob": "unreviewable"} {
		r, err := bob.RequestPullReviewersWithResponse(ctx, "acme", "widgets", 1, client.PullReviewerLogins{Reviewers: &[]string{who}})
		want(t, "ask "+who, r, err, 400)
		if got := code(t, r.Body); got != wantCode {
			t.Fatalf("ask %s: %s", who, got)
		}
	}

	// Reviews: alice asks for changes, with a line comment.
	review := func(c *client.ClientWithResponses, b client.CreatePullReview, status int) client.PullReview {
		t.Helper()
		r, err := c.CreatePullReviewWithResponse(ctx, "acme", "widgets", 1, b)
		want(t, "review", r, err, status)
		if r.JSON201 != nil {
			return *r.JSON201
		}
		return client.PullReview{}
	}
	review(alice, client.CreatePullReview{Event: client.ReviewEventRequestChanges}, 400) // no body
	ar := review(alice, client.CreatePullReview{Event: client.ReviewEventRequestChanges, Body: ptr("Name the package."),
		Comments: &[]client.ReviewCommentDraft{{Path: "pkg/w/w.go", Line: 1, Body: "w is a poor name."}}}, 201)
	if ar.State != client.ReviewChangesRequested || ar.CommitSha != p.Head.Sha || ar.Stale {
		t.Fatalf("review %+v", ar)
	}
	review(bob, client.CreatePullReview{Event: client.ReviewEventApprove}, 400) // his own
	review(bob, client.CreatePullReview{Event: client.ReviewEventComment, Body: ptr("Will do.")}, 201)
	p = get(1)
	if p.ReviewDecision != client.DecisionChangesRequested || len(p.RequestedReviewers) != 0 || p.ViewerCan.Review {
		t.Fatalf("after alice's review %+v", p)
	}

	// Line comments and threads.
	lc, err := bob.ListPullReviewCommentsWithResponse(ctx, "acme", "widgets", 1, nil)
	want(t, "line comments", lc, err, 200)
	if len(lc.JSON200.Items) != 1 || lc.JSON200.Items[0].ReviewId == nil || lc.JSON200.Items[0].Outdated {
		t.Fatalf("line comments %+v", lc.JSON200.Items)
	}
	root := lc.JSON200.Items[0]
	if !root.ViewerCan.Resolve || root.ViewerCan.Edit {
		t.Fatalf("bob's view of alice's comment %+v", root.ViewerCan)
	}
	rp, err := bob.CreatePullReviewCommentWithResponse(ctx, "acme", "widgets", 1, client.CreatePullReviewComment{Body: "Renamed.", InReplyTo: &root.Id})
	want(t, "bob replies", rp, err, 201)
	if rp.JSON201.Path != "pkg/w/w.go" || rp.JSON201.Line != 1 || *rp.JSON201.InReplyTo != root.Id {
		t.Fatalf("reply %+v", rp.JSON201)
	}
	rp2, err := alice.CreatePullReviewCommentWithResponse(ctx, "acme", "widgets", 1, client.CreatePullReviewComment{Body: "Thanks", InReplyTo: &rp.JSON201.Id})
	want(t, "a reply to the reply joins the thread", rp2, err, 201)
	if *rp2.JSON201.InReplyTo != root.Id {
		t.Fatalf("reply to a reply %+v", rp2.JSON201)
	}
	nc, err := bob.CreatePullReviewCommentWithResponse(ctx, "acme", "widgets", 1, client.CreatePullReviewComment{Body: "no line"})
	want(t, "a new thread without a line", nc, err, 400)
	uc, err := bob.UpdatePullReviewCommentWithResponse(ctx, "acme", "widgets", 1, root.Id, client.PullReviewCommentBody{Body: "mine now"})
	want(t, "bob edits alice's", uc, err, 403)
	rs, err := bob.ResolvePullReviewThreadWithResponse(ctx, "acme", "widgets", 1, rp.JSON201.Id)
	want(t, "resolve at a reply", rs, err, 409)
	rs, err = bob.ResolvePullReviewThreadWithResponse(ctx, "acme", "widgets", 1, root.Id)
	want(t, "the pull request's author resolves", rs, err, 200)
	if !rs.JSON200.Resolved || rs.JSON200.ResolvedBy == nil || rs.JSON200.ResolvedBy.Login != "bob" {
		t.Fatalf("resolved %+v", rs.JSON200)
	}
	ur, err := alice.UnresolvePullReviewThreadWithResponse(ctx, "acme", "widgets", 1, root.Id)
	want(t, "alice reopens it", ur, err, 200)
	dc, err := bob.DeletePullReviewCommentWithResponse(ctx, "acme", "widgets", 1, rp2.JSON201.Id)
	want(t, "bob (triage) deletes alice's reply", dc, err, 204)

	// The head moves: alice's review goes stale, her comment outdated.
	tip := git.Push(W, "feature/x", "Rename w", map[string]string{"pkg/w/w.go": "package widget\n"})
	p = get(1)
	if p.Head.Sha != tip || p.Commits != 3 {
		t.Fatalf("after a push %+v", p.Head)
	}
	rv, err := bob.ListPullReviewsWithResponse(ctx, "acme", "widgets", 1, nil)
	want(t, "reviews", rv, err, 200)
	if len(rv.JSON200.Items) != 2 || !rv.JSON200.Items[0].Stale {
		t.Fatalf("reviews %+v", rv.JSON200.Items)
	}
	review(alice, client.CreatePullReview{Event: client.ReviewEventApprove, CommitSha: &ar.CommitSha}, 409) // not the head
	dm, err := dave.DismissPullReviewWithResponse(ctx, "acme", "widgets", 1, ar.Id, client.DismissPullReview{Message: "x"})
	want(t, "dave dismisses", dm, err, 404)
	dm, err = bob.DismissPullReviewWithResponse(ctx, "acme", "widgets", 1, ar.Id, client.DismissPullReview{Message: "Renamed since."})
	want(t, "bob dismisses alice's", dm, err, 200)
	if dm.JSON200.State != client.ReviewDismissed || dm.JSON200.DismissedBy == nil || dm.JSON200.DismissedBy.Login != "bob" {
		t.Fatalf("dismissed %+v", dm.JSON200)
	}
	dm, err = bob.DismissPullReviewWithResponse(ctx, "acme", "widgets", 1, ar.Id, client.DismissPullReview{Message: "again"})
	want(t, "again", dm, err, 409)
	if p = get(1); p.ReviewDecision != client.DecisionNone {
		t.Fatalf("decision after dismissal %s", p.ReviewDecision)
	}
	review(alice, client.CreatePullReview{Event: client.ReviewEventApprove}, 201)
	if p = get(1); p.ReviewDecision != client.DecisionApproved {
		t.Fatalf("decision after approval %s", p.ReviewDecision)
	}

	// Merging: a draft can't; a stale sha can't; an agent waits for bob.
	up, err = bob.UpdatePullWithResponse(ctx, "acme", "widgets", 1, client.UpdatePull{Draft: ptr(true)})
	want(t, "to draft", up, err, 200)
	m, err := bob.MergePullWithResponse(ctx, "acme", "widgets", 1, nil, client.MergePull{})
	want(t, "merge a draft", m, err, 409)
	up, err = bob.UpdatePullWithResponse(ctx, "acme", "widgets", 1, client.UpdatePull{Draft: ptr(false)})
	want(t, "ready", up, err, 200)
	m, err = bob.MergePullWithResponse(ctx, "acme", "widgets", 1, nil, client.MergePull{Sha: &ar.CommitSha})
	want(t, "merge a stale head", m, err, 409)
	m, err = h.as(fixture.TokenAgentBob).MergePullWithResponse(ctx, "acme", "widgets", 1, nil, client.MergePull{})
	want(t, "the agent merges", m, err, 202)
	m, err = dave.MergePullWithResponse(ctx, "acme", "widgets", 1, nil, client.MergePull{})
	want(t, "dave merges", m, err, 404)
	m, err = bob.MergePullWithResponse(ctx, "acme", "widgets", 1, nil, client.MergePull{Method: ptr(client.MergeMethodSquash),
		Sha: &tip, DeleteBranch: ptr(true)})
	want(t, "bob squashes it", m, err, 200)
	merged := *m.JSON200
	if !merged.Merged || merged.MergedBy == nil || merged.MergedBy.Login != "bob" || *merged.MergeMethod != client.MergeMethodSquash ||
		*merged.MergeCommitSha != git.Tip(W, "main") || merged.Issue.State != client.Closed || merged.Head.Sha != tip ||
		merged.ViewerCan.Merge || merged.Mergeable != nil {
		t.Fatalf("merged %+v", merged)
	}
	if git.Tip(W, "feature/x") != "" {
		t.Fatal("the head branch is still there")
	}
	if a := h.srv.Last(t); a.Event != "pull.merged" {
		t.Fatalf("audit %+v", a)
	}
	m, err = bob.MergePullWithResponse(ctx, "acme", "widgets", 1, nil, client.MergePull{})
	want(t, "merge it again", m, err, 409)
	up, err = bob.UpdatePullWithResponse(ctx, "acme", "widgets", 1, client.UpdatePull{State: ptr(client.Open)})
	want(t, "reopen a merged one", up, err, 409)
	tl, err := bob.ListIssueTimelineWithResponse(ctx, "acme", "widgets", 1, nil)
	want(t, "timeline", tl, err, 200)
	var kinds []string
	for _, it := range tl.JSON200.Items {
		kinds = append(kinds, string(it.Kind))
	}
	for _, k := range []string{"comment", "closed", "reopened", "review_requested", "reviewed", "review_dismissed",
		"converted_to_draft", "ready_for_review", "merged"} {
		if !slices.Contains(kinds, k) {
			t.Errorf("no %s in the timeline %v", k, kinds)
		}
	}

	// A conflict: both sides change the README.
	branch("clash")
	git.Push(W, "clash", "README one way", map[string]string{"README.md": "# one\n"})
	git.Push(W, "main", "README another", map[string]string{"README.md": "# another\n"})
	c := open(bob, "clash", "main", 201)
	if c.Mergeable == nil || *c.Mergeable || c.ConflictedPaths == nil || *c.ConflictedPaths != 1 {
		t.Fatalf("a conflicted pull %+v", c)
	}
	m, err = bob.MergePullWithResponse(ctx, "acme", "widgets", c.Number, nil, client.MergePull{})
	want(t, "merge a conflict", m, err, 409)
	if code(t, m.Body) != "merge_conflict" {
		t.Fatalf("problem %s", m.Body)
	}
	ub, err := bob.UpdatePullBranchWithResponse(ctx, "acme", "widgets", c.Number, client.UpdatePullBranch{})
	want(t, "update a conflicted branch", ub, err, 409)
	// Renaming its head: the pull request follows.
	rn, err := bob.RenameBranchWithResponse(ctx, "acme", "widgets", "clash", nil, client.RenameBranch{NewName: "clash2"})
	want(t, "rename the head", rn, err, 200)
	if got := get(c.Number); got.Head.Ref != "clash2" || got.Head.Sha == "" {
		t.Fatalf("after the rename %+v", got.Head)
	}

	// Behind: update the branch by merge, then fast-forward.
	branch("behind")
	git.Push(W, "behind", "A file", map[string]string{"b.txt": "b\n"})
	git.Push(W, "main", "Another file", map[string]string{"m.txt": "m\n"})
	bp := open(bob, "behind", "main", 201)
	if bp.Behind != 1 || bp.Commits != 1 {
		t.Fatalf("behind %+v", bp)
	}
	m, err = bob.MergePullWithResponse(ctx, "acme", "widgets", bp.Number, nil, client.MergePull{Method: ptr(client.MergeMethodFastForward)})
	want(t, "fast-forward a branch that's behind", m, err, 409)
	if code(t, m.Body) != "not_fast_forward" {
		t.Fatalf("problem %s", m.Body)
	}
	ub, err = bob.UpdatePullBranchWithResponse(ctx, "acme", "widgets", bp.Number, client.UpdatePullBranch{Sha: &bp.Head.Sha})
	want(t, "update it", ub, err, 200)
	if ub.JSON200.Behind != 0 || ub.JSON200.Commits != 2 || ub.JSON200.Head.Sha == bp.Head.Sha {
		t.Fatalf("updated %+v", ub.JSON200)
	}
	m, err = bob.MergePullWithResponse(ctx, "acme", "widgets", bp.Number, nil, client.MergePull{Method: ptr(client.MergeMethodFastForward)})
	want(t, "fast-forward", m, err, 200)
	if git.Tip(W, "main") != ub.JSON200.Head.Sha {
		t.Fatal("main didn't move to the head")
	}

	// Rebasing replays the head's commits.
	branch("re")
	git.Push(W, "re", "One", map[string]string{"r1.txt": "1\n"})
	git.Push(W, "re", "Two", map[string]string{"r2.txt": "2\n"})
	git.Push(W, "main", "Meanwhile", map[string]string{"m2.txt": "m\n"})
	rb := open(bob, "re", "main", 201)
	before := git.Tip(W, "main")
	m, err = bob.MergePullWithResponse(ctx, "acme", "widgets", rb.Number, nil, client.MergePull{Method: ptr(client.MergeMethodRebase)})
	want(t, "rebase", m, err, 200)
	cv, err := bob.CompareCommitsWithResponse(ctx, "acme", "widgets", &client.CompareCommitsParams{Base: before, Head: git.Tip(W, "main")})
	want(t, "compare", cv, err, 200)
	if cv.JSON200.Ahead != 2 || cv.JSON200.Behind != 0 {
		t.Fatalf("rebased %d ahead, %d behind", cv.JSON200.Ahead, cv.JSON200.Behind)
	}

	// Lists and the outbox.
	for state, n := range map[client.ListPullsParamsState]int{client.ListPullsParamsStatePullStateOpen: 1,
		client.ListPullsParamsStatePullStateMerged: 3, client.ListPullsParamsStatePullStateAll: 4} {
		l, err := bob.ListPullsWithResponse(ctx, "acme", "widgets", &client.ListPullsParams{State: ptr(state)})
		want(t, "list "+string(state), l, err, 200)
		if len(l.JSON200.Items) != n {
			t.Errorf("%s: %d pull requests, want %d", state, len(l.JSON200.Items), n)
		}
	}
	ev, err := bob.ListRepoEventsWithResponse(ctx, "acme", "widgets", &client.ListRepoEventsParams{Limit: ptr(100)})
	want(t, "events", ev, err, 200)
	var types []string
	for _, e := range ev.JSON200.Items {
		types = append(types, e.Type)
	}
	for _, w := range []string{"pull.opened", "pull.review_requested", "pull_review.submitted", "pull_review_comment.created",
		"pull_review_thread.resolved", "pull_review.dismissed", "pull.converted_to_draft", "pull.merged", "pull.synchronize"} {
		if !slices.Contains(types, w) {
			t.Errorf("no %s in %v", w, types)
		}
	}
}

// TestRequiredReviews: a pull_request rule on widgets' default branch,
// with a CODEOWNERS that names a team and a user. Its blockers come and
// go with approvals, threads and pushes; evaluate mode only reports.
func TestRequiredReviews(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	git := h.srv.Git
	W := fixture.RepoWidgets
	git.Push(W, "main", "Owners", map[string]string{"CODEOWNERS": "# who owns what\npkg/ @acme/core\n*.md @alice\n"})
	tm, err := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "core"})
	want(t, "team", tm, err, 201)
	am, err := alice.AddTeamMemberWithResponse(ctx, "acme", "core", "alice", client.SetTeamMember{})
	want(t, "alice joins core", am, err, 204)
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "main needs review",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}},
		Rules: []client.RulesetRule{{Type: client.PullRequest, Parameters: &client.PullRequestRuleParameters{
			RequiredApprovingReviewCount: ptr(1), DismissStaleReviewsOnPush: ptr(true), RequireCodeOwnerReview: ptr(true),
			RequiredReviewThreadResolution: ptr(true)}}}})
	want(t, "the ruleset", rs, err, 201)
	if r := rs.JSON201.Rules[0]; r.Type != client.PullRequest || r.Parameters == nil || *r.Parameters.RequiredApprovingReviewCount != 1 ||
		!*r.Parameters.RequireCodeOwnerReview {
		t.Fatalf("rule %+v", r)
	}
	bad, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "x",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"x"}}},
		Rules:      []client.RulesetRule{{Type: client.Deletion, Parameters: &client.PullRequestRuleParameters{}}}})
	want(t, "parameters on another rule", bad, err, 400)

	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main"})
	want(t, "open", cr, err, 201)
	if rr := cr.JSON201.RequestedReviewers; len(rr) != 1 || rr[0].Login != "alice" {
		t.Fatalf("code owners asked: %+v", rr)
	}
	kinds := func() ([]string, bool) {
		t.Helper()
		r, err := bob.GetPullWithResponse(ctx, "acme", "widgets", 1)
		want(t, "get", r, err, 200)
		var out []string
		if r.JSON200.MergeBlockers == nil {
			return nil, r.JSON200.ViewerCan.Merge
		}
		for _, b := range *r.JSON200.MergeBlockers {
			out = append(out, string(b.Kind))
		}
		return out, r.JSON200.ViewerCan.Merge
	}
	if k, can := kinds(); !slices.Equal(k, []string{"approvals", "code_owners"}) || can {
		t.Fatalf("blockers %v, can merge %v", k, can)
	}
	m, err := bob.MergePullWithResponse(ctx, "acme", "widgets", 1, nil, client.MergePull{})
	want(t, "merge while blocked", m, err, 409)
	if code(t, m.Body) != "merge_blocked" {
		t.Fatalf("problem %s", m.Body)
	}
	// A line comment opens a thread; alice approves.
	lc, err := alice.CreatePullReviewCommentWithResponse(ctx, "acme", "widgets", 1, client.CreatePullReviewComment{Body: "Hmm.",
		Path: ptr("pkg/w/w.go"), Line: ptr(1)})
	want(t, "a thread", lc, err, 201)
	ap, err := alice.CreatePullReviewWithResponse(ctx, "acme", "widgets", 1, client.CreatePullReview{Event: client.ReviewEventApprove})
	want(t, "alice approves", ap, err, 201)
	if k, can := kinds(); !slices.Equal(k, []string{"threads"}) || can {
		t.Fatalf("after approving: %v, %v", k, can)
	}
	rv, err := bob.ResolvePullReviewThreadWithResponse(ctx, "acme", "widgets", 1, lc.JSON201.Id)
	want(t, "resolve", rv, err, 200)
	if k, can := kinds(); len(k) != 0 || !can {
		t.Fatalf("after resolving: %v, %v", k, can)
	}
	// A push makes the approval stale.
	tip := git.Push(W, "feature/x", "More", map[string]string{"pkg/w/more.go": "package w\n"})
	if k, _ := kinds(); !slices.Equal(k, []string{"approvals", "code_owners"}) {
		t.Fatalf("after a push: %v", k)
	}
	ap, err = alice.CreatePullReviewWithResponse(ctx, "acme", "widgets", 1, client.CreatePullReview{Event: client.ReviewEventApprove, CommitSha: &tip})
	want(t, "alice approves again", ap, err, 201)
	m, err = bob.MergePullWithResponse(ctx, "acme", "widgets", 1, nil, client.MergePull{})
	want(t, "merge", m, err, 200)

	// Evaluate mode reports and audits, and blocks nothing.
	up, err := alice.UpdateRepoRulesetWithResponse(ctx, "acme", "widgets", rs.JSON201.Id,
		client.UpdateRuleset{Enforcement: ptr(client.RulesetEnforcementEvaluate)})
	want(t, "evaluate", up, err, 200)
	br, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "e", From: "main"})
	want(t, "branch", br, err, 201)
	git.Push(W, "e", "E", map[string]string{"pkg/e.go": "package w\n"})
	cr, err = bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "E", Head: "e", Base: "main"})
	want(t, "open e", cr, err, 201)
	g, err := bob.GetPullWithResponse(ctx, "acme", "widgets", cr.JSON201.Number)
	want(t, "get e", g, err, 200)
	if bl := g.JSON200.MergeBlockers; bl == nil || len(*bl) == 0 || !(*bl)[0].Evaluate || !g.JSON200.ViewerCan.Merge {
		t.Fatalf("evaluate blockers %+v", g.JSON200)
	}
	m, err = bob.MergePullWithResponse(ctx, "acme", "widgets", cr.JSON201.Number, nil, client.MergePull{})
	want(t, "merge under evaluate", m, err, 200)
	evaluated := false
	for _, a := range h.srv.Audit(t) {
		evaluated = evaluated || (a.Event == "ruleset.evaluated" && a.Operation == "mergePull")
	}
	if !evaluated {
		t.Fatal("no ruleset.evaluated for the merge")
	}
}

// TestNestedTeamReviews: a team's review may come from a member of a team
// below it, for a request and for CODEOWNERS, and not from a team above.
// Ruleset bypass takes a direct member.
func TestNestedTeamReviews(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, tok := addErin(t, h)
	alice, bob, erin := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(tok)
	h.srv.Git.Push(fixture.RepoWidgets, "main", "Owners", map[string]string{"CODEOWNERS": "pkg/ @acme/eng\n"})
	for _, x := range [][2]string{{"eng", ""}, {"backend", "eng"}, {"db", "backend"}, {"dba", "db"}} {
		body := client.CreateTeam{Name: x[0]}
		if x[1] != "" {
			body.Parent = &x[1]
		}
		c, err := alice.CreateTeamWithResponse(ctx, "acme", body)
		want(t, "create "+x[0], c, err, 201)
	}
	sr, err := alice.SetTeamRepositoryWithResponse(ctx, "acme", "eng", "widgets", client.SetTeamRepository{Role: "write"})
	want(t, "eng writes widgets", sr, err, 200)
	am, err := alice.AddTeamMemberWithResponse(ctx, "acme", "db", "erin", client.SetTeamMember{})
	want(t, "erin on db", am, err, 204)
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "owners",
		BypassActors: &[]client.BypassActor{{Kind: client.BypassActorKindTeam, Name: "eng"}},
		Conditions:   client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}},
		Rules: []client.RulesetRule{{Type: client.PullRequest, Parameters: &client.PullRequestRuleParameters{
			RequireCodeOwnerReview: ptr(true)}}}})
	want(t, "the ruleset", rs, err, 201)

	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main"})
	want(t, "open", cr, err, 201)
	if rt := cr.JSON201.RequestedTeams; len(rt) != 1 || rt[0].Slug != "eng" {
		t.Fatalf("code owners asked: %+v", rt)
	}
	rq, err := alice.RequestPullReviewersWithResponse(ctx, "acme", "widgets", 1, client.PullReviewerLogins{TeamReviewers: &[]string{"dba"}})
	want(t, "ask dba, below erin's team", rq, err, 200)

	blocker := func() *client.MergeBlocker {
		t.Helper()
		g, err := erin.GetPullWithResponse(ctx, "acme", "widgets", 1)
		want(t, "get", g, err, 200)
		if b := g.JSON200.MergeBlockers; b != nil {
			for _, x := range *b {
				if x.Kind == client.BlockerCodeOwners {
					return &x
				}
			}
		}
		return nil
	}
	if b := blocker(); b == nil || b.Bypassed {
		t.Fatalf("erin, on a team below the bypassing one: %+v", b)
	}
	am, err = alice.AddTeamMemberWithResponse(ctx, "acme", "eng", "erin", client.SetTeamMember{})
	want(t, "erin on eng", am, err, 204)
	if b := blocker(); b == nil || !b.Bypassed {
		t.Fatalf("erin, on the bypassing team: %+v", b)
	}
	rm, err := alice.RemoveTeamMemberWithResponse(ctx, "acme", "eng", "erin")
	want(t, "erin off eng", rm, err, 204)

	ap, err := erin.CreatePullReviewWithResponse(ctx, "acme", "widgets", 1, client.CreatePullReview{Event: client.ReviewEventApprove})
	want(t, "erin approves", ap, err, 201)
	if b := blocker(); b != nil {
		t.Fatalf("after erin's approval: %+v", b)
	}
	g, err := bob.GetPullWithResponse(ctx, "acme", "widgets", 1)
	want(t, "get", g, err, 200)
	if rt := g.JSON200.RequestedTeams; len(rt) != 1 || rt[0].Slug != "dba" {
		t.Fatalf("still asked, want dba alone: %+v", rt)
	}
}

// TestReviewWorkflow: team review requests, pending reviews, suggestions.
func TestReviewWorkflow(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	git := h.srv.Git
	W := fixture.RepoWidgets
	tm, err := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "core"})
	want(t, "team", tm, err, 201)
	am, err := alice.AddTeamMemberWithResponse(ctx, "acme", "core", "alice", client.SetTeamMember{})
	want(t, "alice joins core", am, err, 204)
	git.Push(W, "feature/x", "Lines", map[string]string{"pkg/w/w.go": "package w\n\nfunc A() {}\nfunc B() {}\n"})
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main"})
	want(t, "open", cr, err, 201)

	// Teams.
	rq, err := alice.RequestPullReviewersWithResponse(ctx, "acme", "widgets", 1, client.PullReviewerLogins{TeamReviewers: &[]string{"core"}})
	want(t, "ask core", rq, err, 200)
	if rt := rq.JSON200.RequestedTeams; len(rt) != 1 || rt[0].Slug != "core" {
		t.Fatalf("teams %+v", rt)
	}
	rq, err = alice.RequestPullReviewersWithResponse(ctx, "acme", "widgets", 1, client.PullReviewerLogins{TeamReviewers: &[]string{"nope"}})
	want(t, "no such team", rq, err, 400)
	rq, err = alice.RequestPullReviewersWithResponse(ctx, "acme", "widgets", 1, client.PullReviewerLogins{})
	want(t, "nobody", rq, err, 400)

	// A pending review: alice's alone until she submits it.
	pr, err := alice.CreatePullReviewWithResponse(ctx, "acme", "widgets", 1, client.CreatePullReview{Event: client.ReviewEventPending,
		Comments: &[]client.ReviewCommentDraft{{Path: "pkg/w/w.go", Line: 4, StartLine: ptr(3),
			Body: "Shorter:\n```suggestion\nfunc AB() {}\n```"}}})
	want(t, "pending", pr, err, 201)
	if pr.JSON201.State != client.ReviewPending {
		t.Fatalf("state %s", pr.JSON201.State)
	}
	again, err := alice.CreatePullReviewWithResponse(ctx, "acme", "widgets", 1, client.CreatePullReview{Event: client.ReviewEventPending})
	want(t, "a second pending", again, err, 409)
	lc, err := alice.CreatePullReviewCommentWithResponse(ctx, "acme", "widgets", 1, client.CreatePullReviewComment{Body: "And this.",
		Path: ptr("pkg/w/w.go"), Line: ptr(1), ReviewId: &pr.JSON201.Id})
	want(t, "add to pending", lc, err, 201)
	if !lc.JSON201.Pending {
		t.Fatal("not pending")
	}
	count := func(c *client.ClientWithResponses) (reviews, comments int) {
		t.Helper()
		r, err := c.ListPullReviewsWithResponse(ctx, "acme", "widgets", 1, nil)
		want(t, "reviews", r, err, 200)
		l, err := c.ListPullReviewCommentsWithResponse(ctx, "acme", "widgets", 1, nil)
		want(t, "comments", l, err, 200)
		return len(r.JSON200.Items), len(l.JSON200.Items)
	}
	if r, c := count(bob); r != 0 || c != 0 {
		t.Fatalf("bob sees %d reviews, %d comments of alice's pending one", r, c)
	}
	if r, c := count(alice); r != 1 || c != 2 {
		t.Fatalf("alice sees %d, %d", r, c)
	}
	sb, err := bob.SubmitPullReviewWithResponse(ctx, "acme", "widgets", 1, pr.JSON201.Id, client.SubmitPullReview{Event: client.SubmitComment})
	want(t, "bob submits alice's", sb, err, 404)
	sb, err = alice.SubmitPullReviewWithResponse(ctx, "acme", "widgets", 1, pr.JSON201.Id, client.SubmitPullReview{Event: client.SubmitApprove})
	want(t, "submit", sb, err, 200)
	if sb.JSON200.State != client.ReviewApproved {
		t.Fatalf("state %s", sb.JSON200.State)
	}
	if r, c := count(bob); r != 1 || c != 2 {
		t.Fatalf("after submitting bob sees %d, %d", r, c)
	}
	g, err := bob.GetPullWithResponse(ctx, "acme", "widgets", 1)
	want(t, "get", g, err, 200)
	if len(g.JSON200.RequestedTeams) != 0 || g.JSON200.ReviewDecision != client.DecisionApproved {
		t.Fatalf("a member's review answers the team: %+v, %s", g.JSON200.RequestedTeams, g.JSON200.ReviewDecision)
	}
	// Discarding: only a pending one.
	p2, err := bob.CreatePullReviewWithResponse(ctx, "acme", "widgets", 1, client.CreatePullReview{Event: client.ReviewEventPending})
	want(t, "bob's pending", p2, err, 201)
	del, err := bob.DeletePullReviewWithResponse(ctx, "acme", "widgets", 1, p2.JSON201.Id)
	want(t, "discard", del, err, 204)
	del, err = alice.DeletePullReviewWithResponse(ctx, "acme", "widgets", 1, sb.JSON200.Id)
	want(t, "discard a submitted one", del, err, 409)

	// Suggestions.
	l, err := bob.ListPullReviewCommentsWithResponse(ctx, "acme", "widgets", 1, nil)
	want(t, "comments", l, err, 200)
	var sug client.PullReviewComment
	for _, c := range l.JSON200.Items {
		if c.Suggestion != nil {
			sug = c
		}
	}
	if sug.Suggestion == nil || !sug.Suggestion.Applicable || sug.Suggestion.Replacement != "func AB() {}\n" || *sug.StartLine != 3 {
		t.Fatalf("suggestion %+v", sug)
	}
	ap, err := dave.ApplyPullSuggestionsWithResponse(ctx, "acme", "widgets", 1, client.ApplySuggestions{CommentIds: []uuid.UUID{sug.Id}})
	if err != nil || ap.StatusCode() == 201 {
		t.Fatalf("dave can't push widgets: %v %d", err, ap.StatusCode())
	}
	ap, err = bob.ApplyPullSuggestionsWithResponse(ctx, "acme", "widgets", 1, client.ApplySuggestions{CommentIds: []uuid.UUID{lc.JSON201.Id}})
	want(t, "no suggestion", ap, err, 400)
	ap, err = bob.ApplyPullSuggestionsWithResponse(ctx, "acme", "widgets", 1, client.ApplySuggestions{CommentIds: []uuid.UUID{sug.Id}})
	want(t, "apply", ap, err, 201)
	b, _, err := git.BlobView(ctx, server.RepoKey{ID: W}, "feature/x", "pkg/w/w.go")
	if err != nil || b.File.Content != "package w\n\nfunc AB() {}\n" {
		t.Fatalf("file %q, %v", b.File.Content, err)
	}
	if c := ap.JSON201.Comments[0]; !c.Resolved || c.Suggestion.AppliedCommitSha == nil || *c.Suggestion.AppliedCommitSha != ap.JSON201.CommitSha || c.Suggestion.Applicable {
		t.Fatalf("applied comment %+v", c)
	}
	ap, err = bob.ApplyPullSuggestionsWithResponse(ctx, "acme", "widgets", 1, client.ApplySuggestions{CommentIds: []uuid.UUID{sug.Id}})
	want(t, "apply again", ap, err, 409)
}
