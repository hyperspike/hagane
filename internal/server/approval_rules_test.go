package server_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestApprovalRules: a named rule with a team for approvers blocks a pull
// request that changes its paths until one of the team approves; another
// reviewer's approval doesn't count for it, nor the rule of another path;
// a change to the rule counts again; stale approvals go as the base's
// pull_request rule says.
func TestApprovalRules(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, tok := addErin(t, h)
	alice, bob, erin := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(tok)
	git, W := h.srv.Git, fixture.RepoWidgets
	tm, err := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "security"})
	want(t, "team", tm, err, 201)
	sr, err := alice.SetTeamRepositoryWithResponse(ctx, "acme", "security", "widgets", client.SetTeamRepository{Role: "write"})
	want(t, "security writes widgets", sr, err, 200)
	am, err := alice.AddTeamMemberWithResponse(ctx, "acme", "security", "erin", client.SetTeamMember{})
	want(t, "erin on security", am, err, 204)

	mk := func(c *client.ClientWithResponses, b client.CreateApprovalRule, status int) *client.ApprovalRule {
		t.Helper()
		r, err := c.CreateRepoApprovalRuleWithResponse(ctx, "acme", "widgets", b)
		want(t, "rule "+b.Name, r, err, status)
		return r.JSON201
	}
	mk(bob, client.CreateApprovalRule{Name: "Security", Teams: &[]string{"security"}}, 403) // bob writes, but doesn't manage rules
	mk(alice, client.CreateApprovalRule{Name: "Security", Users: &[]string{"nobody-here"}}, 400)
	mk(alice, client.CreateApprovalRule{Name: "Security", Teams: &[]string{"nope"}}, 400)
	mk(alice, client.CreateApprovalRule{Name: "Security", Branches: &[]string{"a~b"}}, 400)
	sec := mk(alice, client.CreateApprovalRule{Name: "Security", Teams: &[]string{"acme/security"}, Paths: &[]string{"pkg/**"},
		Branches: &[]string{"~DEFAULT_BRANCH"}}, 201)
	if sec.RequiredApprovals != 1 || len(sec.Teams) != 1 || sec.Teams[0].Slug != "security" || len(sec.Users) != 0 {
		t.Fatalf("created %+v", sec)
	}
	if a := h.srv.Last(t); a.Event != "repo.approvalrule.created" || a.Detail["name"] != "Security" {
		t.Fatalf("audit %+v", a)
	}
	mk(alice, client.CreateApprovalRule{Name: "security"}, 409)
	mk(alice, client.CreateApprovalRule{Name: "Docs", Users: &[]string{"alice"}, Paths: &[]string{"*.md"}}, 201)
	mk(alice, client.CreateApprovalRule{Name: "Releases", Users: &[]string{"alice"}, Branches: &[]string{"release-*"}}, 201)
	l, err := bob.ListRepoApprovalRulesWithResponse(ctx, "acme", "widgets")
	want(t, "list", l, err, 200)
	if n := len(l.JSON200.Items); n != 3 || l.JSON200.Items[0].Name != "Docs" {
		t.Fatalf("list %+v", l.JSON200.Items)
	}

	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main"})
	want(t, "open", cr, err, 201)
	n := cr.JSON201.Number
	state := func() (client.PullApprovalRule, []client.MergeBlocker, bool) {
		t.Helper()
		r, err := bob.GetPullApprovalRulesWithResponse(ctx, "acme", "widgets", n)
		want(t, "rules", r, err, 200)
		if len(r.JSON200.Items) != 1 || r.JSON200.Items[0].Name != "Security" {
			t.Fatalf("applying rules %+v", r.JSON200.Items)
		}
		g, err := bob.GetPullWithResponse(ctx, "acme", "widgets", n)
		want(t, "get", g, err, 200)
		var bl []client.MergeBlocker
		if g.JSON200.MergeBlockers != nil {
			bl = *g.JSON200.MergeBlockers
		}
		return r.JSON200.Items[0], bl, g.JSON200.ViewerCan.Merge
	}
	s, bl, can := state()
	if s.Approvals != 0 || s.Satisfied || len(s.MatchedPaths) == 0 || can || len(bl) != 1 || bl[0].Kind != client.BlockerApprovalRule ||
		bl[0].RulesetId != sec.Id {
		t.Fatalf("before: %+v %+v %v", s, bl, can)
	}
	// alice may merge, but isn't of the rule's.
	ap, err := alice.CreatePullReviewWithResponse(ctx, "acme", "widgets", n, client.CreatePullReview{Event: client.ReviewEventApprove})
	want(t, "alice approves", ap, err, 201)
	if s, _, can := state(); s.Approvals != 0 || can {
		t.Fatalf("after alice: %+v %v", s, can)
	}
	m, err := bob.MergePullWithResponse(ctx, "acme", "widgets", n, nil, client.MergePull{})
	want(t, "merge while blocked", m, err, 409)
	if !strings.Contains(string(m.Body), "approval rule Security") {
		t.Fatalf("problem %s", m.Body)
	}
	ap, err = erin.CreatePullReviewWithResponse(ctx, "acme", "widgets", n, client.CreatePullReview{Event: client.ReviewEventApprove})
	want(t, "erin approves", ap, err, 201)
	if s, bl, can := state(); !s.Satisfied || len(s.ApprovedBy) != 1 || s.ApprovedBy[0].Login != "erin" || len(bl) != 0 || !can {
		t.Fatalf("after erin: %+v %+v %v", s, bl, can)
	}

	// Two needed: alice's approval counts once she's one of the rule's.
	up, err := alice.UpdateRepoApprovalRuleWithResponse(ctx, "acme", "widgets", sec.Id, client.UpdateApprovalRule{RequiredApprovals: ptr(2)})
	want(t, "two", up, err, 200)
	if s, _, can := state(); s.Satisfied || s.Approvals != 1 || can {
		t.Fatalf("needing two: %+v %v", s, can)
	}
	up, err = alice.UpdateRepoApprovalRuleWithResponse(ctx, "acme", "widgets", sec.Id, client.UpdateApprovalRule{Users: &[]string{"alice"}})
	want(t, "alice too", up, err, 200)
	if len(up.JSON200.Users) != 1 || len(up.JSON200.Teams) != 1 {
		t.Fatalf("updated %+v", up.JSON200)
	}
	if a := h.srv.Last(t); a.Event != "repo.approvalrule.updated" || a.Detail["before"] == nil {
		t.Fatalf("audit %+v", a)
	}
	if s, _, can := state(); !s.Satisfied || s.Approvals != 2 || !can {
		t.Fatalf("with alice: %+v %v", s, can)
	}

	// With the base dismissing stale reviews, a push takes both away.
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "stale",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}},
		Rules: []client.RulesetRule{{Type: client.PullRequest, Parameters: &client.PullRequestRuleParameters{
			DismissStaleReviewsOnPush: ptr(true)}}}})
	want(t, "ruleset", rs, err, 201)
	tip := git.Push(W, "feature/x", "More", map[string]string{"pkg/w/more.go": "package w\n"})
	if s, _, can := state(); s.Approvals != 0 || can {
		t.Fatalf("after a push: %+v %v", s, can)
	}
	up, err = alice.UpdateRepoApprovalRuleWithResponse(ctx, "acme", "widgets", sec.Id, client.UpdateApprovalRule{RequiredApprovals: ptr(1)})
	want(t, "one again", up, err, 200)
	ap, err = erin.CreatePullReviewWithResponse(ctx, "acme", "widgets", n, client.CreatePullReview{Event: client.ReviewEventApprove, CommitSha: &tip})
	want(t, "erin approves the head", ap, err, 201)
	m, err = bob.MergePullWithResponse(ctx, "acme", "widgets", n, nil, client.MergePull{})
	want(t, "merge", m, err, 200)
	r, err := bob.GetPullApprovalRulesWithResponse(ctx, "acme", "widgets", n)
	want(t, "rules once merged", r, err, 200)
	if len(r.JSON200.Items) != 0 {
		t.Fatalf("merged: %+v", r.JSON200.Items)
	}

	d, err := bob.DeleteRepoApprovalRuleWithResponse(ctx, "acme", "widgets", sec.Id)
	want(t, "bob deletes", d, err, 403)
	d, err = alice.DeleteRepoApprovalRuleWithResponse(ctx, "acme", "widgets", sec.Id)
	want(t, "delete", d, err, 204)
	g, err := alice.GetRepoApprovalRuleWithResponse(ctx, "acme", "widgets", sec.Id)
	want(t, "gone", g, err, 404)
}

