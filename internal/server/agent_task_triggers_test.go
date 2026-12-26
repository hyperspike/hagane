package server_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// tasksOf is widgets' tasks, newest first, as "#n source agent state
// issue=i parent=p pull=q".
func (h *harness) tasksOf(t *testing.T) []string {
	t.Helper()
	if err := h.srv.AgentTaskTriggers(context.Background()); err != nil {
		t.Fatal(err)
	}
	r, err := h.as(fixture.TokenAlice).ListRepoAgentTasksWithResponse(context.Background(), "acme", "widgets", &client.ListRepoAgentTasksParams{})
	want(t, "tasks", r, err, 200)
	out := []string{}
	for _, x := range r.JSON200.Items {
		s := fmt.Sprintf("#%d %s %s %s", x.Number, x.Source, x.Agent, x.State)
		for _, f := range []struct {
			k string
			v *int64
		}{{"issue", x.Issue}, {"parent", x.Parent}, {"pull", x.PullRequest}} {
			if f.v != nil {
				s += fmt.Sprintf(" %s=%d", f.k, *f.v)
			}
		}
		out = append(out, s)
	}
	return out
}

// timelineKinds are issue n's agent task entries, as "kind task".
func (h *harness) agentTimeline(t *testing.T, n int64) []string {
	t.Helper()
	r, err := h.as(fixture.TokenAlice).ListIssueTimelineWithResponse(context.Background(), "acme", "widgets", n, nil)
	want(t, "timeline", r, err, 200)
	out := []string{}
	for _, it := range r.JSON200.Items {
		if strings.HasPrefix(string(it.Kind), "agent_task_") {
			d := *it.Data
			s := fmt.Sprintf("%s %v", it.Kind, d["task"])
			if p, ok := d["pull"]; ok {
				s += fmt.Sprintf(" pull=%v", p)
			}
			if p, ok := d["state"]; ok {
				s += fmt.Sprintf(" %v", p)
			}
			out = append(out, s)
		}
	}
	return out
}

