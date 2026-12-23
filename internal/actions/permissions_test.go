package actions

import (
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

// node is s's YAML node; an empty one for "".
func node(t *testing.T, s string) *yaml.Node {
	t.Helper()
	if s == "" {
		return &yaml.Node{}
	}
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(s), &n); err != nil {
		t.Fatal(err)
	}
	return n.Content[0]
}

func TestJobPermissions(t *testing.T) {
	node := func(s string) *yaml.Node { return node(t, s) }
	for _, c := range []struct {
		name, workflow, job, trust string
		want                       string // comma-separated; "!" for an error
	}{
		{"default", "", "", "trusted", "repo.contents.read,repo.metadata.read,repo.packages.read"},
		{"packages", "{packages: write}", "", "trusted", "repo.metadata.read,repo.packages.read,repo.packages.write"},
		{"packages, a fork", "{packages: write}", "", "fork", "repo.metadata.read,repo.packages.read"},
		{"none at all", "{}", "", "trusted", "repo.metadata.read"},
		{"the job's replaces the workflow's", "write-all", "{issues: read}", "trusted", "repo.issues.read,repo.metadata.read"},
		{"the workflow's", "{contents: write}", "", "trusted", "repo.branches.write,repo.contents.read,repo.metadata.read,repo.releases.write"},
		{"merge takes both", "{contents: write, pull-requests: write}", "", "trusted",
			"repo.branches.write,repo.contents.read,repo.metadata.read,repo.pulls.create,repo.pulls.merge,repo.pulls.read,repo.releases.write"},
		{"read-all", "read-all", "", "trusted", "repo.actions.read,repo.contents.read,repo.findings.read,repo.issues.read,repo.metadata.read,repo.packages.read,repo.pulls.read"},
		{"write-all, untrusted", "write-all", "", "agent", "repo.actions.read,repo.contents.read,repo.issues.read,repo.metadata.read,repo.packages.read,repo.pulls.read"},
		{"actions", "{actions: write}", "", "trusted", "repo.actions.read,repo.actions.write,repo.metadata.read"},
		{"pull_request_target writes as asked", "{contents: write}", "", "default", "repo.branches.write,repo.contents.read,repo.metadata.read,repo.releases.write"},
		{"a fork's run only reads", "{contents: write}", "", "fork", "repo.contents.read,repo.metadata.read"},
		{"a write, capped", "{statuses: write}", "", "fork", "repo.contents.read,repo.metadata.read"},
		{"findings upload", "{security-events: write}", "", "trusted", "repo.findings.read,repo.findings.write,repo.metadata.read"},
		// Findings can name weaknesses not yet fixed: a fork never reads them.
		{"findings, a fork", "{security-events: write}", "", "fork", "repo.metadata.read"},
		{"findings, read-all, a fork", "read-all", "", "fork", "repo.actions.read,repo.contents.read,repo.issues.read,repo.metadata.read,repo.packages.read,repo.pulls.read"},
		{"none", "{contents: none}", "", "trusted", "repo.metadata.read"},
		{"GitHub's, granting nothing", "{pages: write, id-token: write}", "", "trusted", "repo.metadata.read"},
		{"a typo", "{content: read}", "", "trusted", "!"},
		{"a bad level", "{contents: admin}", "", "trusted", "!"},
		{"a bad scalar", "write", "", "trusted", "!"},
	} {
		got, err := JobPermissions(node(c.workflow), node(c.job), c.trust)
		if c.want == "!" {
			if err == nil {
				t.Errorf("%s: %v, want an error", c.name, got)
			}
			continue
		}
		if err != nil || !slices.Equal(got, strings.Split(c.want, ",")) {
			t.Errorf("%s: %v %v, want %s", c.name, got, err, c.want)
		}
	}
}

func TestJobIDToken(t *testing.T) {
	for _, c := range []struct {
		name, workflow, job, trust string
		want                       bool
	}{
		{"none asked", "", "", "trusted", false},
		{"the job asks", "", "{id-token: write, contents: read}", "trusted", true},
		{"the workflow asks", "{id-token: write}", "", "default", true},
		{"the job's replaces it", "{id-token: write}", "{contents: read}", "trusted", false},
		{"write-all", "write-all", "", "trusted", true},
		{"read only", "{id-token: read}", "", "trusted", false},
		{"a fork's", "{id-token: write}", "", "fork", false},
		{"an untrusted run's", "write-all", "", "untrusted", false},
		{"an agent's", "{id-token: write}", "", "agent", false},
	} {
		if got := JobIDToken(node(t, c.workflow), node(t, c.job), c.trust); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

// An org that lets agent runs write contents hasn't let them release.
func TestAgentGrantsNoReleases(t *testing.T) {
	if got := (Grants{Write: []string{"contents"}}).Perms(); len(got) != 1 || got[0] != "repo.branches.write" {
		t.Errorf("granted %v", got)
	}
}

// Packages are granted when it names them: its run then pushes agent-* tags
// only, which the database sees to.
func TestAgentGrantsPackages(t *testing.T) {
	if got := (Grants{Write: []string{"packages"}}).Perms(); len(got) != 1 || got[0] != "repo.packages.write" {
		t.Errorf("granted %v", got)
	}
}
