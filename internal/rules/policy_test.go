package rules

import (
	"slices"
	"testing"
)

func TestPolicy(t *testing.T) {
	org := PolicyParams{AgentApproval: "paths", AgentApprovalPaths: []string{"infra/**"}, AgentOIDC: true,
		AgentPermissions: map[string]string{"contents": "write", "issues": "write"}, ForkApproval: "first_time"}
	repo := PolicyParams{AgentApprovalPaths: []string{"deploy/*"}, AgentOIDC: true,
		AgentPermissions: map[string]string{"contents": "write"}}
	m := org.Merge(repo)
	if m.AgentApproval != "paths" || !slices.Equal(m.AgentApprovalPaths, []string{"infra/**", "deploy/*"}) || !m.AgentOIDC ||
		len(m.AgentPermissions) != 1 || m.AgentPermissions["contents"] != "write" || m.ForkApproval != "" {
		t.Fatalf("merged: %+v", m)
	}
	if m := org.Merge(PolicyParams{AgentApproval: "always"}); m.AgentApproval != "always" || m.AgentOIDC || len(m.AgentPermissions) != 0 {
		t.Fatalf("a stricter one wins: %+v", m)
	}
	for _, c := range []struct {
		changed []string
		known   bool
		want    bool
	}{{[]string{"src/a.go"}, true, false}, {[]string{"infra/k8s/a.yaml"}, true, true}, {nil, false, true}, {nil, true, false}} {
		if got := org.NeedsApproval(c.changed, c.known, ""); got != c.want {
			t.Errorf("%v %v: %v", c.changed, c.known, got)
		}
	}
	sets := []Ruleset{
		{ID: "1", Level: "repo", Target: "branch", Enforcement: "active", RefInclude: []string{"~ALL"}, Policy: &org},
		{ID: "2", Level: "repo", Target: "branch", Enforcement: "evaluate", RefInclude: []string{"~ALL"}, Policy: &PolicyParams{AgentApproval: "always"}},
	}
	p, ok := Policy(sets, Repo{Name: "w", DefaultBranch: "main"}, "refs/heads/x")
	if !ok || p.AgentApproval != "paths" {
		t.Fatalf("an evaluate-mode policy changed it: %+v %v", p, ok)
	}
	if _, ok := Policy(sets, Repo{Name: "w", DefaultBranch: "main"}, "refs/tags/v1"); ok {
		t.Fatal("a branch policy applied to a tag")
	}
}
