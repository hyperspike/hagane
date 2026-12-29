package rules

import (
	"slices"
	"testing"
)

func TestParsePolicyFile(t *testing.T) {
	keys := []string{"contents", "pull-requests"}
	sets, err := ParsePolicyFile([]byte(`policies:
  - repositories: [widgets]
    refs: [~DEFAULT_BRANCH, release]
    agent_oidc: true
    agent_token_permissions: {contents: write}
  - repositories: [site]
    fork_approval: first_time
  - repositories: [widgets]
    refs: [release]
`), keys)
	if err != nil || len(sets) != 3 {
		t.Fatalf("%v %v", sets, err)
	}
	repo := Repo{Name: "widgets", DefaultBranch: "main"}
	p, _ := Policy(sets, repo, "refs/heads/main")
	if !p.AgentOIDC || p.AgentPermissions["contents"] != "write" || p.ForkApproval != "" {
		t.Errorf("widgets: %+v", p)
	}
	if p, _ := Policy(sets, repo, "refs/heads/release"); p.AgentOIDC || len(p.AgentPermissions) != 0 {
		t.Errorf("overlapping entries combine most restrictively: %+v", p)
	}
	if p, _ := Policy(sets, Repo{Name: "site", DefaultBranch: "main"}, "refs/heads/main"); p.AgentOIDC || p.ForkApproval != "first_time" {
		t.Errorf("site: %+v", p)
	}
	for what, bad := range map[string]string{
		"an unknown field":       "policies:\n  - agent_odic: true\n",
		"an unknown key":         "policies:\n  - agent_token_permissions: {packages: write}\n",
		"a bad level":            "policies:\n  - agent_token_permissions: {contents: admin}\n",
		"a bad fork approval":    "policies:\n  - fork_approval: sometimes\n",
		"paths without paths":    "policies:\n  - agent_approval: paths\n",
		"paths without the mode": "policies:\n  - agent_approval_paths: [x]\n",
		"not yaml":               "policies: [",
	} {
		if _, err := ParsePolicyFile([]byte(bad), keys); err == nil {
			t.Errorf("%s: no error", what)
		}
	}
}

func TestCombine(t *testing.T) {
	loosen := PolicyParams{AgentOIDC: true, AgentPermissions: map[string]string{"contents": "write"}, ForkApproval: "first_time",
		AgentApproval: "paths", AgentApprovalPaths: []string{"a/**"}}
	ruleset := PolicyParams{AgentOIDC: true, ForkApproval: "first_time", AgentPermissions: map[string]string{"issues": "write"},
		AgentApproval: "paths", AgentApprovalPaths: []string{"b/**"}}
	got := Combine(ruleset.Tightening(), loosen)
	if !got.AgentOIDC || got.ForkApproval != "first_time" || len(got.AgentPermissions) != 1 || got.AgentPermissions["contents"] != "write" ||
		!slices.Equal(got.AgentApprovalPaths, []string{"a/**", "b/**"}) {
		t.Errorf("a ruleset loosened or didn't tighten: %+v", got)
	}
	if got := Combine(PolicyParams{AgentApproval: "always"}, loosen); got.AgentApproval != "always" {
		t.Errorf("always: %+v", got)
	}
	if got := Combine(ruleset.Tightening(), PolicyParams{}); got.AgentOIDC || got.ForkApproval != "" || len(got.AgentPermissions) != 0 {
		t.Errorf("a ruleset alone loosened: %+v", got)
	}
}

func TestAgentInputs(t *testing.T) {
	sets, err := ParsePolicyFile([]byte(`policies:
  - repositories: [widgets]
    agent_secrets:
      - name: anthropic_api_key
        agents: [Reviewer]
        workflows: [.github/workflows/hagane-reviewer.yml]
      - name: DEPLOY_KEY
        environments: [Production]
    agent_variables:
      - name: REGION
  - repositories: [widgets]
    refs: [release]
    agent_secrets:
      - name: DEPLOY_KEY
        environments: [staging]
`), nil)
	if err != nil {
		t.Fatal(err)
	}
	repo := Repo{Name: "widgets", DefaultBranch: "main"}
	p, _ := Policy(sets, repo, "refs/heads/main")
	got := p.AgentInputsFor(".github/workflows/hagane-reviewer.yml")
	if len(got) != 3 || got[0].Name != "ANTHROPIC_API_KEY" || !slices.Equal(got[0].Agents, []string{"reviewer"}) ||
		got[1].Name != "DEPLOY_KEY" || !slices.Equal(got[1].Environments, []string{"production"}) || got[2].Kind != "variable" {
		t.Fatalf("the reviewer's workflow: %+v", got)
	}
	if got := p.AgentInputsFor(".github/workflows/ci.yml"); len(got) != 2 || got[0].Name != "DEPLOY_KEY" {
		t.Fatalf("another workflow: %+v", got)
	}
	// Overlapping entries: only what both grant, where both allow it.
	if p, _ := Policy(sets, repo, "refs/heads/release"); len(p.AgentInputs) != 0 {
		t.Fatalf("production and staging share nothing: %+v", p.AgentInputs)
	}
	if got := Combine(PolicyParams{}, p); len(got.AgentInputs) != 3 {
		t.Fatalf("the policy file's grants: %+v", got)
	}
	if got := Combine(p.Tightening(), PolicyParams{}); len(got.AgentInputs) != 0 {
		t.Fatalf("a ruleset granted: %+v", got)
	}
	for what, bad := range map[string]string{
		"a bad name":     "policies:\n  - agent_secrets: [{name: 'no-dashes'}]\n",
		"a reserved one": "policies:\n  - agent_secrets: [{name: GITHUB_TOKEN}]\n",
		"twice":          "policies:\n  - agent_variables: [{name: A}, {name: a}]\n",
		"a bad workflow": "policies:\n  - agent_secrets: [{name: A, workflows: ['~ALL']}]\n",
		"a bad agent":    "policies:\n  - agent_secrets: [{name: A, agents: ['a b']}]\n",
		"unknown field":  "policies:\n  - agent_secrets: [{name: A, scope: org}]\n",
	} {
		if _, err := ParsePolicyFile([]byte(bad), nil); err == nil {
			t.Errorf("%s: no error", what)
		}
	}
}
