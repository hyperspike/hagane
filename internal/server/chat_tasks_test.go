package server_test

import (
	"strings"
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

// TestChatMentionTasks: agents in chat, slice 2 (CH5, 00219). Naming an
// agent in a thread or a channel starts a task in the post request, and
// the message says which; a channel without a default repo gets a notice
// instead, which nobody edits or replies to.
func TestChatMentionTasks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)

	post := func(c *client.ClientWithResponses, conv uuid.UUID, body string) client.ChatMessage {
		t.Helper()
		r, err := c.CreateConversationMessageWithResponse(ctx, conv, nil, client.CreateChatMessage{Body: body})
		want(t, "post "+body, r, err, 201)
		return *r.JSON201
	}
	task := func(n int64) client.AgentTask {
		t.Helper()
		r, err := bob.GetRepoAgentTaskWithResponse(ctx, "acme", "widgets", n)
		want(t, "task", r, err, 200)
		return *r.JSON200
	}

	// In an issue's thread: the task is about the issue, its prompt the
	// message.
	ir, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Slow search"})
	want(t, "issue", ir, err, 201)
	n := ir.JSON201.Number
	im, err := bob.CreateIssueChatMessageWithResponse(ctx, "acme", "widgets", n, nil, client.CreateChatMessage{Body: "@agent-bob can you profile it?"})
	want(t, "mention", im, err, 201)
	m := im.JSON201
	if m.AgentTask == nil || m.AgentTask.Repository != "acme/widgets" {
		t.Fatalf("the message says which task: %+v", m.AgentTask)
	}
	got := task(m.AgentTask.Number)
	if got.Source != client.AgentTaskSourceMention || deref(got.Issue) != n || got.Prompt != "@agent-bob can you profile it?" ||
		deref(got.ConversationId) != m.ConversationId || got.RequestedBy != "bob" {
		t.Errorf("the thread's task: %+v", got)
	}
	thread := m.ConversationId
	// Not another while it's open, nor for an agent's own message.
	if again := post(alice, thread, "@agent-bob and the indexer"); again.AgentTask != nil {
		t.Errorf("a second task while one is open: %+v", again.AgentTask)
	}
	if mine := post(agent, thread, "@agent-bob note to self"); mine.AgentTask != nil {
		t.Errorf("an agent's message started a task")
	}

	// A channel without a default repo: a notice says why.
	ops, err := bob.CreateOrgChannelWithResponse(ctx, "acme", client.CreateChannel{Name: "ops"})
	want(t, "ops", ops, err, 201)
	if x := post(bob, ops.JSON201.Id, "@agent-bob restart the runners"); x.AgentTask != nil {
		t.Errorf("a task without a repo")
	}
	ms, err := bob.ListConversationMessagesWithResponse(ctx, ops.JSON201.Id, nil)
	want(t, "ops messages", ms, err, 200)
	var notice *client.ChatMessage
	for i := range ms.JSON200.Items {
		if deref(ms.JSON200.Items[i].Notice) {
			notice = &ms.JSON200.Items[i]
		}
	}
	if notice == nil || !strings.Contains(notice.Body, "no default repository") || notice.Author.Login != "ghost" {
		t.Fatalf("the notice: %+v", notice)
	}
	if r, _ := bob.CreateConversationMessageWithResponse(ctx, ops.JSON201.Id, nil, client.CreateChatMessage{Body: "ok", ReplyTo: &notice.Id}); r.StatusCode() != 400 {
		t.Errorf("a reply to a notice: %d", r.StatusCode())
	}
	if r, _ := bob.UpdateConversationMessageWithResponse(ctx, ops.JSON201.Id, notice.Id, nil, client.EditChatMessage{Body: "mine now"}); r.StatusCode() != 403 {
		t.Errorf("bob, who manages ops, edits a notice: %d", r.StatusCode())
	}

	// A private channel, once its org says they don't start tasks: a
	// notice, and no task.
	hush, err := bob.CreateOrgChannelWithResponse(ctx, "acme", client.CreateChannel{Name: "hush", Private: ptr(true), Repository: ptr("widgets")})
	want(t, "hush", hush, err, 201)
	oc, err := alice.UpdateOrganizationChatWithResponse(ctx, "acme", client.OrgChatSettings{Enabled: true, PrivateChannelTasks: ptr(false)})
	want(t, "private channel tasks off", oc, err, 200)
	if !oc.JSON200.Enabled || deref(oc.JSON200.PrivateChannelTasks) {
		t.Fatalf("the org's chat: %+v", oc.JSON200)
	}
	if x := post(bob, hush.JSON201.Id, "@agent-bob rotate the keys"); x.AgentTask != nil {
		t.Errorf("a task from a private channel with them off")
	}
	hm, err := bob.ListConversationMessagesWithResponse(ctx, hush.JSON201.Id, nil)
	want(t, "hush messages", hm, err, 200)
	told := false
	for _, x := range hm.JSON200.Items {
		told = told || (deref(x.Notice) && strings.Contains(x.Body, "private channels"))
	}
	if !told {
		t.Errorf("no notice in the private channel")
	}
	oc, err = alice.UpdateOrganizationChatWithResponse(ctx, "acme", client.OrgChatSettings{Enabled: true, PrivateChannelTasks: ptr(true)})
	want(t, "private channel tasks on", oc, err, 200)
	if x := post(bob, hush.JSON201.Id, "@agent-bob rotate the keys, please"); x.AgentTask == nil {
		t.Errorf("no task from a private channel with them on")
	}

	// With one: on its repo, the channel's messages the prompt, in a
	// thread of its own.
	builds, err := bob.CreateOrgChannelWithResponse(ctx, "acme", client.CreateChannel{Name: "builds", Repository: ptr("widgets")})
	want(t, "builds", builds, err, 201)
	post(alice, builds.JSON201.Id, "main has been red since noon")
	bm := post(bob, builds.JSON201.Id, "@agent-bob find out why")
	if bm.AgentTask == nil {
		t.Fatalf("no task from the channel")
	}
	got = task(bm.AgentTask.Number)
	if got.Issue != nil || !strings.Contains(got.Prompt, "alice: main has been red since noon") ||
		!strings.Contains(got.Prompt, "bob: @agent-bob find out why") || deref(got.ConversationId) != got.Id {
		t.Errorf("the channel's task: %+v", got)
	}
}

