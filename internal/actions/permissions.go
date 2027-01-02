package actions

import (
	"fmt"
	"slices"
	"sort"

	"go.yaml.in/yaml/v4"
)

// A job token's permissions: a workflow's permissions: (a job's own
// replaces its workflow's, as on GitHub), mapped onto Hagane's catalogue
// and capped by the run's trust.

// scopes maps each GitHub permission key Hagane grants anything for to
// what read and write give. Keys GitHub has and Hagane doesn't serve
// (pages, discussions, ...) are accepted and grant nothing; any other key
// is a mistake, which fails the run.
var scopes = map[string][2][]string{
	"contents": {{"repo.contents.read"}, {"repo.contents.read", "repo.branches.write", "repo.releases.write"}},
	// As on GitHub (and Hagane's pulls:read and pulls:write scopes): a pull
	// request's comments, labels, assignees, reactions and timeline too,
	// which on a pull request the pull request permissions do as the issue
	// ones would (00570, 00620, x-permission-pull), and the repo's labels
	// and milestones; nothing on an issue. Merging takes contents: write
	// too (below), as on GitHub.
	"pull-requests": {{"repo.pulls.read"}, {"repo.pulls.read", "repo.pulls.create", "repo.pulls.triage", "repo.labels.write"}},
	"issues":        {{"repo.issues.read"}, {"repo.issues.read", "repo.issues.create", "repo.issues.triage", "repo.labels.write"}},
	"statuses":      {{"repo.contents.read"}, {"repo.contents.read", "repo.statuses.write"}},
	"checks":        {{"repo.contents.read"}, {"repo.contents.read", "repo.statuses.write"}},
	"actions":       {{"repo.actions.read"}, {"repo.actions.read", "repo.actions.write"}},
	// The repo's own registry.
	"packages": {{"repo.packages.read"}, {"repo.packages.read", "repo.packages.write"}},
	// Hagane's signed attestations (docs/design/attestations.md §5):
	// createAttestation, for jobs only.
	"attestations": {{"repo.packages.read"}, {"repo.packages.read", "repo.attestations.write"}},
	// Deployments for outside systems, recorded from a job (00284).
	"deployments": {{"repo.actions.read"}, {"repo.actions.read", "repo.deployments.write"}},
	// Code scanning's key: the code graph's findings (SARIF uploads).
	"security-events": {{"repo.findings.read"}, {"repo.findings.read", "repo.findings.write"}},
}

// id-token is JobIDToken's.
var grantsNothing = map[string]bool{
	"discussions": true, "id-token": true, "models": true,
	"pages": true, "repository-projects": true,
}

// DefaultPermissions are a job's when no permissions: says otherwise.
var DefaultPermissions = []string{"repo.contents.read", "repo.metadata.read", "repo.packages.read"}

// JobPermissions are the Hagane permissions of a job's token: job's
// permissions: if it has one, else its workflow's, else the default; a
// run whose trust may not write (Writes) gets only reads.
func JobPermissions(workflow, job *yaml.Node, trust string) ([]string, error) {
	return GrantedPermissions(workflow, job, trust, Grants{})
}

// Grants are what a workflow_policy lets an agent run hold beyond reads:
// Write, GitHub permissions: keys (contents, pull-requests, ...), and
// OIDC tokens. They mean nothing for any other trust.
type Grants struct {
	Write []string
	OIDC  bool
	// Held are the write permissions themselves, when the run has them
	// already (Perms).
	Held []string
}

