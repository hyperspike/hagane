package server_test

import (
	"bufio"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// Chat, CH1 (00169): an issue's thread. Who reads it is who reads the
// issue; who writes is who comments; edits are kept and shown; deleting is
// the author's or a triager's; reactions; read markers; copying to a
// comment; the org's switch; your settings.
func TestChatThreads(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	bob, agent, dave := h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob), h.as(fixture.TokenDave)
	alice := h.ui(fixture.SessionAlice)
	tok, err := h.ui(fixture.SessionBob).CreateUserTokenWithResponse(ctx, client.CreateUserToken{Name: "reader", Scopes: &[]string{"issues:read"}})
	want(t, "a token that only reads issues", tok, err, 201)
	reader := h.as(tok.JSON201.Token)

	iss, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Release plan"})
	want(t, "the issue", iss, err, 201)
	n := iss.JSON201.Number

	// A thread exists with its issue: empty, its id the issue's.
	th, err := bob.GetIssueChatWithResponse(ctx, "acme", "widgets", n)
	want(t, "the thread", th, err, 200)
	if !th.JSON200.Enabled || th.JSON200.LastPos != 0 || th.JSON200.ConversationId != iss.JSON201.Id || !th.JSON200.ViewerCan.Write {
		t.Fatalf("the empty thread: %s", th.Body)
	}
	if r, _ := dave.GetIssueChatWithResponse(ctx, "acme", "widgets", n); r.StatusCode() != 404 {
		t.Fatalf("dave sees widgets' thread: %d", r.StatusCode())
	}

	// Writing is commenting's permission: the read-only token can't.
	if r, _ := reader.CreateIssueChatMessageWithResponse(ctx, "acme", "widgets", n, nil, client.CreateChatMessage{Body: "hi"}); r.StatusCode() == 201 {
		t.Fatal("a read-only token writes")
	}
	if r, _ := bob.CreateIssueChatMessageWithResponse(ctx, "acme", "widgets", n, nil, client.CreateChatMessage{Body: "  "}); r.StatusCode() != 400 {
		t.Fatalf("a blank message: %d", r.StatusCode())
	}
	m1, err := bob.CreateIssueChatMessageWithResponse(ctx, "acme", "widgets", n, nil, client.CreateChatMessage{Body: "Ship on **Friday**?"})
	want(t, "bob writes", m1, err, 201)
	if m1.JSON201.Pos != 1 || m1.JSON201.Author.Login != "bob" || !m1.JSON201.ViewerCan.Edit {
		t.Fatalf("the first message: %s", m1.Body)
	}
	m2, err := agent.CreateIssueChatMessageWithResponse(ctx, "acme", "widgets", n, &client.CreateIssueChatMessageParams{Render: ptr(client.CreateIssueChatMessageParamsRenderRenderHTML)},
		client.CreateChatMessage{Body: "Friday works; CI is green.", ReplyTo: &m1.JSON201.Id})
	want(t, "agent-bob answers", m2, err, 201)
	if m2.JSON201.Pos != 2 || m2.JSON201.ReplyTo == nil || m2.JSON201.ReplyTo.Pos != 1 || m2.JSON201.BodyHtml == nil ||
		m2.JSON201.OnBehalfOf == nil || m2.JSON201.OnBehalfOf.Login != "bob" {
		t.Fatalf("the answer: %s", m2.Body)
	}
	// Writing reads up to what you wrote; bob hasn't read agent-bob's.
	th, _ = bob.GetIssueChatWithResponse(ctx, "acme", "widgets", n)
	if th.JSON200.LastPos != 2 || th.JSON200.ReadPos != 1 || th.JSON200.Unread != 1 {
		t.Fatalf("bob's marker: %s", th.Body)
	}
	if r, _ := bob.CreateIssueChatMessageWithResponse(ctx, "acme", "widgets", n, nil, client.CreateChatMessage{Body: "x", ReplyTo: &iss.JSON201.Id}); r.StatusCode() != 400 {
		t.Fatalf("a reply to no message: %d %s", r.StatusCode(), r.Body)
	}

	// Reading: newest first by page, oldest first within it.
	ls, err := reader.ListIssueChatMessagesWithResponse(ctx, "acme", "widgets", n, &client.ListIssueChatMessagesParams{Limit: ptr(client.LimitParam(1))})
	want(t, "the newest", ls, err, 200)
	if len(ls.JSON200.Items) != 1 || ls.JSON200.Items[0].Pos != 2 || ls.JSON200.More == nil || !*ls.JSON200.More || ls.JSON200.Items[0].ViewerCan.Edit {
		t.Fatalf("the newest page: %s", ls.Body)
	}
	ls, _ = reader.ListIssueChatMessagesWithResponse(ctx, "acme", "widgets", n, &client.ListIssueChatMessagesParams{Before: ptr(int64(2))})
	if len(ls.JSON200.Items) != 1 || ls.JSON200.Items[0].Pos != 1 {
		t.Fatalf("before 2: %s", ls.Body)
	}
	ls, _ = reader.ListIssueChatMessagesWithResponse(ctx, "acme", "widgets", n, &client.ListIssueChatMessagesParams{After: ptr(int64(0))})
	if len(ls.JSON200.Items) != 2 || ls.JSON200.Items[0].Pos != 1 {
		t.Fatalf("after 0: %s", ls.Body)
	}

	// Edits: only the author's, and what it said stays readable.
	if r, _ := agent.UpdateIssueChatMessageWithResponse(ctx, "acme", "widgets", n, m1.JSON201.Id, nil, client.EditChatMessage{Body: "no"}); r.StatusCode() != 403 {
		t.Fatalf("agent-bob edits bob's: %d", r.StatusCode())
	}
	ed, err := bob.UpdateIssueChatMessageWithResponse(ctx, "acme", "widgets", n, m1.JSON201.Id, nil, client.EditChatMessage{Body: "Ship on Thursday?"})
	want(t, "bob edits", ed, err, 200)
	if ed.JSON200.Body != "Ship on Thursday?" || ed.JSON200.Edits != 1 || ed.JSON200.EditedAt == nil {
		t.Fatalf("edited: %s", ed.Body)
	}
	es, err := reader.ListIssueChatMessageEditsWithResponse(ctx, "acme", "widgets", n, m1.JSON201.Id)
	want(t, "the edits", es, err, 200)
	if len(es.JSON200.Items) != 1 || es.JSON200.Items[0].Body != "Ship on **Friday**?" {
		t.Fatalf("the history: %s", es.Body)
	}

	// Reactions.
	rx, err := reader.AddIssueChatReactionWithResponse(ctx, "acme", "widgets", n, m2.JSON201.Id, client.CreateReaction{Content: "rocket"})
	if err != nil || rx.StatusCode() == 200 {
		t.Fatalf("a read-only token reacts: %v %d", err, rx.StatusCode())
	}
	rx, err = bob.AddIssueChatReactionWithResponse(ctx, "acme", "widgets", n, m2.JSON201.Id, client.CreateReaction{Content: "rocket"})
	want(t, "bob reacts", rx, err, 200)
	if rx.JSON200.Counts["rocket"] != 1 || len(rx.JSON200.Viewer) != 1 {
		t.Fatalf("reactions: %s", rx.Body)
	}
	rr, err := bob.RemoveIssueChatReactionWithResponse(ctx, "acme", "widgets", n, m2.JSON201.Id, "rocket")
	want(t, "bob takes it back", rr, err, 200)
	if len(rr.JSON200.Counts) != 0 {
		t.Fatalf("after: %s", rr.Body)
	}

	// The read marker moves forward only, and never past the end.
	mk, err := bob.MarkIssueChatReadWithResponse(ctx, "acme", "widgets", n, client.ChatReadMarker{Pos: 9})
	want(t, "bob reads", mk, err, 200)
	if mk.JSON200.Pos != 2 {
		t.Fatalf("marker: %s", mk.Body)
	}
	if mk, _ = bob.MarkIssueChatReadWithResponse(ctx, "acme", "widgets", n, client.ChatReadMarker{Pos: 1}); mk.JSON200.Pos != 2 {
		t.Fatalf("the marker went back: %s", mk.Body)
	}

	// Following: what's written next, and bob's marker.
	feed, stop := context.WithCancel(ctx)
	defer stop()
	go h.srv.RunChatFeed(feed)
	if r, err := dave.StreamChat(ctx, &client.StreamChatParams{Conversation: []uuid.UUID{iss.JSON201.Id}}); err != nil || r.StatusCode != 404 {
		t.Fatalf("dave follows: %v %v", r, err)
	} else {
		r.Body.Close()
	}
	sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	sr, err := bob.StreamChat(sctx, &client.StreamChatParams{Conversation: []uuid.UUID{iss.JSON201.Id}})
	if err != nil || sr.StatusCode != 200 {
		t.Fatalf("follow: %v %v", sr, err)
	}
	defer sr.Body.Close()
	lines := bufio.NewScanner(sr.Body)
	next := func() client.ChatEvent {
		t.Helper()
		if !lines.Scan() {
			t.Fatalf("the stream ended: %v", lines.Err())
		}
		var e client.ChatEvent
		if err := json.Unmarshal(lines.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		return e
	}
	if e := next(); e.Type != client.ChatEventTypeKeepalive {
		t.Fatalf("the first event: %+v", e)
	}
	m3, err := agent.CreateIssueChatMessageWithResponse(ctx, "acme", "widgets", n, nil, client.CreateChatMessage{Body: "Tagged."})
	want(t, "agent-bob writes", m3, err, 201)
	e := next()
	if e.Type != client.ChatEventTypeMessage || e.Message == nil || e.Message.Pos != 3 || e.Message.Body != "Tagged." {
		t.Fatalf("followed: %s", lines.Bytes())
	}
	if _, err := bob.MarkIssueChatReadWithResponse(ctx, "acme", "widgets", n, client.ChatReadMarker{Pos: 3}); err != nil {
		t.Fatal(err)
	}
	if e := next(); e.Type != client.ChatEventTypeRead || e.ReadPos == nil || *e.ReadPos != 3 {
		t.Fatalf("the marker: %s", lines.Bytes())
	}
	// Following again from a cursor sends nothing already sent.
	cancel()

	// Deleting: the author's own, or a triager's; its text and history go.
	if r, _ := reader.DeleteIssueChatMessageWithResponse(ctx, "acme", "widgets", n, m3.JSON201.Id); r.StatusCode() == 204 {
		t.Fatal("a read-only token deletes")
	}
	del, err := bob.DeleteIssueChatMessageWithResponse(ctx, "acme", "widgets", n, m1.JSON201.Id)
	want(t, "bob deletes his", del, err, 204)
	ls, _ = bob.ListIssueChatMessagesWithResponse(ctx, "acme", "widgets", n, nil)
	if len(ls.JSON200.Items) != 3 || !ls.JSON200.Items[0].Deleted || ls.JSON200.Items[0].Body != "" || ls.JSON200.Items[1].ReplyTo.Excerpt != "" {
		t.Fatalf("after deleting: %s", ls.Body)
	}
	if es, _ := bob.ListIssueChatMessageEditsWithResponse(ctx, "acme", "widgets", n, m1.JSON201.Id); len(es.JSON200.Items) != 0 {
		t.Fatalf("a deleted message's history: %s", es.Body)
	}

	// Copying to a comment: deleted messages left out.
	cp, err := bob.CopyIssueChatToCommentWithResponse(ctx, "acme", "widgets", n, client.CopyChatToComment{
		Messages: []uuid.UUID{m1.JSON201.Id, m2.JSON201.Id}, Note: ptr("Decided:")})
	want(t, "bob copies", cp, err, 201)
	if b := cp.JSON201.Body; !strings.HasPrefix(b, "Decided:\n\n> **@agent-bob** [in chat](") || !strings.Contains(b, "> Friday works; CI is green.") || strings.Contains(b, "Thursday") {
		t.Fatalf("the comment: %q", b)
	}
	if r, _ := bob.CopyIssueChatToCommentWithResponse(ctx, "acme", "widgets", n, client.CopyChatToComment{Messages: []uuid.UUID{iss.JSON201.Id}}); r.StatusCode() != 400 {
		t.Fatalf("copying no message: %d", r.StatusCode())
	}

	// A locked issue's thread takes only triagers' messages.
	lk, err := bob.LockIssueWithResponse(ctx, "acme", "widgets", n, client.LockIssue{})
	want(t, "bob locks", lk, err, 200)
	if r, _ := reader.CreateIssueChatMessageWithResponse(ctx, "acme", "widgets", n, nil, client.CreateChatMessage{Body: "x"}); r.StatusCode() == 201 {
		t.Fatal("a read-only token writes in a locked thread")
	}

	// The org's switch: owners only; off hides threads.
	if r, _ := bob.UpdateOrganizationChatWithResponse(ctx, "acme", client.OrgChatSettings{Enabled: false}); r.StatusCode() != 403 && r.StatusCode() != 404 {
		t.Fatalf("bob turns chat off: %d", r.StatusCode())
	}
	off, err := alice.UpdateOrganizationChatWithResponse(ctx, "acme", client.OrgChatSettings{Enabled: false})
	want(t, "alice turns chat off", off, err, 200)
	if th, _ := bob.GetIssueChatWithResponse(ctx, "acme", "widgets", n); th.JSON200.Enabled {
		t.Fatalf("chat off: %s", th.Body)
	}
	if r, _ := bob.ListIssueChatMessagesWithResponse(ctx, "acme", "widgets", n, nil); r.StatusCode() != 409 {
		t.Fatalf("reading with chat off: %d", r.StatusCode())
	}
	if r, _ := bob.CreateIssueChatMessageWithResponse(ctx, "acme", "widgets", n, nil, client.CreateChatMessage{Body: "x"}); r.StatusCode() != 409 {
		t.Fatalf("writing with chat off: %d", r.StatusCode())
	}
	g, err := alice.GetOrganizationChatWithResponse(ctx, "acme")
	want(t, "the switch", g, err, 200)
	if g.JSON200.Enabled {
		t.Fatalf("still on: %s", g.Body)
	}
	if on, err := alice.UpdateOrganizationChatWithResponse(ctx, "acme", client.OrgChatSettings{Enabled: true}); err != nil || on.StatusCode() != 200 {
		t.Fatalf("back on: %v", err)
	}

	// Your settings: defaults, then your own.
	st, err := bob.GetChatSettingsWithResponse(ctx)
	want(t, "bob's settings", st, err, 200)
	if !st.JSON200.EnterSends || !st.JSON200.InlineImages || st.JSON200.ChatOff {
		t.Fatalf("defaults: %s", st.Body)
	}
	set, err := bob.SetChatSettingsWithResponse(ctx, client.ChatSettings{EnterSends: false, InlineImages: true, ChatOff: false})
	want(t, "bob chooses", set, err, 200)
	if st, _ = bob.GetChatSettingsWithResponse(ctx); st.JSON200.EnterSends {
		t.Fatalf("saved: %s", st.Body)
	}
	if st, _ = alice.GetChatSettingsWithResponse(ctx); !st.JSON200.EnterSends {
		t.Fatalf("alice has bob's: %s", st.Body)
	}
}