// TestChatTaskBudgetNotices: agents in chat, slice 3 (CH5, 00220). A task
// held, or ended, for budget says so in its thread, with the budget it
// hit, and whoever may raise that budget is told so.
func TestChatTaskBudgetNotices(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET org_id = (SELECT id FROM orgs WHERE login = 'acme') WHERE id = $1`,
		fixture.AgentBob); err != nil {
		t.Fatal(err)
	}
	budget := func(c *client.ClientWithResponses, conv uuid.UUID) *client.ChatMessage {
		t.Helper()
		r, err := c.ListConversationMessagesWithResponse(ctx, conv, nil)
		want(t, "thread", r, err, 200)
		for i := range r.JSON200.Items {
			if m := r.JSON200.Items[i]; deref(m.Notice) && m.Budget != nil {
				return &m
			}
		}
		return nil
	}

	sb, err := alice.SetAgentBudgetsWithResponse(ctx, "acme", client.SetAgentBudgets{MonthlyCost: 600, MaxRunning: 20})
	want(t, "the org's budget", sb, err, 200)

	// Ended: a usage report over the org's month.
	cr, err := bob.CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "agent-bob", Prompt: ptr("spend")})
	want(t, "a task", cr, err, 201)
	one := cr.JSON201
	cl, err := agent.ClaimRepoAgentTaskWithResponse(ctx, "acme", "widgets", one.Number, client.ClaimAgentTask{})
	want(t, "claim", cl, err, 200)
	u, err := h.as(cl.JSON200.Token).ReportRepoAgentTaskUsageWithResponse(ctx, "acme", "widgets", one.Number,
		client.AgentTaskUsageReport{Model: "m", Cost: ptr(int64(700))})
	want(t, "usage", u, err, 200)
	m := budget(alice, one.Id)
	if m == nil || m.Budget.Outcome != client.ChatBudgetEnded || m.Budget.Scope != client.ChatBudgetOrg || m.Budget.Limit != 600 ||
		m.Budget.Org != "acme" || !m.Budget.CanRaise || !strings.Contains(m.Body, "acme's monthly agent budget ($0.0006)") {
		t.Fatalf("alice, an owner, is told: %+v", m)
	}
	if m := budget(bob, one.Id); m == nil || m.Budget.CanRaise {
		t.Errorf("bob may not raise the org's budget: %+v", m)
	}

	// Held: a task about an issue nobody has chatted on, in its thread.
	iss, err := alice.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Later"})
	want(t, "an issue", iss, err, 201)
	cr, err = bob.CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "agent-bob", Issue: &iss.JSON201.Number})
	want(t, "a task about it", cr, err, 201)
	m = budget(alice, deref(cr.JSON201.ConversationId))
	if m == nil || m.Budget.Outcome != client.ChatBudgetHeld || m.Budget.Scope != client.ChatBudgetOrg ||
		!strings.Contains(m.Body, "is held") {
		t.Fatalf("the held task's notice: %+v", m)
	}
	if m.ViewerCan.Edit || !m.ViewerCan.Delete {
		t.Errorf("alice, who moderates, deletes a notice but never edits it: %+v", m.ViewerCan)
	}
}