// Perms are the Hagane write permissions g's keys give, as a job asking
// for them all would hold them (merging, with contents and pull-requests).
// Releases aren't among them: an agent publishes only with approval. Nor
// may its run point a package's tag that isn't agent-* (00128).
func (g Grants) Perms() []string {
	if g.Held != nil {
		return g.Held
	}
	var out []string
	for _, k := range g.Write {
		if s, ok := scopes[k]; ok {
			out = append(out, slices.DeleteFunc(slices.Clone(s[1]), func(p string) bool { return isRead(p) || p == "repo.releases.write" })...)
		}
	}
	if slices.Contains(out, "repo.branches.write") && slices.Contains(out, "repo.pulls.create") {
		out = append(out, "repo.pulls.merge")
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// PermissionKeys are the permissions: keys Hagane grants anything for.
func PermissionKeys() []string {
	out := make([]string, 0, len(scopes))
	for k := range scopes {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// GrantedPermissions is JobPermissions for a run g applies to: an agent
// run keeps the writes g grants.
func GrantedPermissions(workflow, job *yaml.Node, trust string, g Grants) ([]string, error) {
	n := job
	if n == nil || n.Kind == 0 {
		n = workflow
	}
	var perms []string
	switch {
	case n == nil || n.Kind == 0:
		perms = slices.Clone(DefaultPermissions)
	case n.Kind == yaml.ScalarNode:
		switch n.Value {
		case "read-all":
			perms = all(0)
		case "write-all":
			perms = all(1)
		case "":
			perms = []string{"repo.metadata.read"}
		default:
			return nil, fmt.Errorf("permissions: %q isn't read-all or write-all", n.Value)
		}
	case n.Kind == yaml.MappingNode:
		perms = []string{"repo.metadata.read"}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i].Value, n.Content[i+1].Value
			level := -1
			switch v {
			case "read":
				level = 0
			case "write":
				level = 1
			case "none":
			default:
				return nil, fmt.Errorf("permissions: %s: %q isn't read, write or none", k, v)
			}
			if s, ok := scopes[k]; ok {
				if level >= 0 {
					perms = append(perms, s[level]...) // #nosec G602 -- level is 0 or 1 here, and s is a [2][]string
				}
			} else if !grantsNothing[k] {
				return nil, fmt.Errorf("permissions: %q isn't a permission", k)
			}
		}
		// Merging takes both contents and pull-requests write, as on GitHub.
		if slices.Contains(perms, "repo.branches.write") && slices.Contains(perms, "repo.pulls.create") {
			perms = append(perms, "repo.pulls.merge")
		}
	default:
		return nil, fmt.Errorf("permissions: a map, read-all or write-all")
	}
	if !Writes(trust) {
		var granted []string
		if trust == "agent" {
			granted = g.Perms()
		}
		perms = slices.DeleteFunc(perms, func(p string) bool { return !isRead(p) && !slices.Contains(granted, p) })
	}
	sort.Strings(perms)
	return slices.Compact(perms), nil
}

// JobIDToken says a job may ask for OIDC tokens (§5.3): its permissions:
// (else its workflow's) grant id-token: write, or are write-all, and its
// run may hold writes (Writes). GitHub's default grants none.
func JobIDToken(workflow, job *yaml.Node, trust string) bool {
	return GrantedIDToken(workflow, job, trust, Grants{})
}

// GrantedIDToken is JobIDToken for a run g applies to: an agent run may
// have one when g.OIDC.
func GrantedIDToken(workflow, job *yaml.Node, trust string, g Grants) bool {
	n := job
	if n == nil || n.Kind == 0 {
		n = workflow
	}
	if !(Writes(trust) || trust == "agent" && g.OIDC) || n == nil {
		return false
	}
	switch n.Kind {
	case yaml.ScalarNode:
		return n.Value == "write-all"
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == "id-token" {
				return n.Content[i+1].Value == "write"
			}
		}
	}
	return false
}

func all(level int) []string {
	out := []string{"repo.metadata.read"}
	for _, s := range scopes {
		out = append(out, s[level]...)
	}
	if level == 1 {
		out = append(out, "repo.pulls.merge")
	}
	return out
}

// isRead says p only reads, so a run that may not write keeps it.
// Findings are the repo's writers' (they can name weaknesses not yet
// fixed), so reading them counts as a write here: an untrusted run, such
// as a fork's pull request, never sees them.
func isRead(p string) bool {
	return len(p) > 5 && p[len(p)-5:] == ".read" && p != "repo.findings.read"
}