func same(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("%s:\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Assigning, labelling and mentioning start tasks; unassigning and
// unlabelling cancel them. Agents and readers start none.
func TestAgentTaskTriggers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	alice, bob, dave, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenAgentBob)
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO repo_grants (repo_id, principal_id, role_id)
		SELECT $1, $2, r.id FROM roles r WHERE r.enterprise_id IS NULL AND r.level = 'repo' AND r.name = 'read'`,
		fixture.RepoWidgets, fixture.Dave); err != nil {
		t.Fatal(err)
	}
	// More than an agent's default three active at once (00162).
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO agent_task_limits (agent_id, max_running, updated_at) VALUES ($1, 100, now())`,
		fixture.AgentBob); err != nil {
		t.Fatal(err)
	}
	same(t, "none yet", h.tasksOf(t))

	// Assignment: a task with the issue; once while it's open.
	iss, err := alice.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Flaky test", Body: ptr("It fails on Tuesdays.")})
	want(t, "an issue", iss, err, 201)
	n := iss.JSON201.Number
	as, err := bob.AddIssueAssigneesWithResponse(ctx, "acme", "widgets", n, client.IssueAssigneeLogins{Assignees: []string{"agent-bob"}})
	want(t, "assign the agent", as, err, 200)
	same(t, "assigned", h.tasksOf(t), fmt.Sprintf("#1 assignment agent-bob queued issue=%d", n))
	g, err := alice.GetRepoAgentTaskWithResponse(ctx, "acme", "widgets", 1)
	want(t, "the task", g, err, 200)
	if g.JSON200.RequestedBy != "bob" || g.JSON200.Prompt != "Flaky test\n\nIt fails on Tuesdays." || g.JSON200.Branch != "agent/agent-bob/1" {
		t.Fatalf("the task: %+v", g.JSON200)
	}
	var queued int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM events WHERE type = 'agent_task.queued' AND payload->>'number' = '1'`).Scan(&queued); err != nil || queued != 1 {
		t.Fatalf("agent_task.queued for Actions: %d %v", queued, err)
	}
	un, err := bob.RemoveIssueAssigneeWithResponse(ctx, "acme", "widgets", n, "agent-bob")
	want(t, "unassign", un, err, 200)
	same(t, "unassigned", h.tasksOf(t), fmt.Sprintf("#1 assignment agent-bob cancelled issue=%d", n))
	same(t, "the issue's timeline", h.agentTimeline(t, n), "agent_task_started 1", "agent_task_finished 1 cancelled")
	as, err = bob.AddIssueAssigneesWithResponse(ctx, "acme", "widgets", n, client.IssueAssigneeLogins{Assignees: []string{"agent-bob"}})
	want(t, "assign again", as, err, 200)
	same(t, "assigned again", h.tasksOf(t), fmt.Sprintf("#2 assignment agent-bob queued issue=%d", n), fmt.Sprintf("#1 assignment agent-bob cancelled issue=%d", n))

	// An issue opened assigned to the agent; one assigned by an agent, or
	// by a reader, starts nothing.
	op, err := alice.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Opened assigned", Assignees: &[]string{"agent-bob"}})
	want(t, "opened assigned", op, err, 201)
	n2 := op.JSON201.Number
	same(t, "opened assigned", h.tasksOf(t)[:1], fmt.Sprintf("#3 assignment agent-bob queued issue=%d", n2))
	other, err := alice.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Another"})
	want(t, "another", other, err, 201)
	n3 := other.JSON201.Number
	if r, _ := agent.AddIssueAssigneesWithResponse(ctx, "acme", "widgets", n3, client.IssueAssigneeLogins{Assignees: []string{"agent-bob"}}); r.StatusCode() == 200 {
		if got := h.tasksOf(t); len(got) != 3 {
			t.Fatalf("an agent assigned itself, and started: %v", got)
		}
	}

	// Mentions: the first agent, not in code; not by a reader or an agent.
	for _, c := range []struct {
		token, body string
	}{
		{fixture.TokenAlice, "See `@agent-bob` in the docs.\n\n```\n@agent-bob\n```"},
		{fixture.TokenAgentBob, "@agent-bob do it yourself"},
	} {
		cm, err := h.as(c.token).CreateIssueCommentWithResponse(ctx, "acme", "widgets", n3, client.IssueCommentBody{Body: c.body})
		want(t, "a comment", cm, err, 201)
	}
	if got := h.tasksOf(t); len(got) != 3 {
		t.Fatalf("a mention in code, or by an agent, started one: %v", got)
	}
	cm, err := dave.CreateIssueCommentWithResponse(ctx, "acme", "widgets", n3, client.IssueCommentBody{Body: "@agent-bob please"})
	if err == nil && cm.StatusCode() == 201 {
		if got := h.tasksOf(t); len(got) != 3 {
			t.Fatalf("a reader's mention started one: %v", got)
		}
	}
	cm, err = alice.CreateIssueCommentWithResponse(ctx, "acme", "widgets", n3, client.IssueCommentBody{Body: "@bob and @agent-bob: fix the null check, please."})
	want(t, "alice mentions", cm, err, 201)
	same(t, "mentioned", h.tasksOf(t)[:1], fmt.Sprintf("#4 mention agent-bob queued issue=%d", n3))
	g, err = alice.GetRepoAgentTaskWithResponse(ctx, "acme", "widgets", 4)
	want(t, "the mention's task", g, err, 200)
	if g.JSON200.Prompt != "@bob and @agent-bob: fix the null check, please." || g.JSON200.RequestedBy != "alice" {
		t.Fatalf("the mention's task: %+v", g.JSON200)
	}

	// Label: none until chosen; then adding it starts the agent, and
	// taking it off cancels.
	if r, _ := bob.SetAgentTaskSettingsWithResponse(ctx, "acme", "widgets", client.AgentTaskSettings{Label: "agent", Agent: "agent-bob"}); r.StatusCode() != 403 {
		t.Fatalf("bob, a writer, chooses the label: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := alice.SetAgentTaskSettingsWithResponse(ctx, "acme", "widgets", client.AgentTaskSettings{Label: "agent", Agent: "alice"}); r.StatusCode() != 400 {
		t.Fatalf("a person as the label's agent: %d %s", r.StatusCode(), r.Body)
	}
	lb, err := alice.CreateLabelWithResponse(ctx, "acme", "widgets", client.CreateLabel{Name: "Agent", Color: "#ededed"})
	want(t, "a label", lb, err, 201)
	add := func(n int64) {
		r, err := bob.AddIssueLabelsWithResponse(ctx, "acme", "widgets", n, client.IssueLabelNames{Labels: []string{"Agent"}})
		want(t, "label it", r, err, 200)
	}
	add(n3)
	if got := h.tasksOf(t); len(got) != 4 {
		t.Fatalf("a label with no settings started one: %v", got)
	}
	st, err := alice.SetAgentTaskSettingsWithResponse(ctx, "acme", "widgets", client.AgentTaskSettings{Label: "agent", Agent: "agent-bob"})
	want(t, "choose the label", st, err, 200)
	gs, err := bob.GetAgentTaskSettingsWithResponse(ctx, "acme", "widgets")
	want(t, "the settings", gs, err, 200)
	if gs.JSON200.Label != "agent" || gs.JSON200.Agent != "agent-bob" {
		t.Fatalf("the settings: %+v", gs.JSON200)
	}
	add(n)
	same(t, "labelled", h.tasksOf(t)[:1], fmt.Sprintf("#5 label agent-bob queued issue=%d", n))
	rm, err := bob.RemoveIssueLabelWithResponse(ctx, "acme", "widgets", n, lb.JSON201.Id)
	want(t, "unlabel", rm, err, 200)
	got := h.tasksOf(t)
	same(t, "unlabelled", got[:2], fmt.Sprintf("#5 label agent-bob cancelled issue=%d", n), fmt.Sprintf("#4 mention agent-bob queued issue=%d", n3))
	if got[3] != fmt.Sprintf("#2 assignment agent-bob queued issue=%d", n) {
		t.Fatalf("unlabelling cancelled the assignment's task: %v", got)
	}
}

// The task's pull request is linked when its agent opens one from its
// branch, and a mention on it follows the task up, on the same branch.
func TestAgentTaskFollowUps(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	alice, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenAgentBob)
	h.tasksOf(t) // the first run starts from now
	iss, err := alice.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Null check", Assignees: &[]string{"agent-bob"}})
	want(t, "an issue", iss, err, 201)
	n := iss.JSON201.Number
	same(t, "assigned", h.tasksOf(t), fmt.Sprintf("#1 assignment agent-bob queued issue=%d", n))

	br, err := agent.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "agent/agent-bob/1", From: "main"})
	want(t, "the task's branch", br, err, 201)
	h.srv.Git.PushAs(fixture.RepoWidgets, "agent/agent-bob/1", "Check for nil", map[string]string{"fix.go": "package fix\n"}, 43)
	pr, err := agent.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Check for nil", Head: "agent/agent-bob/1", Base: "main"})
	want(t, "the agent's pull request", pr, err, 201)
	p := pr.JSON201.Number
	same(t, "linked", h.tasksOf(t), fmt.Sprintf("#1 assignment agent-bob queued issue=%d pull=%d", n, p))
	same(t, "the issue's timeline", h.agentTimeline(t, n), "agent_task_started 1", fmt.Sprintf("agent_task_pull_opened 1 pull=%d", p))

	cm, err := alice.CreateIssueCommentWithResponse(ctx, "acme", "widgets", p, client.IssueCommentBody{Body: "@agent-bob handle the empty case too"})
	want(t, "a review comment", cm, err, 201)
	got := h.tasksOf(t)
	same(t, "followed up", got[:1], fmt.Sprintf("#2 mention agent-bob queued issue=%d parent=1 pull=%d", p, p))
	g, err := alice.GetRepoAgentTaskWithResponse(ctx, "acme", "widgets", 2)
	want(t, "the follow-up", g, err, 200)
	if g.JSON200.Branch != "agent/agent-bob/1" {
		t.Fatalf("the follow-up's branch: %s", g.JSON200.Branch)
	}
}
