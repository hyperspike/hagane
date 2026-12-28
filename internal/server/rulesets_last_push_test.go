package server_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestRulesetLastPushApproval: a pull_request rule with
// require_last_push_approval doesn't count the approval of whoever pushed
// the head, from the same push records as approval rules' pusher bar, and
// says so in its blocker; an org's rule with it binds a repo whose own
// rule hasn't it; once someone else pushes, the earlier approval counts.
func TestRulesetLastPushApproval(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	securityTeam(t, h) // erin, who may push and review
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	git := h.srv.Git
	for id, gid := range map[string]int{fixture.Alice: 51, fixture.Bob: 52} {
		if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = $2 WHERE id = $1`, id, gid); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 53 WHERE login = 'erin'`); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"alice": 51, "bob": 52, "erin": 53}
	drain := func() {
		t.Helper()
		if err := h.srv.Pushes(ctx); err != nil {
			t.Fatal(err)
		}
	}
	drain()

	main := client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}}
	rr, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "repo review", Conditions: main,
		Rules: []client.RulesetRule{{Type: client.PullRequest, Parameters: &client.PullRequestRuleParameters{
			RequiredApprovingReviewCount: ptr(1)}}}})
	want(t, "the repo's ruleset", rr, err, 201)
	orgConds := main
	orgConds.RepositoryName = &client.PatternCondition{Include: []string{"widgets"}}
	or, err := alice.CreateOrgRulesetWithResponse(ctx, "acme", client.CreateRuleset{Name: "org review", Conditions: orgConds,
		Rules: []client.RulesetRule{{Type: client.PullRequest, Parameters: &client.PullRequestRuleParameters{
			RequiredApprovingReviewCount: ptr(1), RequireLastPushApproval: ptr(true)}}}})
	want(t, "the org's ruleset", or, err, 201)
	if p := or.JSON201.Rules[0].Parameters; p == nil || p.RequireLastPushApproval == nil || !*p.RequireLastPushApproval {
		t.Fatalf("org rule %+v", or.JSON201.Rules[0])
	}
	// Only on the pull_request rule.
	bad, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "x", Conditions: main,
		Rules: []client.RulesetRule{{Type: client.RequiredStatusChecks, Parameters: &client.PullRequestRuleParameters{
			RequiredStatusChecks: &[]client.RequiredStatusCheck{{Context: "ci"}}, RequireLastPushApproval: ptr(true)}}}})
	want(t, "on required_status_checks", bad, err, 400)

	// alice pushes the branch, bob opens the pull request, alice approves.
	git.PushAs(fixture.RepoWidgets, "feature/x", "Alice's", map[string]string{"pkg/w/a.go": "package w\n"}, 51)
	drain()
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main"})
	want(t, "open", cr, err, 201)
	n := cr.JSON201.Number
	ap, err := alice.CreatePullReviewWithResponse(ctx, "acme", "widgets", n, client.CreatePullReview{Event: client.ReviewEventApprove})
	want(t, "alice approves", ap, err, 201)
	blockers := func() []client.MergeBlocker {
		t.Helper()
		g, err := bob.GetPullWithResponse(ctx, "acme", "widgets", n)
		want(t, "get", g, err, 200)
		if g.JSON200.MergeBlockers == nil {
			return nil
		}
		return *g.JSON200.MergeBlockers
	}
	bl := blockers()
	if len(bl) != 1 || bl[0].Ruleset != "org review" || bl[0].Kind != client.BlockerApprovals ||
		!strings.Contains(bl[0].Message, "0 of 1") || !strings.Contains(bl[0].Message, "Not counting @alice") {
		t.Fatalf("alice pushed the head: %+v", bl)
	}
	// erin pushes: alice's approval counts, and nothing blocks.
	git.PushAs(fixture.RepoWidgets, "feature/x", "Erin's", map[string]string{"pkg/w/e.go": "package w\n"}, 53)
	drain()
	if bl := blockers(); len(bl) != 0 {
		t.Fatalf("erin pushed the head: %+v", bl)
	}
}
