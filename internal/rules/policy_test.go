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

func TestLockfileRule(t *testing.T) {
	t.Parallel()
	release := LockfileParams{Workflows: []string{".github/workflows/release*.yml"}}
	deploy := LockfileParams{Workflows: []string{"**/deploy.yml"}}
	if m := release.Merge(deploy); !slices.Equal(m.Workflows, []string{".github/workflows/release*.yml", "**/deploy.yml"}) {
		t.Errorf("merged %v", m.Workflows)
	}
	if m := release.Merge(LockfileParams{}); len(m.Workflows) != 0 || !m.Targets(".github/workflows/ci.yml") {
		t.Errorf("merged with every workflow: %v", m.Workflows)
	}
	if !deploy.Targets(".gitea/workflows/deploy.yml") || deploy.Targets(".github/workflows/ci.yml") {
		t.Error("targets")
	}
	types, ps := ParseRules(EncodeRules([]string{WorkflowLockfile, Deletion}, Params{Lockfile: &deploy}))
	if !slices.Equal(types, []string{WorkflowLockfile, Deletion}) || ps.Lockfile == nil || !slices.Equal(ps.Lockfile.Workflows, deploy.Workflows) {
		t.Fatalf("round trip: %v %+v", types, ps.Lockfile)
	}
	rs := Ruleset{ID: "1", Name: "locked", Level: "repo", Target: "branch", Enforcement: "evaluate", RefInclude: []string{"~DEFAULT_BRANCH"},
		Rules: types}
	rs.SetParams(ps)
	got := Lockfiles([]Ruleset{rs}, Repo{Name: "w", DefaultBranch: "main"}, "refs/heads/main")
	if len(got) != 1 || !got[0].Evaluate || got[0].Ruleset != "locked" || got[0].Rule != WorkflowLockfile {
		t.Errorf("lockfiles %+v", got)
	}
	if got := Lockfiles([]Ruleset{rs}, Repo{Name: "w", DefaultBranch: "main"}, "refs/heads/dev"); len(got) != 0 {
		t.Errorf("another branch: %+v", got)
	}
}
