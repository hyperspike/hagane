package rules

import (
	"slices"
	"testing"
)

func TestTierFloor(t *testing.T) {
	p := TierParams{Paths: []TierPaths{{Tier: TierMedium, Paths: []string{"lib/**"}}, {Tier: TierHigh, Paths: []string{"lib/auth/**", "deploy/**"}}}}
	floor, m := p.Floor([]string{"README.md", "lib/x.go", "lib/auth/token.go"})
	if floor != TierHigh || !slices.Equal(m[TierHigh], []string{"lib/auth/token.go"}) || !slices.Equal(m[TierMedium], []string{"lib/x.go"}) {
		t.Fatalf("floor %s %v", floor, m)
	}
	if floor, _ := p.Floor([]string{"README.md"}); floor != TierLow {
		t.Fatalf("no match: %s", floor)
	}
	if a := (TierApprovals{Medium: 1, High: 2}); a.For(TierLow) != 0 || a.For(TierMedium) != 1 || a.For(TierHigh) != 2 {
		t.Fatal("approvals by tier")
	}
}

func TestTierApproval(t *testing.T) {
	p := PolicyParams{AgentApproval: "tier"}
	for tier, want := range map[string]bool{TierLow: false, TierMedium: true, TierHigh: true, "": true} {
		if got := p.NeedsApproval(nil, true, tier); got != want {
			t.Errorf("tier %q: %v", tier, got)
		}
	}
	// Combined, the stricter wins: paths < tier < always.
	if m := (PolicyParams{AgentApproval: "paths"}).Merge(p); m.AgentApproval != "tier" {
		t.Errorf("paths and tier: %s", m.AgentApproval)
	}
	if m := p.Merge(PolicyParams{AgentApproval: "always"}); m.AgentApproval != "always" {
		t.Errorf("tier and always: %s", m.AgentApproval)
	}
}

func TestTierRoundTrip(t *testing.T) {
	in := Params{Tiers: &TierParams{Paths: []TierPaths{{Tier: TierHigh, Paths: []string{"deploy/**"}}}, Approvals: TierApprovals{High: 2}}}
	types, ps := ParseRules(EncodeRules([]string{ReviewTier}, in))
	if !slices.Equal(types, []string{ReviewTier}) || ps.Tiers == nil || ps.Tiers.Approvals.High != 2 || ps.Tiers.Paths[0].Paths[0] != "deploy/**" {
		t.Fatalf("round trip: %v %+v", types, ps.Tiers)
	}
	rs := Ruleset{ID: "1", Name: "t", Level: "repo", Target: "branch", Enforcement: "active", RefInclude: []string{"~DEFAULT_BRANCH"}}
	rs.SetParams(ps)
	if r := TierRules([]Ruleset{rs}, Repo{Name: "w", DefaultBranch: "main"}, "refs/heads/main"); len(r) != 1 || r[0].Rule != ReviewTier {
		t.Fatalf("tier rules: %+v", r)
	}
}
