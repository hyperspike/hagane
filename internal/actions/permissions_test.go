package actions

import (
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

func TestJobPermissions(t *testing.T) {
	node := func(s string) *yaml.Node {
		if s == "" {
			return &yaml.Node{}
		}
		var n yaml.Node
		if err := yaml.Unmarshal([]byte(s), &n); err != nil {
			t.Fatal(err)
		}
		return n.Content[0]
	}
	for _, c := range []struct {
		name, workflow, job, trust string
		want                       string // comma-separated; "!" for an error
	}{
		{"default", "", "", "trusted", "repo.contents.read,repo.metadata.read"},
		{"none at all", "{}", "", "trusted", "repo.metadata.read"},
		{"the job's replaces the workflow's", "write-all", "{issues: read}", "trusted", "repo.issues.read,repo.metadata.read"},
		{"the workflow's", "{contents: write}", "", "trusted", "repo.branches.write,repo.contents.read,repo.metadata.read"},
		{"merge takes both", "{contents: write, pull-requests: write}", "", "trusted",
			"repo.branches.write,repo.contents.read,repo.metadata.read,repo.pulls.create,repo.pulls.merge,repo.pulls.read"},
		{"read-all", "read-all", "", "trusted", "repo.actions.read,repo.contents.read,repo.issues.read,repo.metadata.read,repo.pulls.read"},
		{"write-all, untrusted", "write-all", "", "agent", "repo.actions.read,repo.contents.read,repo.issues.read,repo.metadata.read,repo.pulls.read"},
		{"actions", "{actions: write}", "", "trusted", "repo.actions.read,repo.actions.write,repo.metadata.read"},
		{"pull_request_target writes as asked", "{contents: write}", "", "default", "repo.branches.write,repo.contents.read,repo.metadata.read"},
		{"a fork's run only reads", "{contents: write}", "", "fork", "repo.contents.read,repo.metadata.read"},
		{"a write, capped", "{statuses: write}", "", "fork", "repo.contents.read,repo.metadata.read"},
		{"none", "{contents: none}", "", "trusted", "repo.metadata.read"},
		{"GitHub's, granting nothing", "{packages: write, id-token: write}", "", "trusted", "repo.metadata.read"},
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
