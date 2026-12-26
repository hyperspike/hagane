package server_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/purge"
)

const day = 24 * time.Hour

// Chat, CH6 (00186): the org's and the enterprise's retention, who sets
// them, and their audit records.
func TestChatRetentionSettings(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	bob, alice := h.as(fixture.TokenBob), h.ui(fixture.SessionAlice)

	// The org's: owners only; for ever by default.
	if r, _ := bob.GetOrganizationChatRetentionWithResponse(ctx, "acme"); r.StatusCode() != 403 && r.StatusCode() != 404 {
		t.Fatalf("bob reads acme's chat retention: %d", r.StatusCode())
	}
	if r, _ := bob.UpdateOrganizationChatRetentionWithResponse(ctx, "acme", client.OrgChatRetention{ThreadDays: ptr(1)}); r.StatusCode() != 403 && r.StatusCode() != 404 {
		t.Fatalf("bob sets acme's chat retention: %d", r.StatusCode())
	}
	g, err := alice.GetOrganizationChatRetentionWithResponse(ctx, "acme")
	want(t, "acme's chat retention", g, err, 200)
	if g.JSON200.ChannelDays != nil || g.JSON200.ThreadDays != nil {
		t.Fatalf("the default: %s", g.Body)
	}
	for _, bad := range []client.OrgChatRetention{{ThreadDays: ptr(0)}, {ChannelDays: ptr(3651)}} {
		r, err := alice.UpdateOrganizationChatRetentionWithResponse(ctx, "acme", bad)
		want(t, "out of range", r, err, 400)
	}
	set, err := alice.UpdateOrganizationChatRetentionWithResponse(ctx, "acme", client.OrgChatRetention{ChannelDays: ptr(30), ThreadDays: ptr(365)})
	want(t, "alice sets acme's", set, err, 200)
	if a := h.srv.Last(t); a.Event != "org.chat.retention.updated" || a.Resource != "org:acme" || a.Detail["thread_days"] != float64(365) ||
		a.Detail["thread_was"] != nil {
		t.Fatalf("audit %+v", a)
	}
	if g, _ = alice.GetOrganizationChatRetentionWithResponse(ctx, "acme"); g.JSON200.ChannelDays == nil || *g.JSON200.ChannelDays != 30 || *g.JSON200.ThreadDays != 365 {
		t.Fatalf("saved: %s", g.Body)
	}
	set, err = alice.UpdateOrganizationChatRetentionWithResponse(ctx, "acme", client.OrgChatRetention{ChannelDays: ptr(30)})
	want(t, "threads for ever again", set, err, 200)
	if a := h.srv.Last(t); a.Detail["thread_was"] != float64(365) || a.Detail["thread_days"] != nil {
		t.Fatalf("audit %+v", a)
	}
	if g, _ = alice.GetOrganizationChatRetentionWithResponse(ctx, "acme"); g.JSON200.ThreadDays != nil {
		t.Fatalf("for ever: %s", g.Body)
	}

	// The enterprise's, for direct conversations: its owners only.
	if r, _ := bob.GetEnterpriseChatRetentionWithResponse(ctx, "acme"); r.StatusCode() != 403 {
		t.Fatalf("bob reads the enterprise's chat retention: %d", r.StatusCode())
	}
	if r, _ := bob.UpdateEnterpriseChatRetentionWithResponse(ctx, "acme", client.EnterpriseChatRetention{DirectDays: ptr(7)}); r.StatusCode() != 403 {
		t.Fatalf("bob sets the enterprise's chat retention: %d", r.StatusCode())
	}
	if r, _ := h.as(fixture.TokenCarol).GetEnterpriseChatRetentionWithResponse(ctx, "acme"); r.StatusCode() != 404 {
		t.Fatalf("another enterprise's user: %d", r.StatusCode())
	}
	e, err := alice.GetEnterpriseChatRetentionWithResponse(ctx, "acme")
	want(t, "the enterprise's", e, err, 200)
	if e.JSON200.DirectDays != nil {
		t.Fatalf("the default: %s", e.Body)
	}
	if r, err := alice.UpdateEnterpriseChatRetentionWithResponse(ctx, "acme", client.EnterpriseChatRetention{DirectDays: ptr(0)}); err != nil || r.StatusCode() != 400 {
		t.Fatalf("zero days: %v %d", err, r.StatusCode())
	}
	es, err := alice.UpdateEnterpriseChatRetentionWithResponse(ctx, "acme", client.EnterpriseChatRetention{DirectDays: ptr(90)})
	want(t, "alice sets the enterprise's", es, err, 200)
	if a := h.srv.Last(t); a.Event != "enterprise.chat.retention.updated" || a.Detail["direct_days"] != float64(90) {
		t.Fatalf("audit %+v", a)
	}
	if e, _ = alice.GetEnterpriseChatRetentionWithResponse(ctx, "acme"); e.JSON200.DirectDays == nil || *e.JSON200.DirectDays != 90 {
		t.Fatalf("saved: %s", e.Body)
	}
}