// TestApprovalRuleSelfApproval: the author's own approval never counts for
// a rule that names them, and a rule with nobody who can approve says so.
func TestApprovalRuleSelfApproval(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	r, err := alice.CreateRepoApprovalRuleWithResponse(ctx, "acme", "widgets", client.CreateApprovalRule{Name: "Owners", Users: &[]string{"bob"}})
	want(t, "rule", r, err, 201)
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Mine", Head: "feature/x", Base: "main"})
	want(t, "open", cr, err, 201)
	ap, err := bob.CreatePullReviewWithResponse(ctx, "acme", "widgets", cr.JSON201.Number, client.CreatePullReview{Event: client.ReviewEventApprove})
	if err == nil && ap.StatusCode() == 201 {
		t.Fatal("bob approved his own pull request")
	}
	g, err := bob.GetPullWithResponse(ctx, "acme", "widgets", cr.JSON201.Number)
	want(t, "get", g, err, 200)
	if bl := g.JSON200.MergeBlockers; bl == nil || len(*bl) != 1 || !strings.Contains((*bl)[0].Message, "0 of 1") || g.JSON200.ViewerCan.Merge {
		t.Fatalf("blockers %+v", g.JSON200.MergeBlockers)
	}
	// An emergency override gets its holder past the rule, and nobody else.
	ov, err := alice.StartEmergencyOverrideWithResponse(ctx, "acme", client.StartEmergencyOverride{Repo: "acme/widgets",
		IssueNumber: cr.JSON201.Number, Reason: "Bob is away and this fixes the outage"})
	want(t, "override", ov, err, 201)
	ga, err := alice.GetPullApprovalRulesWithResponse(ctx, "acme", "widgets", cr.JSON201.Number)
	want(t, "alice's view", ga, err, 200)
	if it := ga.JSON200.Items; len(it) != 1 || !it[0].Bypassed || it[0].Satisfied {
		t.Fatalf("under the override: %+v", it)
	}
	gp, err := alice.GetPullWithResponse(ctx, "acme", "widgets", cr.JSON201.Number)
	want(t, "alice's pull", gp, err, 200)
	if !gp.JSON200.ViewerCan.Merge {
		t.Fatalf("alice can't merge under her override: %+v", gp.JSON200.MergeBlockers)
	}
	// Optional: required 0 shows the rule and blocks nothing.
	up, err := alice.UpdateRepoApprovalRuleWithResponse(ctx, "acme", "widgets", r.JSON201.Id, client.UpdateApprovalRule{RequiredApprovals: ptr(0)})
	want(t, "optional", up, err, 200)
	g, err = bob.GetPullWithResponse(ctx, "acme", "widgets", cr.JSON201.Number)
	want(t, "get", g, err, 200)
	if bl := g.JSON200.MergeBlockers; (bl != nil && len(*bl) != 0) || !g.JSON200.ViewerCan.Merge {
		t.Fatalf("optional rule blocks: %+v", g.JSON200.MergeBlockers)
	}
}
