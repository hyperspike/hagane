package server_test

import (
	"context"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// An agent task, T1 (00152): a person asks an agent; the agent claims it
// with its own token and gets the task's; it reports usage and ends it
// with that token. Who sees the cost, who cancels, and the task's cap.
func TestAgentTasks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	bob, dave, agent := h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenAgentBob)
	alice := h.ui(fixture.SessionAlice)

	iss, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Flaky test"})
	want(t, "the issue", iss, err, 201)

	// Only people ask, and only for an agent that may push here.
	r, err := agent.CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "agent-bob", Prompt: ptr("x")})
	if err != nil || r.StatusCode() != 403 {
		t.Fatalf("an agent asks: %v %d %s", err, r.StatusCode(), r.Body)
	}
	if r, _ := bob.CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "nobody", Prompt: ptr("x")}); r.StatusCode() != 400 {
		t.Fatalf("no such agent: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := bob.CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "agent-bob"}); r.StatusCode() != 400 {
		t.Fatalf("nothing to do: %d", r.StatusCode())
	}
	if r, _ := bob.CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "agent-bob", Issue: ptr(int64(99))}); r.StatusCode() != 400 {
		t.Fatalf("no such issue: %d", r.StatusCode())
	}
	if r, _ := bob.CreateRepoAgentTaskWithResponse(ctx, "acme", "site", client.CreateAgentTask{Agent: "agent-bob", Prompt: ptr("x")}); r.StatusCode() == 201 {
		t.Fatal("bob asks in a repo he can't write")
	}
	cr, err := bob.CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "agent-bob",
		Issue: &iss.JSON201.Number, Prompt: ptr("Make it pass reliably."), MaxCost: ptr(int64(1_000_000))})
	if err != nil || cr.StatusCode() != 201 {
		t.Fatalf("bob asks agent-bob: %v %d %s", err, cr.StatusCode(), cr.Body)
	}
	task := cr.JSON201
	if task.Number != 1 || task.Branch != "agent/agent-bob/1" || task.State != "queued" || task.Base != "main" ||
		task.RequestedBy != "bob" || task.Issue == nil || *task.Issue != iss.JSON201.Number || task.MaxCost == nil || *task.MaxCost != 1_000_000 {
		t.Fatalf("the task: %s", cr.Body)
	}

	// dave reads the repo? No: he has no role on widgets. alice, its owner, sees the cost.
	if g, _ := dave.GetRepoAgentTaskWithResponse(ctx, "acme", "widgets", 1); g.StatusCode() == 200 {
		t.Fatal("dave sees the task")
	}
	if g, _ := alice.GetRepoAgentTaskWithResponse(ctx, "acme", "widgets", 1); g.StatusCode() != 200 || g.JSON200.MaxCost == nil {
		t.Fatalf("alice: %d %s", g.StatusCode(), g.Body)
	}

	// Its agent claims it; nobody else does, and only once.
	if c, _ := bob.ClaimRepoAgentTaskWithResponse(ctx, "acme", "widgets", 1, client.ClaimAgentTask{}); c.StatusCode() != 403 {
		t.Fatalf("bob claims: %d %s", c.StatusCode(), c.Body)
	}
	cl, err := agent.ClaimRepoAgentTaskWithResponse(ctx, "acme", "widgets", 1, client.ClaimAgentTask{})
	want(t, "agent-bob claims", cl, err, 200)
	if cl.JSON200.Task.State != "running" || cl.JSON200.Token == "" {
		t.Fatalf("claimed: %s", cl.Body)
	}
	if c, _ := agent.ClaimRepoAgentTaskWithResponse(ctx, "acme", "widgets", 1, client.ClaimAgentTask{}); c.StatusCode() != 409 {
		t.Fatalf("a second claim: %d", c.StatusCode())
	}
	taskTok := h.as(cl.JSON200.Token)

	// Usage and the end take the task's token, not the agent's own.
	rep := client.AgentTaskUsageReport{Model: "claude-opus-5-5", InputTokens: ptr(int64(1000)), OutputTokens: ptr(int64(200)), Cost: ptr(int64(400_000))}
	if u, _ := agent.ReportRepoAgentTaskUsageWithResponse(ctx, "acme", "widgets", 1, rep); u.StatusCode() != 403 {
		t.Fatalf("usage with the agent's own token: %d", u.StatusCode())
	}
	u, err := taskTok.ReportRepoAgentTaskUsageWithResponse(ctx, "acme", "widgets", 1, rep)
	want(t, "usage", u, err, 200)
	u, err = taskTok.ReportRepoAgentTaskUsageWithResponse(ctx, "acme", "widgets", 1, rep)
	want(t, "more usage", u, err, 200)
	if u.JSON200.Cost == nil || *u.JSON200.Cost != 800_000 || u.JSON200.Usage == nil || len(*u.JSON200.Usage) != 1 ||
		(*u.JSON200.Usage)[0].InputTokens != 2000 || u.JSON200.State != "running" {
		t.Fatalf("summed: %s", u.Body)
	}
	var run string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT run FROM audit_log WHERE event = 'agenttask.usage' ORDER BY seq DESC LIMIT 1`).Scan(&run); err != nil || run != "task:"+task.Id.String() {
		t.Fatalf("the usage's audit run: %q %v", run, err)
	}
	// Past its cap, it ends and its token stops working.
	u, err = taskTok.ReportRepoAgentTaskUsageWithResponse(ctx, "acme", "widgets", 1, rep)
	want(t, "over the cap", u, err, 200)
	if u.JSON200.State != "failed" || u.JSON200.Reason == nil || *u.JSON200.Reason != "budget" {
		t.Fatalf("over the cap: %s", u.Body)
	}
	if g, _ := taskTok.GetRepoAgentTaskWithResponse(ctx, "acme", "widgets", 1); g.StatusCode() != 401 {
		t.Fatalf("the task's token after its end: %d", g.StatusCode())
	}

	// A second task: completed by the agent; a third, cancelled by bob.
	cr, _ = bob.CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "agent-bob", Prompt: ptr("Tidy the README.")})
	if cr.StatusCode() != 201 || cr.JSON201.Number != 2 || cr.JSON201.Issue != nil {
		t.Fatalf("task 2: %s", cr.Body)
	}
	cl, _ = agent.ClaimRepoAgentTaskWithResponse(ctx, "acme", "widgets", 2, client.ClaimAgentTask{ExpiresIn: ptr(600)})
	done, err := h.as(cl.JSON200.Token).CompleteRepoAgentTaskWithResponse(ctx, "acme", "widgets", 2, client.CompleteAgentTask{Success: true, Summary: ptr("Done.")})
	want(t, "complete", done, err, 200)
	if done.JSON200.State != "succeeded" || *done.JSON200.Reason != "Done." {
		t.Fatalf("completed: %s", done.Body)
	}
	cr, _ = bob.CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "agent-bob", Prompt: ptr("x")})
	if c, _ := alice.CancelRepoAgentTaskWithResponse(ctx, "acme", "widgets", 3); c.StatusCode() != 200 {
		t.Fatalf("alice, a repo admin, cancels: %d %s", c.StatusCode(), c.Body)
	}
	if c, _ := bob.CancelRepoAgentTaskWithResponse(ctx, "acme", "widgets", 3); c.StatusCode() != 409 {
		t.Fatalf("cancelling an ended task: %d", c.StatusCode())
	}

	l, err := bob.ListRepoAgentTasksWithResponse(ctx, "acme", "widgets", &client.ListRepoAgentTasksParams{State: ptr(client.ListRepoAgentTasksParamsState("succeeded"))})
	want(t, "list", l, err, 200)
	if len(l.JSON200.Items) != 1 || l.JSON200.Items[0].Number != 2 {
		t.Fatalf("succeeded: %s", l.Body)
	}
	var audited int
	for _, a := range h.srv.Audit(t) {
		switch a.Event {
		case "agenttask.created", "agenttask.claimed", "agenttask.completed", "agenttask.cancelled":
			audited++
		}
	}
	if audited != 3+2+1+1 {
		t.Errorf("audited %d", audited)
	}
}

// Only agent <login> writes its task's agent/<login>/<n>: not its human,
// nor another. A branch named so that no task has is anyone's.
func TestAgentTaskBranches(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	if r, _ := h.as(fixture.TokenBob).CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "agent/agent-bob/9", From: "main"}); r.StatusCode() == 403 {
		t.Fatalf("a branch no task has: %s", r.Body)
	}
	if cr, err := h.as(fixture.TokenBob).CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "agent-bob", Prompt: ptr("x")}); err != nil || cr.StatusCode() != 201 {
		t.Fatalf("a task: %v %s", err, cr.Body)
	}
	if cr, err := h.as(fixture.TokenBob).CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "agent-bob", Prompt: ptr("y")}); err != nil || cr.StatusCode() != 201 {
		t.Fatalf("a second task: %v %s", err, cr.Body)
	}
	r, err := h.as(fixture.TokenBob).CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "agent/agent-bob/1", From: "main"})
	if err != nil || r.StatusCode() != 403 || code(t, r.Body) != "ruleset_violation" {
		t.Fatalf("bob writes agent-bob's branch: %v %d %s", err, r.StatusCode(), r.Body)
	}
	// alice, the org's owner and a repo admin, can't either.
	r, _ = h.as(fixture.TokenAlice).CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "agent/agent-bob/2", From: "main"})
	if r.StatusCode() != 403 || code(t, r.Body) != "ruleset_violation" {
		t.Fatalf("alice writes agent-bob's: %d %s", r.StatusCode(), r.Body)
	}
	r, _ = h.as(fixture.TokenAgentBob).CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "agent/agent-bob/1", From: "main"})
	if r.StatusCode() == 403 && code(t, r.Body) == "ruleset_violation" {
		t.Fatalf("agent-bob's own: %s", r.Body)
	}
}

// A task about a confidential issue is only for those who see the issue:
// dave, who reads the repo, doesn't; bob, who writes it, does.
func TestAgentTasksConfidential(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	bob, dave, alice := h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.ui(fixture.SessionAlice)
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO repo_grants (repo_id, principal_id, role_id)
		SELECT $1, $2, r.id FROM roles r WHERE r.enterprise_id IS NULL AND r.level = 'repo' AND r.name = 'read'`,
		fixture.RepoWidgets, fixture.Dave); err != nil {
		t.Fatal(err)
	}
	iss, err := alice.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Embargoed", Confidential: ptr(true)})
	want(t, "a confidential issue", iss, err, 201)
	cr, err := bob.CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "agent-bob", Issue: &iss.JSON201.Number})
	want(t, "bob, who sees it, asks about it", cr, err, 201)
	pub, err := bob.CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "agent-bob", Prompt: ptr("Tidy up.")})
	want(t, "a task about no issue", pub, err, 201)
	if g, _ := dave.GetRepoAgentTaskWithResponse(ctx, "acme", "widgets", cr.JSON201.Number); g.StatusCode() != 404 {
		t.Fatalf("dave sees the confidential issue's task: %d %s", g.StatusCode(), g.Body)
	}
	if l, _ := dave.ListRepoAgentTasksWithResponse(ctx, "acme", "widgets", &client.ListRepoAgentTasksParams{}); l.StatusCode() != 200 ||
		len(l.JSON200.Items) != 1 || l.JSON200.Items[0].Number != pub.JSON201.Number {
		t.Fatalf("dave's list: %d %s", l.StatusCode(), l.Body)
	}
	if g, _ := bob.GetRepoAgentTaskWithResponse(ctx, "acme", "widgets", cr.JSON201.Number); g.StatusCode() != 200 {
		t.Fatalf("bob: %d", g.StatusCode())
	}
}
