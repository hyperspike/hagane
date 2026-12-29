package rules

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

// The org's Actions policy file (S4 A8): .hagane/actions-policy.yml on its
// policy repo's default branch. It is where Actions' defaults loosen
// (agent write tokens, agent OIDC, agents' secrets and variables, first_time
// fork approval), so loosening goes through a reviewed pull request;
// workflow_policy rulesets only tighten.

// PolicyFile is the policy file's path in the policy repo.
const PolicyFile = ".hagane/actions-policy.yml"

// MaxPolicies is the most entries a policy file has.
const MaxPolicies = 50

type policyEntry struct {
	Repositories          []string          `yaml:"repositories"`
	Refs                  []string          `yaml:"refs"`
	AgentApproval         string            `yaml:"agent_approval"`
	AgentApprovalPaths    []string          `yaml:"agent_approval_paths"`
	AgentOIDC             bool              `yaml:"agent_oidc"`
	AgentTokenPermissions map[string]string `yaml:"agent_token_permissions"`
	ForkApproval          string            `yaml:"fork_approval"`
	AgentSecrets          []agentInputEntry `yaml:"agent_secrets"`
	AgentVariables        []agentInputEntry `yaml:"agent_variables"`
}

// ParsePolicyFile reads a policy file as org-level rulesets, one per
// entry, each applying to its repositories (default ~ALL) and refs (branch
// patterns; default ~ALL). keys are the agent_token_permissions keys
// there are. Any mistake refuses the whole file: half a policy is worse
// than none.
func ParsePolicyFile(content []byte, keys []string) ([]Ruleset, error) {
	var f struct {
		Policies []policyEntry `yaml:"policies"`
	}
	d := yaml.NewDecoder(bytes.NewReader(content))
	d.KnownFields(true)
	if err := d.Decode(&f); err != nil {
		return nil, fmt.Errorf("%s: %w", PolicyFile, err)
	}
	if len(f.Policies) > MaxPolicies {
		return nil, fmt.Errorf("%s: at most %d policies", PolicyFile, MaxPolicies)
	}
	var out []Ruleset
	for i, e := range f.Policies {
		bad := func(msg string) error { return fmt.Errorf("%s: policies[%d]: %s", PolicyFile, i, msg) }
		repos, refs := e.Repositories, e.Refs
		if len(repos) == 0 {
			repos = []string{"~ALL"}
		}
		if len(refs) == 0 {
			refs = []string{"~ALL"}
		}
		for _, p := range append(slices.Clone(repos), refs...) {
			if !ValidPattern(p) || len(p) > 255 {
				return nil, bad("not a pattern: " + p)
			}
		}
		p := PolicyParams{AgentApproval: e.AgentApproval, AgentApprovalPaths: e.AgentApprovalPaths, AgentOIDC: e.AgentOIDC,
			ForkApproval: e.ForkApproval}
		switch e.AgentApproval {
		case "", "never", "always":
			if len(e.AgentApprovalPaths) > 0 {
				return nil, bad("agent_approval_paths is for agent_approval: paths")
			}
		case "paths":
			if len(e.AgentApprovalPaths) == 0 || len(e.AgentApprovalPaths) > 50 {
				return nil, bad("agent_approval: paths names 1 to 50 agent_approval_paths")
			}
			for _, g := range e.AgentApprovalPaths {
				if !ValidPattern(g) {
					return nil, bad("not a path pattern: " + g)
				}
			}
		default:
			return nil, bad("agent_approval is never, paths or always")
		}
		if e.ForkApproval != "" && e.ForkApproval != "all_untrusted" && e.ForkApproval != "first_time" {
			return nil, bad("fork_approval is all_untrusted or first_time")
		}
		for k, v := range e.AgentTokenPermissions {
			if !slices.Contains(keys, k) {
				return nil, bad("agent_token_permissions: " + k + " isn't one of " + strings.Join(keys, ", "))
			}
			if v != "read" && v != "write" {
				return nil, bad("agent_token_permissions: " + k + " is read or write")
			}
			if p.AgentPermissions == nil {
				p.AgentPermissions = map[string]string{}
			}
			p.AgentPermissions[k] = v
		}
		for kind, es := range map[string][]agentInputEntry{"secret": e.AgentSecrets, "variable": e.AgentVariables} {
			gs, err := parseAgentInputs(kind, es, bad)
			if err != nil {
				return nil, err
			}
			p.AgentInputs = append(p.AgentInputs, gs...)
		}
		slices.SortFunc(p.AgentInputs, func(a, b AgentInput) int { return strings.Compare(a.Kind+" "+a.Name, b.Kind+" "+b.Name) })
		out = append(out, Ruleset{ID: fmt.Sprintf("policy-%d", i), Name: fmt.Sprintf("%s policies[%d]", PolicyFile, i), Level: "org",
			Target: "branch", Enforcement: "active", RefInclude: refs, RepoInclude: repos, Rules: []string{WorkflowPolicy}, Policy: &p})
	}
	return out, nil
}

// Tightening is p as a ruleset may set it: what loosens dropped.
func (p PolicyParams) Tightening() PolicyParams {
	return PolicyParams{AgentApproval: p.AgentApproval, AgentApprovalPaths: p.AgentApprovalPaths}
}

// Combine is what loosen (the policy file's) grants, held to the stricter
// approval of both (paths combined): rulesets tighten, never loosen.
func Combine(tighten, loosen PolicyParams) PolicyParams {
	out := loosen
	out.AgentApprovalPaths = slices.Clone(loosen.AgentApprovalPaths)
	if approvalLevel[tighten.AgentApproval] > approvalLevel[out.AgentApproval] {
		out.AgentApproval = tighten.AgentApproval
	}
	for _, g := range tighten.AgentApprovalPaths {
		if !slices.Contains(out.AgentApprovalPaths, g) {
			out.AgentApprovalPaths = append(out.AgentApprovalPaths, g)
		}
	}
	return out
}
