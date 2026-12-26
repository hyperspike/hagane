package server_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestChatInbox: chat in the inbox and email (CH4 part one, 00212). A
// channel's message tells whom it names, if they read the channel, and
// @channel and @here its members; ordinary traffic tells no one. Every
// message of a direct conversation tells its other members. A thread's
// message is told on its issue's entry, by the comment rules. An edit
// tells only whom it newly names. Muting keeps only mentions; reading in
// chat marks the entry read. Mail waits for the reader's quiet period,
// @here is never mailed, and a direct conversation's mail has no text.
// Only who manages a channel of more than 50 members pages it.
func TestChatInbox(t *testing.T) {
	t.Parallel()
	h := newEmailHarness(t)
	_, erinTok := addErin(t, h.harness)
	alice, bob, dave, erin := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(erinTok)

	post := func(c *client.ClientWithResponses, conv uuid.UUID, body string, status int) *client.ChatMessage {
		t.Helper()
		r, err := c.CreateConversationMessageWithResponse(ctx, conv, nil, client.CreateChatMessage{Body: body})
		want(t, "post "+body, r, err, status)
		return r.JSON201
	}
	// inbox is c's unread entries, as "where reason event by actor", then
	// marks them done.
	inbox := func(c *client.ClientWithResponses) []string {
		t.Helper()
		out := []string{}
		for _, n := range h.list(c, client.ListUnread) {
			where := strings.TrimPrefix(n.Repository, "acme/") + fmt.Sprintf("#%d", n.Number)
			if n.Subject == client.SubjectConversation {
				where = "#" + deref(n.ConversationName)
				if n.ConversationKind != nil && *n.ConversationKind == client.NotificationDirect {
					where = "direct"
				}
			}
			out = append(out, fmt.Sprintf("%s %s %s by %s", where, n.Reason, n.Event, n.Actor.Login))
			h.mark(c, n, client.MarkDone)
		}
		slices.Sort(out)
		return out
	}
	check := func(what string, c *client.ClientWithResponses, want ...string) {
		t.Helper()
		if want == nil {
			want = []string{}
		}
		if got := inbox(c); !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", what, got, want)
		}
	}
	join := func(c *client.ClientWithResponses, conv uuid.UUID, login string) {
		t.Helper()
		r, err := c.SetConversationMemberWithResponse(ctx, conv, login, client.SetConversationMember{})
		want(t, login+" joins", r, err, 200)
	}

	// bob's open channel, which dave and alice join.
	gc, err := bob.CreateOrgChannelWithResponse(ctx, "acme", client.CreateChannel{Name: "general"})
	want(t, "general", gc, err, 201)
	general := gc.JSON201.Id
	join(dave, general, "dave")
	join(alice, general, "alice")

	post(bob, general, "hello", 201)
	check("ordinary traffic", dave)
	post(bob, general, "@dave look, and @erin", 201)
	check("dave is named", dave, "#general mention chat.message.created by bob")
	check("erin isn't of the org", erin)
	check("bob wrote it", bob)

	// Naming someone outside a private channel tells them nothing.
	sc, err := bob.CreateOrgChannelWithResponse(ctx, "acme", client.CreateChannel{Name: "secret", Private: ptr(true)})
	want(t, "secret", sc, err, 201)
	post(bob, sc.JSON201.Id, "@dave psst", 201)
	check("dave can't read secret", dave)

	// @channel and @here tell the members; an edit tells only whom it newly
	// names.
	post(bob, general, "@channel standup", 201)
	check("@channel, alice", alice, "#general channel chat.message.created by bob")
	check("@channel, dave", dave, "#general channel chat.message.created by bob")
	m := post(bob, general, "@here coffee?", 201)
	check("@here", dave, "#general here chat.message.created by bob")
	inbox(alice)
	ed, err := bob.UpdateConversationMessageWithResponse(ctx, general, m.Id, nil, client.EditChatMessage{Body: "@here coffee? @alice"})
	want(t, "edit", ed, err, 200)
	check("the edit names alice", alice, "#general mention chat.message.edited by bob")
	check("not dave again", dave)

	// Muted, dave hears only of what names him.
	mu, err := dave.MuteConversationWithResponse(ctx, general, client.ConversationMute{Muted: true})
	want(t, "mute", mu, err, 200)
	if g, err := dave.GetConversationWithResponse(ctx, general); err != nil || g.JSON200.Muted == nil || !*g.JSON200.Muted {
		t.Errorf("muted: %+v %v", g.JSON200, err)
	}
	post(bob, general, "@channel again", 201)
	check("muted, paged", dave)
	post(bob, general, "@dave you there?", 201)
	check("muted, named", dave, "#general mention chat.message.created by bob")
	mu, err = erin.MuteConversationWithResponse(ctx, general, client.ConversationMute{Muted: true})
	want(t, "erin mutes", mu, err, 404)

	// Reading in chat is reading.
	r := post(bob, general, "@alice the numbers", 201)
	h.notify()
	mr, err := alice.MarkConversationReadWithResponse(ctx, general, client.ChatReadMarker{Pos: r.Pos})
	want(t, "alice reads", mr, err, 200)
	check("read in chat", alice)
	// Reading first, she is never told.
	r = post(bob, general, "@alice and this", 201)
	mr, err = alice.MarkConversationReadWithResponse(ctx, general, client.ChatReadMarker{Pos: r.Pos})
	want(t, "alice reads first", mr, err, 200)
	check("read before telling", alice)

	// A direct conversation tells its other members of every message.
	dc, err := bob.StartDirectConversationWithResponse(ctx, client.StartDirectConversation{People: []string{"dave"}})
	want(t, "direct", dc, err, 201)
	direct := dc.JSON201.Id
	post(bob, direct, "lunch?", 201)
	check("direct", dave, "direct direct chat.message.created by bob")
	check("direct, its author", bob)

	// A thread's message is its issue's, by the comment rules: whom it names,
	// the issue's author, who took part.
	ir, err := alice.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Chat about it"})
	want(t, "issue", ir, err, 201)
	n := ir.JSON201.Number
	h.notify()
	inbox(alice)
	inbox(bob)
	inbox(dave)
	tr, err := bob.CreateIssueChatMessageWithResponse(ctx, "acme", "widgets", n, nil, client.CreateChatMessage{Body: "a look, @dave?"})
	want(t, "thread", tr, err, 201)
	thread := fmt.Sprintf("widgets#%d", n)
	check("thread, its issue's author", alice, thread+" author chat.message.created by bob")
	check("thread, dave can't read the repo", dave)
	tr, err = alice.CreateIssueChatMessageWithResponse(ctx, "acme", "widgets", n, nil, client.CreateChatMessage{Body: "sure"})
	want(t, "thread reply", tr, err, 201)
	check("thread, who took part", bob, thread+" participating chat.message.created by alice")
	tr, err = bob.CreateIssueChatMessageWithResponse(ctx, "acme", "widgets", n, nil, client.CreateChatMessage{Body: "thanks @alice"})
	want(t, "thread, named", tr, err, 201)
	if l := h.list(alice, client.ListUnread); len(l) != 1 || l[0].Reason != client.ReasonMention || l[0].MessageId == nil || *l[0].MessageId != tr.JSON201.Id {
		t.Errorf("the issue's entry names the message: %+v", l)
	}

	// Mail: a mention after the quiet period; @here never; @channel when
	// chosen; a direct conversation's without its text.
	inbox(alice)
	if got := h.sent(3 * time.Minute); len(got) > 0 {
		t.Logf("earlier mail, %d messages", len(got))
	}
	post(bob, general, "@dave mail me", 201)
	got := h.sent(time.Minute)
	if len(got) != 0 {
		t.Errorf("before the quiet period: %+v", got)
	}
	got = h.sent(2 * time.Minute)
	if len(got) != 1 || got[0].To != "dave@example.com" || got[0].Subject != "[acme] #general" || field(got[0], "X-Hagane-Reason") != "mention" {
		t.Fatalf("a mention's mail: %+v", got)
	}
	if strings.Contains(got[0].Text, "mail me") {
		t.Errorf("the org's mail is link only: %q", got[0].Text)
	}
	inbox(dave)
	// dave chooses @channel too, unmutes, and waits less.
	es, err := dave.SetEmailSettingsWithResponse(ctx, client.SetEmailSettings{Reasons: []client.NotificationReason{client.ReasonMention, client.ReasonDirect, client.ReasonChannel}})
	want(t, "email reasons", es, err, 200)
	es2, err := dave.SetEmailSettingsWithResponse(ctx, client.SetEmailSettings{Reasons: []client.NotificationReason{client.ReasonHere}})
	want(t, "here isn't mailed", es2, err, 400)
	mu, err = dave.MuteConversationWithResponse(ctx, general, client.ConversationMute{Muted: false})
	want(t, "unmute", mu, err, 200)
	cs, err := dave.SetChatSettingsWithResponse(ctx, client.ChatSettings{EnterSends: true, InlineImages: true, EmailDelay: ptr(30)})
	want(t, "quiet period", cs, err, 200)
	if *cs.JSON200.EmailDelay != 30 {
		t.Errorf("email_delay: %+v", cs.JSON200)
	}
	post(bob, general, "@here anyone", 201)
	if got := h.sent(time.Minute); len(got) != 0 {
		t.Errorf("@here was mailed: %+v", got)
	}
	inbox(dave)
	post(bob, general, "@channel everyone", 201)
	if got := h.sent(time.Minute); len(got) != 1 || field(got[0], "X-Hagane-Reason") != "channel" {
		t.Errorf("@channel's mail: %+v", got)
	}
	inbox(dave)
	h.content(client.EmailFull)
	post(bob, direct, "the secret plan", 201)
	got = h.sent(time.Minute)
	if len(got) != 1 || got[0].Subject != "Direct message" || strings.Contains(got[0].Text, "secret plan") {
		t.Errorf("a direct message's mail: %+v", got)
	}
	inbox(dave)
	post(bob, general, "@dave in full", 201)
	if got := h.sent(time.Minute); len(got) != 1 || !strings.Contains(got[0].Text, "in full") {
		t.Errorf("a channel's full mail: %+v", got)
	}

	// Mentionable: who reads the conversation.
	ml, err := bob.ListConversationMentionableWithResponse(ctx, sc.JSON201.Id, &client.ListConversationMentionableParams{Q: ptr("da")})
	want(t, "mentionable", ml, err, 200)
	if len(ml.JSON200.Items) != 0 {
		t.Errorf("dave can't read secret: %+v", ml.JSON200.Items)
	}
	ml, err = bob.ListConversationMentionableWithResponse(ctx, general, &client.ListConversationMentionableParams{Q: ptr("da")})
	want(t, "mentionable", ml, err, 200)
	if len(ml.JSON200.Items) != 1 || ml.JSON200.Items[0].Login != "dave" {
		t.Errorf("general: %+v", ml.JSON200.Items)
	}

	// Past 50 members, only who manages the channel pages it.
	h.exec(`WITH p AS (INSERT INTO principals (id, enterprise_id, login, kind)
	    SELECT gen_random_uuid(), $1, 'extra' || g, 'user' FROM generate_series(1, 50) g RETURNING id)
	  INSERT INTO conversation_members (conversation_id, principal_id, joined_at) SELECT $2, p.id, now() FROM p`,
		fixture.EnterpriseAcme, general)
	post(dave, general, "@channel too many", 422)
	post(dave, general, "@here too many", 422)
	post(dave, general, "plain is fine", 201)
	post(bob, general, "@channel from the admin", 201)
}

func deref[T any](p *T) T {
	var z T
	if p == nil {
		return z
	}
	return *p
}
