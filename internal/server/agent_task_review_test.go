package server_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// A repo's review agent (00470) gets a task for each pull request opened
// ready for review or marked ready, asked by the maintainer who named it;
// not for drafts, its own pull requests, or one it has a task open for.
func TestAgentTaskReviewTrigger(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	alice, bob, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO agent_task_limits (agent_id, max_running, updated_at) VALUES ($1, 100, now())`,
		fixture.AgentBob); err != nil {
		t.Fatal(err)
	}
	h.tasksOf(t) // the worker starts from now

	pull := func(as *client.ClientWithResponses, branch string, draft bool) int64 {
		t.Helper()
		br, err := as.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: branch, From: "main"})
		want(t, "a branch", br, err, 201)
		h.srv.Git.PushAs(fixture.RepoWidgets, branch, "Change "+branch, map[string]string{branch + ".go": "package x\n"}, 43)
		pr, err := as.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Change " + branch, Head: branch, Base: "main", Draft: &draft})
		want(t, "a pull request", pr, err, 201)
		return pr.JSON201.Number
	}

	// No review agent: a pull request starts nothing.
	p0 := pull(bob, "before", false)
	same(t, "no review agent", h.tasksOf(t))

	// Only maintainers name it, and only an agent.
	ra := "agent-bob"
	if r, _ := bob.SetAgentTaskSettingsWithResponse(ctx, "acme", "widgets", client.AgentTaskSettings{ReviewAgent: &ra}); r.StatusCode() != 403 {
		t.Fatalf("a writer names the review agent: %d %s", r.StatusCode(), r.Body)
	}
	person := "bob"
	if r, _ := alice.SetAgentTaskSettingsWithResponse(ctx, "acme", "widgets", client.AgentTaskSettings{ReviewAgent: &person}); r.StatusCode() != 400 {
		t.Fatalf("a person as the review agent: %d %s", r.StatusCode(), r.Body)
	}
	st, err := alice.SetAgentTaskSettingsWithResponse(ctx, "acme", "widgets", client.AgentTaskSettings{ReviewAgent: &ra})
	want(t, "name the review agent", st, err, 200)
	if st.JSON200.ReviewAgent == nil || *st.JSON200.ReviewAgent != "agent-bob" || st.JSON200.Label != "" {
		t.Fatalf("the settings: %+v", st.JSON200)
	}
	// A PUT without it keeps it.
	keep, err := alice.SetAgentTaskSettingsWithResponse(ctx, "acme", "widgets", client.AgentTaskSettings{Label: "agent", Agent: "agent-bob"})
	want(t, "the label alone", keep, err, 200)
	if keep.JSON200.ReviewAgent == nil || *keep.JSON200.ReviewAgent != "agent-bob" {
		t.Fatalf("the review agent wasn't kept: %+v", keep.JSON200)
	}

	// A ready pull request gets a task; a draft waits until it's ready.
	p1 := pull(bob, "fix-a", false)
	same(t, "opened ready", h.tasksOf(t), fmt.Sprintf("#1 review agent-bob queued issue=%d", p1))
	g, err := alice.GetRepoAgentTaskWithResponse(ctx, "acme", "widgets", 1)
	want(t, "the review task", g, err, 200)
	if g.JSON200.RequestedBy != "alice" || g.JSON200.Prompt != fmt.Sprintf("Review pull request #%d.\n\nChange fix-a", p1) || g.JSON200.Base != "main" {
		t.Fatalf("the review task: %+v", g.JSON200)
	}
	p2 := pull(bob, "fix-b", true)
	if got := h.tasksOf(t); len(got) != 1 {
		t.Fatalf("a draft started a review: %v", got)
	}
	ready := false
	up, err := bob.UpdatePullWithResponse(ctx, "acme", "widgets", p2, client.UpdatePull{Draft: &ready})
	want(t, "mark it ready", up, err, 200)
	same(t, "marked ready", h.tasksOf(t)[:1], fmt.Sprintf("#2 review agent-bob queued issue=%d", p2))

	// Draft and ready again while its task is open: no second task.
	draft := true
	up, err = bob.UpdatePullWithResponse(ctx, "acme", "widgets", p2, client.UpdatePull{Draft: &draft})
	want(t, "back to draft", up, err, 200)
	up, err = bob.UpdatePullWithResponse(ctx, "acme", "widgets", p2, client.UpdatePull{Draft: &ready})
	want(t, "ready again", up, err, 200)
	if got := h.tasksOf(t); len(got) != 2 {
		t.Fatalf("a second review while one is open: %v", got)
	}

	// The review agent's own pull request isn't its to review.
	pull(agent, "agent/agent-bob/own", false)
	if got := h.tasksOf(t); len(got) != 2 {
		t.Fatalf("the agent reviews itself: %v", got)
	}

	// Turned off: nothing more, and the label stays.
	none := ""
	off, err := alice.SetAgentTaskSettingsWithResponse(ctx, "acme", "widgets", client.AgentTaskSettings{Label: "agent", Agent: "agent-bob", ReviewAgent: &none})
	want(t, "turn it off", off, err, 200)
	if *off.JSON200.ReviewAgent != "" || off.JSON200.Label != "agent" {
		t.Fatalf("turned off: %+v", off.JSON200)
	}
	pull(bob, "fix-c", false)
	if got := h.tasksOf(t); len(got) != 2 {
		t.Fatalf("a review after it was turned off: %v", got)
	}
	_ = p0
}
