package rules

import (
	"slices"
	"strings"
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

func TestTierThresholds(t *testing.T) {
	// Unset is the default's, which is today's: medium at any dependent
	// or two communities, high at 25, 10 or 4.
	if d := (TierThresholds{}).Defaulted(); d != DefaultThresholds ||
		d.Medium != (TierThreshold{1, 1, 2}) || d.High != (TierThreshold{25, 10, 4}) {
		t.Fatalf("defaults: %+v", d)
	}
	if a := Thresholds(nil); a.TierThresholds != DefaultThresholds || len(a.From[TierHigh]) != 0 {
		t.Fatalf("no rules: %+v", a)
	}

	// Checked: positive, and medium at most high once defaulted.
	for _, c := range []struct {
		in   TierThresholds
		want string
	}{
		{TierThresholds{High: TierThreshold{Dependents: 5}}, ""},
		{TierThresholds{Medium: TierThreshold{Communities: 3}, High: TierThreshold{Communities: 3}}, ""},
		{TierThresholds{Medium: TierThreshold{Communities: 5}}, "tier_thresholds' medium communities (5) is above high's (4)"},
		{TierThresholds{High: TierThreshold{DependentFiles: 1}, Medium: TierThreshold{DependentFiles: 2}},
			"tier_thresholds' medium dependent_files (2) is above high's (1)"},
		{TierThresholds{High: TierThreshold{Dependents: -1}}, "tier_thresholds' high dependents is a positive number"},
	} {
		if got := c.in.Check(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.in, got, c.want)
		}
	}

	// Combined, the lowest of each wins; a rule's unset ones are the
	// default's, so a looser rule doesn't loosen another's.
	loose := TierRule{Hit: Hit{Ruleset: "loose"}, Params: TierParams{Thresholds: TierThresholds{High: TierThreshold{Dependents: 100, Communities: 8}}}}
	strict := TierRule{Hit: Hit{Ruleset: "strict"}, Params: TierParams{Thresholds: TierThresholds{
		Medium: TierThreshold{Communities: 3}, High: TierThreshold{Dependents: 10, Communities: 5}}}}
	plain := TierRule{Hit: Hit{Ruleset: "plain"}, Params: TierParams{Approvals: TierApprovals{High: 2}}}
	if a := Thresholds([]TierRule{loose}); a.High.Dependents != 100 || a.From[TierHigh]["dependents"] != "loose" {
		t.Fatalf("loose alone: %+v", a)
	}
	// strict's medium communities, 3, loses to loose's default, 2.
	if a := Thresholds([]TierRule{loose, strict}); a.High != (TierThreshold{10, 10, 5}) || a.Medium != (TierThreshold{1, 1, 2}) ||
		a.From[TierHigh]["communities"] != "strict" || a.From[TierMedium]["communities"] != "" {
		t.Fatalf("loose and strict: %+v", a)
	}
	a := Thresholds([]TierRule{loose, plain, strict})
	if a.High != (TierThreshold{10, 10, 4}) || a.Medium != (TierThreshold{1, 1, 2}) {
		t.Fatalf("combined: %+v", a.TierThresholds)
	}
	if f := a.From; f[TierHigh]["dependents"] != "strict" || f[TierHigh]["communities"] != "" || f[TierMedium]["communities"] != "" ||
		f[TierHigh]["dependent_files"] != "" {
		t.Fatalf("from: %+v", f)
	}
	// A value set to the default's is from the rule that sets it.
	same := TierRule{Hit: Hit{Ruleset: "same"}, Params: TierParams{Thresholds: TierThresholds{High: TierThreshold{Communities: 4}}}}
	if a := Thresholds([]TierRule{plain, same}); a.From[TierHigh]["communities"] != "same" {
		t.Fatalf("same: %+v", a.From)
	}

	// Two rules of one ruleset merge the same way, leaving defaults unset.
	m := loose.Params.Thresholds.Merge(strict.Params.Thresholds)
	if m != (TierThresholds{High: TierThreshold{Dependents: 10, Communities: 5}}) {
		t.Fatalf("merge: %+v", m)
	}

	// Stored and read back; a rule without thresholds stores none.
	in := Params{Tiers: &TierParams{Paths: []TierPaths{}, Thresholds: strict.Params.Thresholds}}
	if _, ps := ParseRules(EncodeRules([]string{ReviewTier}, in)); ps.Tiers.Thresholds != strict.Params.Thresholds {
		t.Fatalf("round trip: %+v", ps.Tiers)
	}
	if b := string(EncodeRules([]string{ReviewTier}, Params{Tiers: &plain.Params})); strings.Contains(b, "thresholds") {
		t.Fatalf("stored: %s", b)
	}
}
