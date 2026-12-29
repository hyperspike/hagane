package rules

import (
	"regexp"
	"slices"
	"strings"
)

// Agent inputs (docs/design/agent-secrets.md): the Actions secrets and
// variables the org's policy file lets agent runs have. An agent run gets
// none by default. A grant names one secret or variable, and may narrow
// it to some agents (by login), some workflows (by path pattern) and some
// environments (a job deploying to one, once its deployment is approved).
// Granting loosens, so only the policy file grants; rulesets can't.

// MaxAgentInputs is the most grants an entry, or a run, holds.
const MaxAgentInputs = 50

// AgentInput is one grant of a secret or variable to agent runs.
type AgentInput struct {
	Kind string `json:"kind"` // secret or variable
	Name string `json:"name"` // as Actions stores it: upper case
	// Agents are the agents' logins, lower case; none is any agent.
	Agents []string `json:"agents,omitempty"`
	// Workflows are path patterns the run's workflow must match: one of
	// each list (entries that overlap add a list each); none is any.
	Workflows [][]string `json:"-"`
	// Environments are the environments, lower case, whose approved
	// deployments' jobs get it; none is every job of the run.
	Environments []string `json:"environments,omitempty"`
}

// inputName is a secret's or variable's name as Actions takes it.
var inputName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,254}$`)

// agentInputEntry is a grant as the policy file has it.
type agentInputEntry struct {
	Name         string   `yaml:"name"`
	Agents       []string `yaml:"agents"`
	Workflows    []string `yaml:"workflows"`
	Environments []string `yaml:"environments"`
}

// parseAgentInputs reads an entry's agent_secrets or agent_variables.
func parseAgentInputs(kind string, es []agentInputEntry, bad func(string) error) ([]AgentInput, error) {
	field := "agent_" + kind + "s"
	if len(es) > MaxAgentInputs {
		return nil, bad(field + ": at most 50")
	}
	var out []AgentInput
	for _, e := range es {
		name := strings.ToUpper(strings.TrimSpace(e.Name))
		if !inputName.MatchString(name) || strings.HasPrefix(name, "GITHUB_") || strings.HasPrefix(name, "GITEA_") ||
			strings.HasPrefix(name, "FORGEJO_") {
			return nil, bad(field + ": not a " + kind + "'s name: " + e.Name)
		}
		if slices.ContainsFunc(out, func(g AgentInput) bool { return g.Name == name }) {
			return nil, bad(field + ": " + name + " is named twice")
		}
		if len(e.Agents) > 50 || len(e.Workflows) > 50 || len(e.Environments) > 50 {
			return nil, bad(field + ": " + name + ": at most 50 agents, workflows and environments")
		}
		g := AgentInput{Kind: kind, Name: name}
		for _, a := range e.Agents {
			a = strings.ToLower(strings.TrimSpace(a))
			if a == "" || len(a) > 100 || strings.ContainsAny(a, " /*?~") {
				return nil, bad(field + ": " + name + ": not an agent's login: " + a)
			}
			g.Agents = append(g.Agents, a)
		}
		for _, w := range e.Workflows {
			if !ValidPattern(w) || strings.HasPrefix(w, "~") {
				return nil, bad(field + ": " + name + ": not a workflow path pattern: " + w)
			}
		}
		if len(e.Workflows) > 0 {
			g.Workflows = [][]string{slices.Clone(e.Workflows)}
		}
		for _, n := range e.Environments {
			n = strings.ToLower(strings.TrimSpace(n))
			if n == "" || len(n) > 255 || strings.ContainsAny(n, ",\\") {
				return nil, bad(field + ": " + name + ": not an environment's name: " + n)
			}
			g.Environments = append(g.Environments, n)
		}
		out = append(out, g)
	}
	return out, nil
}

// narrow is what both lists allow, where none is all: nil, true for all;
// ok false when they share nothing.
func narrow(a, b []string) (out []string, ok bool) {
	switch {
	case len(a) == 0:
		return slices.Clone(b), true
	case len(b) == 0:
		return slices.Clone(a), true
	}
	for _, x := range a {
		if slices.Contains(b, x) {
			out = append(out, x)
		}
	}
	return out, len(out) > 0
}

// mergeAgentInputs is what both grant: a secret or variable only if both
// name it, narrowed by both.
func mergeAgentInputs(p, o []AgentInput) []AgentInput {
	var out []AgentInput
	for _, a := range p {
		for _, b := range o {
			if a.Kind != b.Kind || a.Name != b.Name {
				continue
			}
			agents, ok1 := narrow(a.Agents, b.Agents)
			envs, ok2 := narrow(a.Environments, b.Environments)
			if !ok1 || !ok2 {
				continue
			}
			out = append(out, AgentInput{Kind: a.Kind, Name: a.Name, Agents: agents, Environments: envs,
				Workflows: append(slices.Clone(a.Workflows), b.Workflows...)})
		}
	}
	return out
}

// AgentInputsFor are p's grants that hold for a run of the workflow at
// path, as the run keeps them: agents and environments are checked as its
// jobs are handed out.
func (p PolicyParams) AgentInputsFor(path string) []AgentInput {
	out := []AgentInput{}
	for _, g := range p.AgentInputs {
		if !slices.ContainsFunc(g.Workflows, func(any []string) bool {
			return !slices.ContainsFunc(any, func(w string) bool { return Match(w, path) })
		}) {
			g.Workflows = nil
			out = append(out, g)
		}
	}
	if len(out) > MaxAgentInputs {
		out = out[:MaxAgentInputs]
	}
	return out
}
