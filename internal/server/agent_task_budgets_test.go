package server_test

import (
	"context"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// Concurrency holds a task until another ends; a monthly budget holds new
// ones, and a report that goes over it ends the task; raising it lets
// held ones go. An agent's own cap is its tasks' default.
func TestAgentTaskBudgets(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	alice, bob, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	state := func(n int64) (string, string) {
		t.Helper()
		g, err := alice.GetRepoAgentTaskWithResponse(ctx, "acme", "widgets", n)
		want(t, "a task", g, err, 200)
		r := ""
		if g.JSON200.Reason != nil {
			r = *g.JSON200.Reason
		}
		return string(g.JSON200.State), r
	}
	create := func(prompt string) int64 {
		t.Helper()
		r, err := bob.CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "agent-bob", Prompt: ptr(prompt)})
		want(t, "a task", r, err, 201)
		return r.JSON201.Number
	}
	claim := func(n int64) *client.ClientWithResponses {
		t.Helper()
		c, err := agent.ClaimRepoAgentTaskWithResponse(ctx, "acme", "widgets", n, client.ClaimAgentTask{})
		want(t, "claim", c, err, 200)
		return h.as(c.JSON200.Token)
	}
	report := func(tok *client.ClientWithResponses, n, cost int64) client.AgentTask {
		t.Helper()
		u, err := tok.ReportRepoAgentTaskUsageWithResponse(ctx, "acme", "widgets", n, client.AgentTaskUsageReport{Model: "m", Cost: ptr(cost)})
		want(t, "usage", u, err, 200)
		return *u.JSON200
	}

	// The fixture's agent is acme's, as agents made through the API are.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET org_id = (SELECT id FROM orgs WHERE login = 'acme') WHERE id = $1`,
		fixture.AgentBob); err != nil {
		t.Fatal(err)
	}
	// The agent's own limits: one at a time, and $0.005 a task.
	up, err := alice.UpdateAgentWithResponse(ctx, "acme", "agent-bob", client.UpdateAgent{TaskBudget: &client.SetAgentTaskBudget{
		MaxRunning: ptr(1), MaxCost: ptr(int64(5000))}})
	want(t, "the agent's limits", up, err, 200)
	if b := up.JSON200.TaskBudget; b.MaxRunning != 1 || b.MaxCost != 5000 || b.MonthlyCost != 0 {
		t.Fatalf("the agent's budget: %+v", b)
	}
	one := create("one")
	two := create("two")
	if s, _ := state(one); s != "queued" {
		t.Fatalf("the first: %s", s)
	}
	if s, r := state(two); s != "held" || r != "concurrency" {
		t.Fatalf("the second, over the agent's one at a time: %s %s", s, r)
	}
	g, _ := alice.GetRepoAgentTaskWithResponse(ctx, "acme", "widgets", one)
	if g.JSON200.MaxCost == nil || *g.JSON200.MaxCost != 5000 {
		t.Fatalf("the agent's cap as the task's: %v", g.JSON200.MaxCost)
	}
	if c, _ := agent.ClaimRepoAgentTaskWithResponse(ctx, "acme", "widgets", two, client.ClaimAgentTask{}); c.StatusCode() != 409 {
		t.Fatalf("a held task claimed: %d", c.StatusCode())
	}
	cn, err := bob.CancelRepoAgentTaskWithResponse(ctx, "acme", "widgets", one)
	want(t, "cancel the first", cn, err, 200)
	if s, _ := state(two); s != "queued" {
		t.Fatalf("the second, the first ended: %s", s)
	}

	// The org's monthly budget: a report over it ends the task.
	if r, _ := bob.SetAgentBudgetsWithResponse(ctx, "acme", client.SetAgentBudgets{MonthlyCost: 600, MaxRunning: 20}); r.StatusCode() != 403 {
		t.Fatalf("bob sets the org's budget: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := bob.GetAgentBudgetsWithResponse(ctx, "acme"); r.StatusCode() != 403 {
		t.Fatalf("bob reads the org's budget: %d", r.StatusCode())
	}
	sb, err := alice.SetAgentBudgetsWithResponse(ctx, "acme", client.SetAgentBudgets{MonthlyCost: 600, MaxRunning: 20})
	want(t, "the org's budget", sb, err, 200)
	tok := claim(two)
	if x := report(tok, two, 400); x.State != "running" {
		t.Fatalf("under budget: %s", x.State)
	}
	if x := report(tok, two, 300); x.State != "failed" || x.Reason == nil || *x.Reason != "budget" {
		t.Fatalf("over the org's month: %s %v", x.State, x.Reason)
	}
	if u, _ := tok.ReportRepoAgentTaskUsageWithResponse(ctx, "acme", "widgets", two, client.AgentTaskUsageReport{Model: "m", Cost: ptr(int64(1))}); u.StatusCode() != 401 {
		t.Fatalf("the ended task's token: %d", u.StatusCode())
	}
	gb, err := alice.GetAgentBudgetsWithResponse(ctx, "acme")
	want(t, "the budgets", gb, err, 200)
	if gb.JSON200.Spent != 700 || gb.JSON200.MonthlyCost != 600 || gb.JSON200.MaxRunning != 20 {
		t.Fatalf("the budgets: %+v", gb.JSON200)
	}

	// The month spent, a new task is held; raising the budget lets it go.
	iss, err := alice.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Later"})
	want(t, "an issue", iss, err, 201)
	cr, err := bob.CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "agent-bob", Issue: &iss.JSON201.Number})
	want(t, "a task about it", cr, err, 201)
	three := cr.JSON201.Number
	if s, r := state(three); s != "held" || r != "budget" {
		t.Fatalf("over the month: %s %s", s, r)
	}
	sb, err = alice.SetAgentBudgetsWithResponse(ctx, "acme", client.SetAgentBudgets{MonthlyCost: 0, MaxRunning: 20})
	want(t, "no monthly budget", sb, err, 200)
	if s, _ := state(three); s != "queued" {
		t.Fatalf("the budget raised: %s", s)
	}
	same(t, "its issue's timeline", h.agentTimeline(t, iss.JSON201.Number), "agent_task_held 3", "agent_task_started 3")

	us, err := alice.GetAgentUsageWithResponse(ctx, "acme", nil)
	want(t, "the month's usage", us, err, 200)
	if us.JSON200.Cost != 700 || len(us.JSON200.Items) != 1 || us.JSON200.Items[0].Agent != "agent-bob" || us.JSON200.Items[0].Tasks != 3 {
		t.Fatalf("the usage: %s", us.Body)
	}
	if r, _ := alice.GetAgentUsageWithResponse(ctx, "acme", &client.GetAgentUsageParams{Month: ptr("2001-01")}); r.StatusCode() != 200 || len(r.JSON200.Items) != 0 {
		t.Fatalf("another month: %d %s", r.StatusCode(), r.Body)
	}
	var held, ended int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FILTER (WHERE detail->>'outcome' = 'held'),
		count(*) FILTER (WHERE detail->>'outcome' = 'ended' AND detail->>'budget' = 'org')
		FROM audit_log WHERE event = 'agenttask.budget'`).Scan(&held, &ended); err != nil || held != 2 || ended != 1 {
		t.Fatalf("audited: %d held, %d ended, %v", held, ended, err)
	}
}
