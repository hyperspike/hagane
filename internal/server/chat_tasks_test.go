package server_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestChatTaskThreads: agents in chat, slice 1 (CH5, 00215). Every agent
// task has a thread: its issue's, or one of its own (kind task) read by
// who reads the task. A task's token reads and writes only its task's
// thread, and is told which messages came from someone who could have
// started the task; nobody else is told.
func TestChatTaskThreads(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenAgentBob)

	post := func(c *client.ClientWithResponses, conv uuid.UUID, body string, status int) {
		t.Helper()
		r, err := c.CreateConversationMessageWithResponse(ctx, conv, nil, client.CreateChatMessage{Body: body})
		want(t, "post "+body, r, err, status)
	}
	// steers is each message's body and what the caller is told of it:
	// "y", "n", or "-" when it isn't told.
	steers := func(c *client.ClientWithResponses, conv uuid.UUID) map[string]string {
		t.Helper()
		r, err := c.ListConversationMessagesWithResponse(ctx, conv, nil)
		want(t, "read", r, err, 200)
		out := map[string]string{}
		for _, m := range r.JSON200.Items {
			switch {
			case m.Steers == nil:
				out[m.Body] = "-"
			case *m.Steers:
				out[m.Body] = "y"
			default:
				out[m.Body] = "n"
			}
		}
		return out
	}
	claim := func(n int64) *client.ClientWithResponses {
		t.Helper()
		r, err := agent.ClaimRepoAgentTaskWithResponse(ctx, "acme", "widgets", n, client.ClaimAgentTask{})
		want(t, "claim", r, err, 200)
		return h.as(r.JSON200.Token)
	}

	// A task without an issue has a thread of its own.
	cr, err := bob.CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "agent-bob", Prompt: ptr("tidy the docs")})
	want(t, "task", cr, err, 201)
	task := cr.JSON201
	if deref(task.ConversationId) != task.Id {
		t.Fatalf("its thread is its own: %v, task %v", task.ConversationId, task.Id)
	}
	g, err := bob.GetConversationWithResponse(ctx, task.Id)
	want(t, "the task's thread", g, err, 200)
	if g.JSON200.Kind != client.ConversationKindTask || deref(g.JSON200.AgentTaskNumber) != task.Number || !g.JSON200.ViewerCan.Write {
		t.Errorf("the task's thread: %+v", g.JSON200)
	}
	if r, _ := dave.GetConversationWithResponse(ctx, task.Id); r.StatusCode() != 404 {
		t.Errorf("dave doesn't read widgets' tasks: %d", r.StatusCode())
	}
	post(bob, task.Id, "start with the README", 201)

	// The task's token reads and writes there, and is told whose messages
	// steer it.
	tok := claim(task.Number)
	post(tok, task.Id, "on it", 201)
	post(alice, task.Id, "and the changelog", 201)
	got := steers(tok, task.Id)
	if got["start with the README"] != "y" || got["and the changelog"] != "y" || got["on it"] != "n" {
		t.Errorf("the task's token is told: %v", got)
	}
	if got := steers(bob, task.Id); got["start with the README"] != "-" {
		t.Errorf("bob isn't told: %v", got)
	}

	// And nothing else: not a channel, nor another thread its agent reads.
	ch, err := bob.CreateOrgChannelWithResponse(ctx, "acme", client.CreateChannel{Name: "general"})
	want(t, "channel", ch, err, 201)
	if r, _ := tok.ListConversationMessagesWithResponse(ctx, ch.JSON201.Id, nil); r.StatusCode() == 200 {
		t.Errorf("the task's token reads a channel")
	}
	ir, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Flaky build"})
	want(t, "issue", ir, err, 201)
	n := ir.JSON201.Number
	im, err := bob.CreateIssueChatMessageWithResponse(ctx, "acme", "widgets", n, nil, client.CreateChatMessage{Body: "seen on main"})
	want(t, "issue thread", im, err, 201)
	thread := im.JSON201.ConversationId
	if r, _ := tok.ListConversationMessagesWithResponse(ctx, thread, nil); r.StatusCode() == 200 {
		t.Errorf("the task's token reads another thread")
	}
	if r, _ := tok.CreateIssueChatMessageWithResponse(ctx, "acme", "widgets", n, nil, client.CreateChatMessage{Body: "x"}); r.StatusCode() == 201 {
		t.Errorf("the task's token writes another thread")
	}
	if r, _ := agent.ListConversationMessagesWithResponse(ctx, thread, nil); r.StatusCode() != 200 {
		t.Errorf("the agent's own token still reads it: %d", r.StatusCode())
	}

	// A task about an issue talks in the issue's thread.
	cr, err = bob.CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "agent-bob", Issue: ptr(n)})
	want(t, "issue task", cr, err, 201)
	if deref(cr.JSON201.ConversationId) != thread {
		t.Fatalf("its thread is its issue's: %v, issue %v", cr.JSON201.ConversationId, thread)
	}
	tok2 := claim(cr.JSON201.Number)
	post(tok2, thread, "looking", 201)
	if got := steers(tok2, thread); got["seen on main"] != "y" || got["looking"] != "n" {
		t.Errorf("the issue task's token is told: %v", got)
	}
	if r, _ := tok2.ListConversationMessagesWithResponse(ctx, task.Id, nil); r.StatusCode() == 200 {
		t.Errorf("one task's token reads another task's thread")
	}
}
