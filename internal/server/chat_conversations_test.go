package server_test

import (
	"bufio"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// seedChannel makes a channel of acme as the schema owner, with members
// (login to role): what createOrgChannel does, for the generic tests.
func seedChannel(t *testing.T, h *harness, name string, private bool, members map[string]string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO conversations (id, kind, enterprise_id, org_id, name, private, created_at)
		VALUES ($1, 'channel', $2, $3, $4, $5, now())`, id, fixture.EnterpriseAcme, fixture.OrgAcme, name, private); err != nil {
		t.Fatal(err)
	}
	for login, role := range members {
		if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO conversation_members (conversation_id, principal_id, role, joined_at)
			SELECT $1, p.id, $3, now() FROM principals p WHERE p.login = $2`, id, login, role); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

// Conversations by id (CH2's foundation, 00184): a thread through the
// generic endpoints is its issue's, with commenting's permission; a
// channel is its org's members' (a private one its members'), an org's
// owner manages but doesn't read a private one, outsiders and agents see
// none, an archived one takes no messages, and chat off hides them.
func TestChatConversations(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, erinTok := addErin(t, h)
	bob, dave, agent, carol, alice := h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenAgentBob), h.as(fixture.TokenCarol), h.as(fixture.TokenAlice)
	erin := h.as(erinTok)
	token := func(scopes ...string) *client.ClientWithResponses {
		t.Helper()
		r, err := h.ui(fixture.SessionBob).CreateUserTokenWithResponse(ctx, client.CreateUserToken{Name: "t" + uuid.NewString()[:6], Scopes: &scopes})
		want(t, "a token", r, err, 201)
		return h.as(r.JSON201.Token)
	}

	// A thread, by its issue's id.
	iss, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Generic"})
	want(t, "the issue", iss, err, 201)
	tid := iss.JSON201.Id
	g, err := bob.GetConversationWithResponse(ctx, tid)
	want(t, "the thread", g, err, 200)
	if g.JSON200.Kind != client.ConversationKindThread || val(g.JSON200.IssueNumber) != iss.JSON201.Number || val(g.JSON200.Repository) != "acme/widgets" ||
		val(g.JSON200.Org) != "acme" || !g.JSON200.ViewerCan.Write || g.JSON200.ViewerCan.Manage || g.JSON200.LastPos != 0 {
		t.Fatalf("the thread: %s", g.Body)
	}
	if r, _ := dave.GetConversationWithResponse(ctx, tid); r.StatusCode() != 404 {
		t.Fatalf("dave sees widgets' thread: %d", r.StatusCode())
	}
	if r, _ := bob.MarkConversationReadWithResponse(ctx, tid, client.ChatReadMarker{Pos: 3}); r.StatusCode() != 200 || r.JSON200.Pos != 0 {
		t.Fatalf("marking an empty thread: %d %s", r.StatusCode(), r.Body)
	}
	html := &client.CreateConversationMessageParams{Render: ptr(client.CreateConversationMessageParamsRenderRenderHTML)}
	m1, err := bob.CreateConversationMessageWithResponse(ctx, tid, html, client.CreateChatMessage{Body: "See **#1**"})
	want(t, "bob writes in the thread", m1, err, 201)
	if m1.JSON201.Pos != 1 || val(m1.JSON201.BodyHtml) == "" {
		t.Fatalf("the message: %s", m1.Body)
	}
	if a := h.srv.Last(t); a.Event != "chat.message.created" || a.Resource != "conversation:"+tid.String() || a.Detail["kind"] != "thread" {
		t.Fatalf("audit: %+v", a)
	}
	// The issue-path endpoints see the same conversation.
	if ls, _ := bob.ListIssueChatMessagesWithResponse(ctx, "acme", "widgets", iss.JSON201.Number, nil); len(ls.JSON200.Items) != 1 {
		t.Fatalf("the thread by its issue: %s", ls.Body)
	}
	// A token's scopes still narrow: chat:write without issues reads and
	// writes no thread; with issues:read it reads and doesn't write.
	if r, _ := token("chat:write").GetConversationWithResponse(ctx, tid); r.StatusCode() != 404 {
		t.Fatalf("chat:write alone reads the thread: %d", r.StatusCode())
	}
	rd := token("chat:write", "issues:read")
	if r, _ := rd.ListConversationMessagesWithResponse(ctx, tid, nil); r.StatusCode() != 200 {
		t.Fatalf("chat and issues:read reads: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := rd.CreateConversationMessageWithResponse(ctx, tid, nil, client.CreateChatMessage{Body: "x"}); r.StatusCode() != 403 {
		t.Fatalf("chat and issues:read writes: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := token("issues:write").CreateConversationMessageWithResponse(ctx, tid, nil, client.CreateChatMessage{Body: "x"}); r.StatusCode() != 403 {
		t.Fatalf("no chat scope writes: %d", r.StatusCode())
	}

	// Channels.
	general := seedChannel(t, h, "general", false, map[string]string{"alice": "admin", "dave": "member"})
	secret := seedChannel(t, h, "secret", true, map[string]string{"bob": "admin", "dave": "member"})
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO repo_grants (repo_id, principal_id, role_id)
		SELECT $1, p.id, r.id FROM principals p, roles r WHERE p.login = 'erin' AND r.enterprise_id IS NULL AND r.level = 'repo' AND r.name = 'write'`,
		fixture.RepoSite); err != nil {
		t.Fatal(err)
	}
	for who, c := range map[string]*client.ClientWithResponses{"erin, a collaborator outside the org": erin, "carol": carol, "agent-bob": agent} {
		if r, _ := c.GetConversationWithResponse(ctx, general); r.StatusCode() != 404 {
			t.Fatalf("%s sees an org channel: %d", who, r.StatusCode())
		}
		if r, _ := c.CreateConversationMessageWithResponse(ctx, general, nil, client.CreateChatMessage{Body: "hi"}); r.StatusCode() != 404 {
			t.Fatalf("%s writes in an org channel: %d", who, r.StatusCode())
		}
	}
	// An open channel is every member's, joined or not.
	g, err = bob.GetConversationWithResponse(ctx, general)
	want(t, "bob sees general", g, err, 200)
	if !g.JSON200.ViewerCan.Read || !g.JSON200.ViewerCan.Write || g.JSON200.ViewerCan.Moderate || !g.JSON200.ViewerCan.Join ||
		g.JSON200.Name != "general" || val(g.JSON200.Members) != 2 {
		t.Fatalf("general for bob: %s", g.Body)
	}
	dm, err := dave.CreateConversationMessageWithResponse(ctx, general, html, client.CreateChatMessage{Body: "Morning, all"})
	want(t, "dave writes in general", dm, err, 201)
	if val(dm.JSON201.BodyHtml) == "" {
		t.Fatalf("a channel's message renders: %s", dm.Body)
	}
	bm, err := bob.CreateConversationMessageWithResponse(ctx, general, nil, client.CreateChatMessage{Body: "Morning", ReplyTo: &dm.JSON201.Id})
	want(t, "bob answers", bm, err, 201)
	if r, _ := bob.CreateConversationMessageWithResponse(ctx, general, nil, client.CreateChatMessage{Body: "x", ReplyTo: &m1.JSON201.Id}); r.StatusCode() != 400 {
		t.Fatalf("a reply to another conversation's message: %d", r.StatusCode())
	}
	// Moderation: only managers delete others' messages.
	if r, _ := bob.DeleteConversationMessageWithResponse(ctx, general, dm.JSON201.Id); r.StatusCode() != 403 {
		t.Fatalf("bob deletes dave's: %d", r.StatusCode())
	}
	if r, _ := dave.UpdateConversationMessageWithResponse(ctx, general, bm.JSON201.Id, nil, client.EditChatMessage{Body: "no"}); r.StatusCode() != 403 {
		t.Fatalf("dave edits bob's: %d", r.StatusCode())
	}
	ed, err := dave.UpdateConversationMessageWithResponse(ctx, general, dm.JSON201.Id, nil, client.EditChatMessage{Body: "Morning, everyone"})
	want(t, "dave edits his", ed, err, 200)
	if es, _ := bob.ListConversationMessageEditsWithResponse(ctx, general, dm.JSON201.Id); len(es.JSON200.Items) != 1 || es.JSON200.Items[0].Body != "Morning, all" {
		t.Fatalf("the edits: %s", es.Body)
	}
	rx, err := bob.AddConversationReactionWithResponse(ctx, general, dm.JSON201.Id, client.CreateReaction{Content: "heart"})
	want(t, "bob reacts", rx, err, 200)
	if rx.JSON200.Counts["heart"] != 1 {
		t.Fatalf("reactions: %s", rx.Body)
	}
	if r, _ := bob.RemoveConversationReactionWithResponse(ctx, general, dm.JSON201.Id, "heart"); r.StatusCode() != 200 || len(r.JSON200.Counts) != 0 {
		t.Fatalf("taking it back: %d", r.StatusCode())
	}
	ls, err := alice.ListConversationMessagesWithResponse(ctx, general, nil)
	want(t, "alice reads general", ls, err, 200)
	if len(ls.JSON200.Items) != 2 || !ls.JSON200.Items[0].ViewerCan.Delete || ls.JSON200.Items[1].ReplyTo.Pos != 1 {
		t.Fatalf("general for alice: %s", ls.Body)
	}
	del, err := alice.DeleteConversationMessageWithResponse(ctx, general, dm.JSON201.Id)
	want(t, "alice moderates", del, err, 204)
	if a := h.srv.Last(t); a.Event != "chat.message.deleted" || a.Detail["own"] != false {
		t.Fatalf("audit: %+v", a)
	}

	// A private channel is its members' only; the org's owner manages it
	// without reading it.
	if r, _ := bob.GetConversationWithResponse(ctx, secret); r.StatusCode() != 200 || !r.JSON200.ViewerCan.Read || !r.JSON200.ViewerCan.Moderate ||
		val(r.JSON200.Role) != client.ConversationRoleAdmin || r.JSON200.ViewerCan.Join {
		t.Fatalf("secret for bob: %d %s", r.StatusCode(), r.Body)
	}
	sm, err := bob.CreateConversationMessageWithResponse(ctx, secret, nil, client.CreateChatMessage{Body: "the plan"})
	want(t, "bob writes in secret", sm, err, 201)
	g, err = alice.GetConversationWithResponse(ctx, secret)
	want(t, "alice sees secret", g, err, 200)
	if g.JSON200.ViewerCan.Read || g.JSON200.ViewerCan.Write || !g.JSON200.ViewerCan.Manage || g.JSON200.LastPos != 0 {
		t.Fatalf("secret for alice: %s", g.Body)
	}
	if r, _ := alice.ListConversationMessagesWithResponse(ctx, secret, nil); r.StatusCode() != 403 {
		t.Fatalf("alice reads secret: %d", r.StatusCode())
	}
	if r, _ := alice.CreateConversationMessageWithResponse(ctx, secret, nil, client.CreateChatMessage{Body: "x"}); r.StatusCode() != 403 {
		t.Fatalf("alice writes in secret: %d", r.StatusCode())
	}
	if r, _ := alice.DeleteConversationMessageWithResponse(ctx, secret, sm.JSON201.Id); r.StatusCode() != 403 {
		t.Fatalf("alice deletes in secret: %d", r.StatusCode())
	}
	if r, _ := h.as(fixture.TokenDave).GetConversationWithResponse(ctx, secret); r.StatusCode() != 200 {
		t.Fatalf("dave, a member, sees secret: %d", r.StatusCode())
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `DELETE FROM conversation_members WHERE conversation_id = $1 AND principal_id = $2`, secret, fixture.Dave); err != nil {
		t.Fatal(err)
	}
	if r, _ := dave.GetConversationWithResponse(ctx, secret); r.StatusCode() != 404 {
		t.Fatalf("dave, no longer a member, sees secret: %d", r.StatusCode())
	}
	if r, _ := dave.ListConversationMessagesWithResponse(ctx, secret, nil); r.StatusCode() != 404 {
		t.Fatalf("dave reads secret: %d", r.StatusCode())
	}

	// Your conversations: the channels you're a member of, with unread.
	lc, err := bob.ListUserConversationsWithResponse(ctx, nil)
	want(t, "bob's conversations", lc, err, 200)
	if len(lc.JSON200.Items) != 1 || lc.JSON200.Items[0].Id != secret || lc.JSON200.Items[0].Unread != 0 || !lc.JSON200.Items[0].ViewerCan.Write {
		t.Fatalf("bob's list: %s", lc.Body)
	}
	lc, err = dave.ListUserConversationsWithResponse(ctx, &client.ListUserConversationsParams{Limit: ptr(client.LimitParam(1))})
	want(t, "dave's conversations", lc, err, 200)
	if len(lc.JSON200.Items) != 1 || lc.JSON200.Items[0].Id != general || lc.JSON200.Items[0].Unread != 1 || val(lc.JSON200.NextCursor) != "" {
		t.Fatalf("dave's list: %s", lc.Body)
	}
	if r, _ := dave.MarkConversationReadWithResponse(ctx, general, client.ChatReadMarker{Pos: 9}); r.StatusCode() != 200 || r.JSON200.Pos != 2 {
		t.Fatalf("dave reads general: %d %s", r.StatusCode(), r.Body)
	}
	lc, _ = alice.ListUserConversationsWithResponse(ctx, nil)
	if len(lc.JSON200.Items) != 1 || lc.JSON200.Items[0].Id != general {
		t.Fatalf("alice's list (not secret, which she can't read): %s", lc.Body)
	}

	// Following a channel: what's written in it.
	feed, stop := context.WithCancel(ctx)
	defer stop()
	go h.srv.RunChatFeed(feed)
	if r, err := dave.StreamChat(ctx, &client.StreamChatParams{Conversation: []uuid.UUID{secret}}); err != nil || r.StatusCode != 404 {
		t.Fatalf("dave follows secret: %v %v", r, err)
	} else {
		r.Body.Close()
	}
	sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	sr, err := dave.StreamChat(sctx, &client.StreamChatParams{Conversation: []uuid.UUID{general}})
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
	if _, err := bob.CreateConversationMessageWithResponse(ctx, general, nil, client.CreateChatMessage{Body: "Standup in 5"}); err != nil {
		t.Fatal(err)
	}
	if e := next(); e.Type != client.ChatEventTypeMessage || e.Message == nil || e.Message.Body != "Standup in 5" || val(e.ConversationId) != general {
		t.Fatalf("followed: %s", lines.Bytes())
	}
	cancel()

	// Archived: read, not written.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE conversations SET archived_at = now() WHERE id = $1`, general); err != nil {
		t.Fatal(err)
	}
	if r, _ := dave.CreateConversationMessageWithResponse(ctx, general, nil, client.CreateChatMessage{Body: "x"}); r.StatusCode() != 409 || code(t, r.Body) != "archived" {
		t.Fatalf("writing in an archived channel: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := dave.DeleteConversationMessageWithResponse(ctx, general, bm.JSON201.Id); r.StatusCode() != 409 {
		t.Fatalf("deleting in an archived channel: %d", r.StatusCode())
	}
	if r, _ := dave.ListConversationMessagesWithResponse(ctx, general, nil); r.StatusCode() != 200 {
		t.Fatalf("reading an archived channel: %d", r.StatusCode())
	}

	// Chat off for the org hides its channels, from its owners too.
	if r, _ := alice.UpdateOrganizationChatWithResponse(ctx, "acme", client.OrgChatSettings{Enabled: false}); r.StatusCode() != 200 {
		t.Fatalf("chat off: %d", r.StatusCode())
	}
	for _, c := range []*client.ClientWithResponses{dave, alice, bob} {
		if r, _ := c.GetConversationWithResponse(ctx, general); r.StatusCode() != 404 {
			t.Fatalf("a channel with chat off: %d", r.StatusCode())
		}
	}
	if lc, _ := bob.ListUserConversationsWithResponse(ctx, nil); len(lc.JSON200.Items) != 0 {
		t.Fatalf("bob's list with chat off: %s", lc.Body)
	}
}