// The expiry worker: old messages go, new ones stay; holds on the repo,
// the org, the enterprise and any author keep a whole conversation,
// deleted messages and their attachments included; keeping for ever stops
// it; channels and direct conversations follow their own settings.
func TestChatRetentionExpiry(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	super := h.srv.DB.Super
	bob, agent, alice, aliceTok := h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob), h.ui(fixture.SessionAlice), h.as(fixture.TokenAlice)

	thread := func(title string) (int64, uuid.UUID) {
		t.Helper()
		iss, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: title})
		want(t, "an issue", iss, err, 201)
		return iss.JSON201.Number, iss.JSON201.Id
	}
	post := func(c *client.ClientWithResponses, n int64, body string) uuid.UUID {
		t.Helper()
		m, err := c.CreateIssueChatMessageWithResponse(ctx, "acme", "widgets", n, nil, client.CreateChatMessage{Body: body})
		want(t, "post "+body, m, err, 201)
		return m.JSON201.Id
	}
	count := func(c uuid.UUID) (n int) {
		t.Helper()
		if err := super.QueryRow(ctx, `SELECT count(*) FROM chat_messages WHERE conversation_id = $1`, c).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	expire := func(what string, want int64) {
		t.Helper()
		if n, err := h.srv.ExpireChat(ctx); err != nil || n != want {
			t.Fatalf("%s: expired %d (%v), want %d", what, n, err, want)
		}
	}
	hold := func(body client.CreateLegalHold) uuid.UUID {
		t.Helper()
		body.Reason = "Matter 2026-31"
		r, err := aliceTok.CreateLegalHoldWithResponse(ctx, "acme", body)
		want(t, "hold "+string(body.Scope), r, err, 201)
		return r.JSON201.Id
	}
	release := func(id uuid.UUID) {
		t.Helper()
		r, err := aliceTok.ReleaseLegalHoldWithResponse(ctx, "acme", id)
		want(t, "release", r, err, 200)
	}
	retain := func(threads *int) {
		t.Helper()
		r, err := alice.UpdateOrganizationChatRetentionWithResponse(ctx, "acme", client.OrgChatRetention{ThreadDays: threads})
		want(t, "thread retention", r, err, 200)
	}

	// Kept for ever by default, however old.
	n, a := thread("Release plan")
	post(bob, n, "old")
	gone := post(bob, n, "deleted, old")
	if r, err := bob.DeleteIssueChatMessageWithResponse(ctx, "acme", "widgets", n, gone); err != nil || r.StatusCode() != 204 {
		t.Fatalf("delete: %v", err)
	}
	h.srv.Advance(10 * day)
	expire("for ever", 0)

	// Five days: old messages go, deleted ones too; a new one stays. The
	// batch is audited by conversation and count.
	post(bob, n, "new")
	retain(ptr(5))
	expire("five days", 2)
	if c := count(a); c != 1 {
		t.Fatalf("left %d", c)
	}
	if rec := h.srv.Last(t); rec.Event != "chat.expired" || rec.Operation != "retention" || rec.ActorKind != "system" ||
		rec.Resource != "conversation:"+a.String() || rec.Detail["messages"] != float64(2) || rec.Detail["deleted_messages"] != float64(1) {
		t.Fatalf("audit %+v", rec)
	}
	ls, err := bob.ListIssueChatMessagesWithResponse(ctx, "acme", "widgets", n, nil)
	want(t, "what's left", ls, err, 200)
	if len(ls.JSON200.Items) != 1 || ls.JSON200.Items[0].Body != "new" {
		t.Fatalf("left: %s", ls.Body)
	}
	expire("again", 0)

	// A hold on the repo keeps the thread, a deleted message and its
	// attachment included; released, they go.
	h.srv.Advance(10 * day)
	held := post(bob, n, "held, deleted")
	att := uuid.New()
	if _, err := super.Exec(ctx, `INSERT INTO attachments (id, repo_id, uploader_id, name, content_type, size, blob_key, created_at)
		VALUES ($1, $2, $3, 'a.png', 'image/png', 1, $4, now())`, att, fixture.RepoWidgets, fixture.Alice, "chat-"+att.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := super.Exec(ctx, `INSERT INTO attachment_links (attachment_id, issue_id, chat_message_id) VALUES ($1, $2, $3)`, att, a, held); err != nil {
		t.Fatal(err)
	}
	repo := hold(client.CreateLegalHold{Scope: client.LegalHoldScopeRepo, Org: ptr("acme"), Repo: ptr("widgets")})
	if r, err := bob.DeleteIssueChatMessageWithResponse(ctx, "acme", "widgets", n, held); err != nil || r.StatusCode() != 204 {
		t.Fatalf("delete: %v", err)
	}
	linked := func() (n int) {
		t.Helper()
		if err := super.QueryRow(ctx, `SELECT count(*) FROM attachment_links WHERE attachment_id = $1`, att).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if linked() != 1 {
		t.Fatal("a held deleted message lost its attachment")
	}
	h.srv.Advance(10 * day)
	expire("a repo hold", 0)
	if c := count(a); c != 2 || linked() != 1 {
		t.Fatalf("held: %d messages, %d links", c, linked())
	}
	release(repo)
	expire("released", 2)
	if c := count(a); c != 0 || linked() != 0 {
		t.Fatalf("released: %d messages, %d links", c, linked())
	}
	var unlinked *time.Time
	if err := super.QueryRow(ctx, `SELECT unlinked_at FROM attachments WHERE id = $1`, att).Scan(&unlinked); err != nil || unlinked == nil {
		t.Fatalf("the attachment isn't unlinked: %v", err)
	}

	// A deleted message's attachment, unlinked when the hold is released
	// though the message hasn't expired yet.
	fresh := post(bob, n, "fresh")
	att2 := uuid.New()
	if _, err := super.Exec(ctx, `INSERT INTO attachments (id, repo_id, uploader_id, name, content_type, size, blob_key, created_at)
		VALUES ($1, $2, $3, 'b.png', 'image/png', 1, $4, now())`, att2, fixture.RepoWidgets, fixture.Alice, "chat-"+att2.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := super.Exec(ctx, `INSERT INTO attachment_links (attachment_id, issue_id, chat_message_id) VALUES ($1, $2, $3)`, att2, a, fresh); err != nil {
		t.Fatal(err)
	}
	org := hold(client.CreateLegalHold{Scope: client.LegalHoldScopeOrg, Org: ptr("acme")})
	if r, err := bob.DeleteIssueChatMessageWithResponse(ctx, "acme", "widgets", n, fresh); err != nil || r.StatusCode() != 204 {
		t.Fatalf("delete: %v", err)
	}
	expire("fresh, held", 0)
	att = att2
	if linked() != 1 {
		t.Fatal("an org hold didn't keep the link")
	}
	release(org)
	expire("released, not yet expired", 0)
	if linked() != 0 || count(a) != 1 {
		t.Fatalf("released: %d links, %d messages", linked(), count(a))
	}

	// A hold on the org keeps old messages too.
	org = hold(client.CreateLegalHold{Scope: client.LegalHoldScopeOrg, Org: ptr("acme")})
	h.srv.Advance(10 * day)
	expire("an org hold", 0)
	release(org)
	expire("org hold released", 1)

	// A hold on anyone who wrote keeps everyone's messages: bob's agent
	// writes for bob, so a hold on bob keeps alice's message too.
	n2, b := thread("Hiring")
	post(aliceTok, n2, "alice's")
	post(agent, n2, "agent-bob's, for bob")
	user := hold(client.CreateLegalHold{Scope: client.LegalHoldScopeUser, User: ptr("bob")})
	h.srv.Advance(10 * day)
	expire("a hold on an author", 0)
	if c := count(b); c != 2 {
		t.Fatalf("held: %d", c)
	}
	release(user)
	ent := hold(client.CreateLegalHold{Scope: client.LegalHoldScopeEnterprise})
	expire("an enterprise hold", 0)
	release(ent)

	// Keeping for ever again stops it.
	retain(nil)
	expire("for ever again", 0)
	if c := count(b); c != 2 {
		t.Fatalf("for ever: %d", c)
	}
	retain(ptr(5))
	expire("five days again", 2)

	// Channels follow the org's channel setting, and direct conversations
	// the enterprise's: neither is a thread's.
	ch, dm := uuid.New(), uuid.New()
	if _, err := super.Exec(ctx, `INSERT INTO conversations (id, kind, enterprise_id, org_id, name, created_at) VALUES
		($1, 'channel', $3, $4, 'general', $5), ($2, 'direct', $3, NULL, '', $5)`, ch, dm, fixture.EnterpriseAcme, fixture.OrgAcme, fixture.Now); err != nil {
		t.Fatal(err)
	}
	if _, err := super.Exec(ctx, `INSERT INTO chat_messages (conversation_id, author_id, body, pos, created_at) VALUES
		($1, $3, 'in a channel', 1, $4), ($2, $3, 'direct', 1, $4)`, ch, dm, fixture.Alice, fixture.Now); err != nil {
		t.Fatal(err)
	}
	expire("channel and direct, for ever", 0)
	r, err := alice.UpdateOrganizationChatRetentionWithResponse(ctx, "acme", client.OrgChatRetention{ChannelDays: ptr(1), ThreadDays: ptr(5)})
	want(t, "channel retention", r, err, 200)
	expire("the channel", 1)
	if count(ch) != 0 || count(dm) != 1 {
		t.Fatalf("channel %d, direct %d", count(ch), count(dm))
	}
	er, err := alice.UpdateEnterpriseChatRetentionWithResponse(ctx, "acme", client.EnterpriseChatRetention{DirectDays: ptr(1)})
	want(t, "direct retention", er, err, 200)
	held2 := hold(client.CreateLegalHold{Scope: client.LegalHoldScopeUser, User: ptr("alice")})
	expire("direct, its author held", 0)
	release(held2)
	expire("direct", 1)
	if count(dm) != 0 {
		t.Fatalf("direct %d", count(dm))
	}

	// A hold on a member who never wrote keeps the conversation too.
	dm2 := uuid.New()
	if _, err := super.Exec(ctx, `INSERT INTO conversations (id, kind, enterprise_id, org_id, name, created_at) VALUES
		($1, 'direct', $2, NULL, '', $3)`, dm2, fixture.EnterpriseAcme, fixture.Now); err != nil {
		t.Fatal(err)
	}
	if _, err := super.Exec(ctx, `INSERT INTO conversation_members (conversation_id, principal_id, joined_at) VALUES
		($1, $2, $4), ($1, $3, $4)`, dm2, fixture.Alice, fixture.Dave, fixture.Now); err != nil {
		t.Fatal(err)
	}
	if _, err := super.Exec(ctx, `INSERT INTO chat_messages (conversation_id, author_id, body, pos, created_at) VALUES
		($1, $2, 'to dave', 1, $3)`, dm2, fixture.Alice, fixture.Now); err != nil {
		t.Fatal(err)
	}
	dave := hold(client.CreateLegalHold{Scope: client.LegalHoldScopeUser, User: ptr("dave")})
	expire("direct, a silent member held", 0)
	release(dave)
	expire("direct, released", 1)
}

// A user's purge removes their chat messages and reactions, except where a
// legal hold keeps the conversation.
func TestChatPurge(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	super := h.srv.DB.Super
	bob, alice := h.as(fixture.TokenBob), h.as(fixture.TokenAlice)
	clock := fixture.Now
	w := purge.New(h.srv.DB.App, &gitPurges{}, func() time.Time { return clock })

	iss, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Plan"})
	want(t, "an issue", iss, err, 201)
	m, err := bob.CreateIssueChatMessageWithResponse(ctx, "acme", "widgets", iss.JSON201.Number, nil, client.CreateChatMessage{Body: "bob's"})
	want(t, "bob posts", m, err, 201)
	thread, ch := iss.JSON201.Id, uuid.New()
	// dave writes in the thread (made as if he could) and in a channel, and
	// reacts to bob's message.
	if _, err := super.Exec(ctx, `INSERT INTO conversations (id, kind, enterprise_id, org_id, name, created_at) VALUES ($1, 'channel', $2, $3, 'general', $4)`,
		ch, fixture.EnterpriseAcme, fixture.OrgAcme, fixture.Now); err != nil {
		t.Fatal(err)
	}
	if _, err := super.Exec(ctx, `INSERT INTO chat_messages (conversation_id, author_id, body, pos, created_at) VALUES
		($1, $3, 'dave in the thread', 2, $4), ($2, $3, 'dave in a channel', 1, $4)`, thread, ch, fixture.Dave, fixture.Now); err != nil {
		t.Fatal(err)
	}
	if _, err := super.Exec(ctx, `INSERT INTO chat_reactions (message_id, principal_id, content, created_at) VALUES ($1, $2, 'heart', $3)`,
		m.JSON201.Id, fixture.Dave, fixture.Now); err != nil {
		t.Fatal(err)
	}
	if _, err := super.Exec(ctx, `UPDATE principals SET deleted_at = $2, gitdb_id = 61 WHERE id = $1`, fixture.Dave, fixture.Now); err != nil {
		t.Fatal(err)
	}
	// The repo is held: the thread stays, dave's message and reaction too.
	r, err := alice.CreateLegalHoldWithResponse(ctx, "acme", client.CreateLegalHold{Scope: client.LegalHoldScopeRepo, Org: ptr("acme"),
		Repo: ptr("widgets"), Reason: "Matter"})
	want(t, "hold widgets", r, err, 201)

	clock = fixture.Now.Add(91 * day)
	if c, err := w.PurgeAll(ctx); err != nil || c != (purge.Counts{Principals: 1}) {
		t.Fatalf("purge: %+v %v", c, err)
	}
	var inThread, inChannel, reactions int
	if err := super.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM chat_messages WHERE conversation_id = $1 AND author_id = $3),
		(SELECT count(*) FROM chat_messages WHERE conversation_id = $2),
		(SELECT count(*) FROM chat_reactions WHERE principal_id = $3)`, thread, ch, fixture.Dave).Scan(&inThread, &inChannel, &reactions); err != nil {
		t.Fatal(err)
	}
	if inThread != 1 || inChannel != 0 || reactions != 1 {
		t.Fatalf("after the purge: thread %d, channel %d, reactions %d", inThread, inChannel, reactions)
	}
	if a := h.srv.Last(t); a.Event != "principal.purged" || a.Detail["chat_messages"] != float64(1) || a.Detail["chat_messages_held"] != float64(1) {
		t.Fatalf("audit %+v", a)
	}
	// bob's own message is untouched.
	var bobs int
	if err := super.QueryRow(ctx, `SELECT count(*) FROM chat_messages WHERE author_id = $1`, fixture.Bob).Scan(&bobs); err != nil || bobs != 1 {
		t.Fatalf("bob's: %d %v", bobs, err)
	}
}
