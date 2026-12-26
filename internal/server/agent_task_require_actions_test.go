package server_test

import (
	"context"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/store"
)

// require_actions (00170): where a repo requires Actions, a task no
// workflow takes fails at once (no_workflow) instead of waiting for a
// claim, and the agent can't claim one itself. A PUT without it keeps it.
func TestAgentTaskRequireActions(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	alice, bob, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	git := h.srv.Git
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"bob": 42}
	svc := actions.NewService(&store.Store{Pool: h.srv.DB.App}, actions.Options{URL: h.ts.URL, Now: func() time.Time { return fixture.Now }})
	drain := func() {
		t.Helper()
		if err := h.srv.Pushes(ctx); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.TriggerActions(ctx, svc); err != nil {
			t.Fatal(err)
		}
	}
	drain()
	settings := func(what string, wantReq bool, wantLabel string) {
		t.Helper()
		g, err := bob.GetAgentTaskSettingsWithResponse(ctx, "acme", "widgets")
		want(t, what, g, err, 200)
		if g.JSON200.RequireActions == nil || *g.JSON200.RequireActions != wantReq || g.JSON200.Label != wantLabel {
			t.Fatalf("%s: %s", what, g.Body)
		}
	}
	state := func(n int64, st, reason string) {
		t.Helper()
		g, err := bob.GetRepoAgentTaskWithResponse(ctx, "acme", "widgets", n)
		want(t, "a task", g, err, 200)
		if string(g.JSON200.State) != st || (reason != "" && (g.JSON200.Reason == nil || *g.JSON200.Reason != reason)) {
			t.Fatalf("task %d: %s", n, g.Body)
		}
	}
	task := func(prompt string) int64 {
		t.Helper()
		cr, err := bob.CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "agent-bob", Prompt: ptr(prompt)})
		want(t, "a task", cr, err, 201)
		return cr.JSON201.Number
	}

	// The setting, on its own and beside a label.
	settings("by default", false, "")
	if r, _ := bob.SetAgentTaskSettingsWithResponse(ctx, "acme", "widgets", client.AgentTaskSettings{RequireActions: ptr(true)}); r.StatusCode() != 403 {
		t.Fatalf("a writer sets it: %d", r.StatusCode())
	}
	s, err := alice.SetAgentTaskSettingsWithResponse(ctx, "acme", "widgets", client.AgentTaskSettings{RequireActions: ptr(true)})
	want(t, "the owner requires Actions", s, err, 200)
	settings("required, no label", true, "")
	s, err = alice.SetAgentTaskSettingsWithResponse(ctx, "acme", "widgets", client.AgentTaskSettings{Label: "agent", Agent: "agent-bob"})
	want(t, "a label, require_actions left out", s, err, 200)
	settings("a PUT without it keeps it", true, "agent")

	// No workflow: the task fails at once, and the agent can't claim one.
	one := task("one")
	if c, _ := agent.ClaimRepoAgentTaskWithResponse(ctx, "acme", "widgets", one, client.ClaimRepoAgentTaskJSONRequestBody{}); c.StatusCode() != 409 {
		t.Fatalf("a claim where Actions is required: %d %s", c.StatusCode(), c.Body)
	}
	drain()
	state(one, "failed", "no_workflow")

	// A workflow for another agent takes none of agent-bob's.
	git.PushAs(fixture.RepoWidgets, "main", "other", map[string]string{
		".github/workflows/other.yml": "on:\n  agent_task:\n    agents: [someone-else]\njobs:\n  x:\n    runs-on: agents\n    steps: [{run: echo}]\n",
	}, 42)
	drain()
	two := task("two")
	drain()
	state(two, "failed", "no_workflow")

	// One that takes it runs it, as without the setting.
	git.PushAs(fixture.RepoWidgets, "main", "agents", map[string]string{
		".github/workflows/agent.yml": "on: agent_task\njobs:\n  work:\n    runs-on: agents\n    steps: [{run: echo}]\n",
	}, 42)
	drain()
	three := task("three")
	drain()
	state(three, "running", "")

	var audited int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event = 'agenttask.failed' AND detail->>'reason' = 'no_workflow'`).Scan(&audited); err != nil || audited != 2 {
		t.Fatalf("audited %d %v", audited, err)
	}

	// Turned off, then the label too, the settings go; the agent claims again.
	s, err = alice.SetAgentTaskSettingsWithResponse(ctx, "acme", "widgets", client.AgentTaskSettings{Label: "agent", Agent: "agent-bob", RequireActions: ptr(false)})
	want(t, "off", s, err, 200)
	settings("off, the label kept", false, "agent")
	s, err = alice.SetAgentTaskSettingsWithResponse(ctx, "acme", "widgets", client.AgentTaskSettings{})
	want(t, "the label off too", s, err, 200)
	settings("nothing left", false, "")
	var rows int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM agent_task_settings`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("settings rows %d %v", rows, err)
	}
	four := task("four")
	c, err := agent.ClaimRepoAgentTaskWithResponse(ctx, "acme", "widgets", four, client.ClaimRepoAgentTaskJSONRequestBody{})
	want(t, "a claim once it's off", c, err, 200)
}
