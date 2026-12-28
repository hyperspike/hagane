package actions

import "testing"

func TestTrust(t *testing.T) {
	person, writer, trusted := Actor{Kind: "user"}, Actor{Kind: "user", Writes: true}, Actor{Kind: "user", Trusted: true}
	agent, bot := Actor{Kind: "agent", Writes: true, Trusted: true}, Actor{Kind: "bot", Writes: true}
	for _, c := range []struct {
		name  string
		event string
		fork  bool
		who   Actor
		want  Decision
	}{
		{"a push", "push", false, writer, Decision{"trusted", "standard", FromHead, false}},
		{"a same-repo pull request", "pull_request", false, person, Decision{"trusted", "standard", FromHead, false}},
		{"a writer's fork", "pull_request", true, writer, Decision{"fork", "standard", FromHead, false}},
		{"a trusted poster's fork", "pull_request", true, trusted, Decision{"fork", "standard", FromHead, false}},
		{"an untrusted fork", "pull_request", true, person, Decision{"untrusted", "standard", FromBase, true}},
		{"pull_request_target from a fork", "pull_request_target", true, person, Decision{"default", "standard", FromDefault, false}},
		{"pull_request_target in the repo", "pull_request_target", false, writer, Decision{"default", "standard", FromDefault, false}},
		// The trusted-workflow policy: whatever the event, and however
		// trusted, never its own workflows, never standard runners.
		{"an agent's push", "push", false, agent, Decision{"agent", "agent", FromDefault, false}},
		{"an agent's pull request", "pull_request", false, agent, Decision{"agent", "agent", FromDefault, false}},
		{"an agent's fork", "pull_request", true, agent, Decision{"agent", "agent", FromDefault, false}},
		{"an agent's pull_request_target", "pull_request_target", true, agent, Decision{"agent", "agent", FromDefault, false}},
		{"anyone's issue", "issues", false, person, Decision{"default", "standard", FromDefault, false}},
		{"anyone's comment", "issue_comment", false, person, Decision{"default", "standard", FromDefault, false}},
		{"another run", "workflow_run", false, person, Decision{"default", "standard", FromDefault, false}},
		{"a dispatch", "repository_dispatch", false, writer, Decision{"default", "standard", FromDefault, false}},
		{"an agent's comment", "issue_comment", false, agent, Decision{"agent", "agent", FromDefault, false}},
		{"after an agent's run", "workflow_run", false, agent, Decision{"agent", "agent", FromDefault, false}},
		{"a bot's push", "push", false, bot, Decision{"agent", "agent", FromDefault, false}},
		{"a writer's new branch", "create", false, writer, Decision{"trusted", "standard", FromHead, false}},
		{"an agent's new branch", "create", false, agent, Decision{"agent", "agent", FromDefault, false}},
		{"a deleted branch", "delete", false, writer, Decision{"default", "standard", FromDefault, false}},
		{"a label", "label", false, person, Decision{"default", "standard", FromDefault, false}},
		{"a fork", "fork", false, person, Decision{"default", "standard", FromDefault, false}},
		{"a check run", "check_run", false, writer, Decision{"default", "standard", FromDefault, false}},
		{"a bot's check run", "check_run", false, bot, Decision{"agent", "agent", FromDefault, false}},
		{"a check suite", "check_suite", false, writer, Decision{"default", "standard", FromDefault, false}},
	} {
		if got := Trust(c.event, c.fork, c.who); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
	for trust, w := range map[string]bool{"trusted": true, "default": true, "fork": false, "untrusted": false, "agent": false} {
		if Writes(trust) != w {
			t.Errorf("Writes(%s) = %v", trust, !w)
		}
	}
}
