package server_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestReviewTiers: a review_tier rule's paths set a pull request's floor,
// its impact on main's graph raises it, merging needs the tier's
// approvals, and a build still to come makes it provisional (S5, G6).
func TestReviewTiers(t *testing.T) {
	t.Parallel()
	h := newGraphHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	git := h.srv.Git
	W := fixture.RepoWidgets
	open := func(branch string, set map[string]string, del ...string) int64 {
		t.Helper()
		br, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: branch, From: "main"})
		want(t, "branch "+branch, br, err, 201)
		if set != nil {
			git.Push(W, branch, branch, set)
		}
		if len(del) > 0 {
			git.PushDelete(W, branch, branch, del...)
		}
		cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: branch, Head: branch, Base: "main"})
		want(t, "open "+branch, cr, err, 201)
		return cr.JSON201.Number
	}
	tier := func(n int64) client.PullReviewTier {
		t.Helper()
		r, err := bob.GetPullReviewTierWithResponse(ctx, "acme", "widgets", n)
		want(t, "tier", r, err, 200)
		return *r.JSON200
	}
	blockers := func(n int64) []string {
		t.Helper()
		r, err := bob.GetPullWithResponse(ctx, "acme", "widgets", n)
		want(t, "get", r, err, 200)
		var out []string
		if r.JSON200.MergeBlockers != nil {
			for _, b := range *r.JSON200.MergeBlockers {
				out = append(out, string(b.Kind))
			}
		}
		return out
	}

	// With no rule: computed, advisory. A new file nothing uses is low.
	readme := open("docs", map[string]string{"NOTES.txt": "notes\n"})
	if tr := tier(readme); tr.Tier != client.TierLow || len(tr.Rulesets) != 0 || tr.Graph.State != client.TierGraphUsed {
		t.Fatalf("no rule: %+v", tr)
	}

	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "tiers",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}},
		Rules: []client.RulesetRule{{Type: client.RuleReviewTier, Parameters: &client.PullRequestRuleParameters{
			TierPaths:     &[]client.TierPaths{{Tier: client.TierPathsHigh, Paths: []string{"deploy/**"}}},
			TierApprovals: &client.TierApprovals{Medium: ptr(1), High: ptr(2)}}}}})
	want(t, "the ruleset", rs, err, 201)
	if r := rs.JSON201.Rules[0]; r.Parameters == nil || r.Parameters.TierPaths == nil || len(*r.Parameters.TierPaths) != 1 {
		t.Fatalf("rule %+v", r)
	}
	bad, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "bad",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"x"}}},
		Rules:      []client.RulesetRule{{Type: client.RuleReviewTier}}})
	want(t, "a review_tier rule with nothing", bad, err, 400)

	// The graph raises: Clean, in lib/util.go, is used from lib/lib.go.
	clean := open("clean", map[string]string{"lib/util.go": "package lib\n\nfunc Clean() { _ = 1 }\n"})
	tr := tier(clean)
	if tr.Tier != client.TierMedium || tr.Floor != client.TierLow || !slices.Equal(tr.Rulesets, []string{"tiers"}) ||
		tr.Graph.Dependents == 0 || tr.RequiredApprovals != 1 || tr.Approvals != 0 || tr.Reasons[0].Source != client.TierByGraph {
		t.Fatalf("clean: %+v", tr)
	}
	if b := blockers(clean); !slices.Contains(b, "review_tier") {
		t.Fatalf("clean's blockers: %v", b)
	}
	ap, err := alice.CreatePullReviewWithResponse(ctx, "acme", "widgets", clean, client.CreatePullReview{Event: client.ReviewEventApprove})
	want(t, "alice approves", ap, err, 201)
	if b := blockers(clean); slices.Contains(b, "review_tier") {
		t.Fatalf("clean's blockers once approved: %v", b)
	}
	if tr := tier(clean); tr.Approvals != 1 {
		t.Fatalf("clean approved: %+v", tr)
	}

	// The default thresholds, from no ruleset.
	if th := tr.Graph.Thresholds; th.High == nil || *th.High.Dependents != 25 || *th.High.DependentFiles != 10 || *th.High.Communities != 4 ||
		th.Medium == nil || *th.Medium.Dependents != 1 || *th.Medium.Communities != 2 || tr.Graph.ThresholdsFrom.High.Dependents != nil ||
		tr.Reasons[0].Ruleset != nil {
		t.Fatalf("clean's thresholds: %+v %+v", th, tr.Graph.ThresholdsFrom)
	}

	// Thresholds are checked.
	thresholds := func(name string, th client.TierThresholds) (*client.CreateRepoRulesetResponse, error) {
		return alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: name,
			Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}},
			Rules:      []client.RulesetRule{{Type: client.RuleReviewTier, Parameters: &client.PullRequestRuleParameters{TierThresholds: &th}}}})
	}
	r, err := thresholds("bad", client.TierThresholds{Medium: &client.TierThreshold{Communities: ptr(5)}})
	want(t, "medium above high", r, err, 400)
	if !strings.Contains(string(r.Body), "medium communities (5) is above high's (4)") {
		t.Fatalf("medium above high: %s", r.Body)
	}
	r, err = thresholds("bad", client.TierThresholds{High: &client.TierThreshold{Dependents: ptr(0)}})
	want(t, "a zero threshold", r, err, 400)

	// A ruleset's thresholds raise clean to high; a looser one's don't
	// lower it, the lowest of each winning.
	r, err = thresholds("strict", client.TierThresholds{High: &client.TierThreshold{Dependents: ptr(1)}})
	want(t, "strict", r, err, 201)
	strict := r.JSON201.Id
	if p := r.JSON201.Rules[0].Parameters; p.TierThresholds == nil || p.TierThresholds.High == nil || *p.TierThresholds.High.Dependents != 1 ||
		p.TierThresholds.Medium != nil {
		t.Fatalf("strict's rule: %+v", p.TierThresholds)
	}
	r, err = thresholds("loose", client.TierThresholds{High: &client.TierThreshold{Dependents: ptr(1000), Communities: ptr(9)}})
	want(t, "loose", r, err, 201)
	loose := r.JSON201.Id
	tr = tier(clean)
	if tr.Tier != client.TierHigh || tr.Reasons[0].Source != client.TierByGraph || tr.Reasons[0].Ruleset == nil ||
		*tr.Reasons[0].Ruleset != "strict" || *tr.Graph.Thresholds.High.Dependents != 1 || *tr.Graph.Thresholds.High.Communities != 4 ||
		tr.Graph.ThresholdsFrom.High.Dependents == nil || *tr.Graph.ThresholdsFrom.High.Dependents != "strict" ||
		tr.Graph.ThresholdsFrom.High.Communities != nil || tr.RequiredApprovals != 2 {
		t.Fatalf("clean, strict: %+v", tr)
	}
	for _, id := range []client.RulesetIDParam{strict, loose} {
		d, err := alice.DeleteRepoRulesetWithResponse(ctx, "acme", "widgets", id)
		want(t, "delete", d, err, 204)
	}
	if tr := tier(clean); tr.Tier != client.TierMedium {
		t.Fatalf("clean again: %+v", tr)
	}

	// The paths set the floor.
	deploy := open("deploy", map[string]string{"deploy/prod.yaml": "replicas: 3\n"})
	if tr := tier(deploy); tr.Tier != client.TierHigh || tr.Floor != client.TierHigh || tr.RequiredApprovals != 2 ||
		tr.Reasons[0].Source != client.TierByPath || tr.Reasons[0].PathsCount == nil || *tr.Reasons[0].PathsCount != 1 {
		t.Fatalf("deploy: %+v", tr)
	}

	// Deleting a test is high; a build of the head to come is provisional.
	git.Push(W, "main", "a test", map[string]string{"lib/util_test.go": "package lib\n"})
	untest := open("untest", nil, "lib/util_test.go")
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO graph_builds (repo_id, branch, commit_id, queued_at, not_before)
		VALUES ($1, 'untest', $2, $3, $3)`, W, git.Tip(W, "untest"), fixture.Now); err != nil {
		t.Fatal(err)
	}
	tr = tier(untest)
	if tr.Tier != client.TierHigh || tr.Graph.DeletedTests[0] != "lib/util_test.go" || tr.Graph.State != client.TierGraphBuilding ||
		tr.Graph.BuildRef == nil || *tr.Graph.BuildRef != "untest" {
		t.Fatalf("untest: %+v", tr)
	}
	br, err := bob.ListGraphBranchesWithResponse(ctx, "acme", "widgets", nil)
	want(t, "branches", br, err, 200)
	if b := br.JSON200.Builds; len(b) != 1 || b[0].Ref != "untest" || b[0].State != client.BuildQueued {
		t.Fatalf("builds: %+v", b)
	}
}
