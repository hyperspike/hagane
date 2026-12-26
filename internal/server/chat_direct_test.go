package server_test

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// logins are a conversation's people, sorted.
func logins(ps *[]client.PrincipalRef) []string {
	var out []string
	if ps != nil {
		for _, p := range *ps {
			out = append(out, p.Login)
		}
	}
	slices.Sort(out)
	return out
}

func invitees(c *client.Conversation) []string {
	var out []string
	if c.Invitations != nil {
		for _, i := range *c.Invitations {
			out = append(out, i.Invitee.Login)
		}
	}
	slices.Sort(out)
	return out
}

func bodies(ms []client.ChatMessage) []string {
	var out []string
	for _, m := range ms {
		out = append(out, m.Body)
	}
	return out
}

// Direct conversations (CH3, 00185): only their members read them, the
// org's and the enterprise's owner included; the same people make one
// conversation; who may message you decides between joining and an
// invitation; outside collaborators take part only when an org's owner
// lets them; blocking stops starting, adding and writing and hides the
// blocked person's messages from the blocker; leaving keeps the
// conversation; and a member follows one live.
func TestChatDirect(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	erinID, erinTok := addErin(t, h)
	alice, bob, dave, carol, agent, erin := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave),
		h.as(fixture.TokenCarol), h.as(fixture.TokenAgentBob), h.as(erinTok)
	start := func(c *client.ClientWithResponses, status int, people ...string) *client.Conversation {
		t.Helper()
		r, err := c.StartDirectConversationWithResponse(ctx, client.StartDirectConversation{People: people})
		want(t, "start with "+people[0], r, err, status)
		if r.JSON201 != nil {
			return r.JSON201
		}
		return r.JSON200
	}
	read := func(c *client.ClientWithResponses, id uuid.UUID) []string {
		t.Helper()
		r, err := c.ListConversationMessagesWithResponse(ctx, id, nil)
		want(t, "read", r, err, 200)
		return bodies(r.JSON200.Items)
	}
	post := func(c *client.ClientWithResponses, id uuid.UUID, body string, status int) {
		t.Helper()
		r, err := c.CreateConversationMessageWithResponse(ctx, id, nil, client.CreateChatMessage{Body: body})
		want(t, "post "+body, r, err, status)
	}
	settings := func(c *client.ClientWithResponses, from client.ChatSettingsDirectFrom) {
		t.Helper()
		r, err := c.SetChatSettingsWithResponse(ctx, client.ChatSettings{EnterSends: true, InlineImages: true, DirectFrom: &from})
		want(t, "settings", r, err, 200)
		if val(r.JSON200.DirectFrom) != from {
			t.Fatalf("settings: %s", r.Body)
		}
	}

	// Settings: people who share an org, by default.
	if r, _ := bob.GetChatSettingsWithResponse(ctx); val(r.JSON200.DirectFrom) != client.ChatSettingsDirectFromOrgs {
		t.Fatalf("the default: %s", r.Body)
	}

	// bob and dave share acme: dave is in at once.
	bd := start(bob, 201, "dave")
	if bd.Kind != client.ConversationKindDirect || val(bd.Org) != "" || !slices.Equal(logins(bd.People), []string{"bob", "dave"}) ||
		len(invitees(bd)) != 0 || !bd.ViewerCan.Write || bd.ViewerCan.Manage || bd.ViewerCan.Moderate {
		t.Fatalf("bob and dave: %+v", bd)
	}
	if a := h.srv.Last(t); a.Event != "chat.direct.started" || a.Resource != "conversation:"+bd.Id.String() || a.Detail["kind"] != "direct" {
		t.Fatalf("audit: %+v", a)
	}
	// The same people again, either way round: the same conversation.
	if again := start(bob, 200, "dave", "dave"); again.Id != bd.Id {
		t.Fatalf("bob again: %v, not %v", again.Id, bd.Id)
	}
	if again := start(dave, 200, "bob"); again.Id != bd.Id {
		t.Fatalf("dave to bob: %v, not %v", again.Id, bd.Id)
	}
	post(bob, bd.Id, "lunch?", 201)
	post(dave, bd.Id, "sure", 201)
	if got := read(dave, bd.Id); !slices.Equal(got, []string{"lunch?", "sure"}) {
		t.Fatalf("dave reads: %v", got)
	}

	// Nobody else reads it: not the org's owner, who is the enterprise's
	// too, nor an agent acting for bob, nor another enterprise.
	for who, c := range map[string]*client.ClientWithResponses{"alice, the owner": alice, "agent-bob": agent, "carol": carol, "erin": erin} {
		if r, _ := c.GetConversationWithResponse(ctx, bd.Id); r.StatusCode() != 404 {
			t.Fatalf("%s sees the conversation: %d", who, r.StatusCode())
		}
		if r, _ := c.ListConversationMessagesWithResponse(ctx, bd.Id, nil); r.StatusCode() != 404 {
			t.Fatalf("%s reads it: %d", who, r.StatusCode())
		}
		if r, _ := c.CreateConversationMessageWithResponse(ctx, bd.Id, nil, client.CreateChatMessage{Body: "x"}); r.StatusCode() != 404 {
			t.Fatalf("%s writes in it: %d", who, r.StatusCode())
		}
		// Agents are refused direct conversations' writes outright (x-agent: deny).
		if r, _ := c.AddDirectConversationPersonWithResponse(ctx, bd.Id, client.AddDirectPerson{Login: "alice"}); r.StatusCode() != 404 &&
			!(c == agent && r.StatusCode() == 403) {
			t.Fatalf("%s adds to it: %d", who, r.StatusCode())
		}
		if r, err := c.StreamChat(ctx, &client.StreamChatParams{Conversation: []uuid.UUID{bd.Id}}); err != nil || r.StatusCode != 404 {
			t.Fatalf("%s follows it: %v %v", who, r, err)
		} else {
			r.Body.Close()
		}
	}

	// Who can't be messaged: another enterprise's (not found), agents,
	// yourself alone, too many.
	if r, _ := bob.StartDirectConversationWithResponse(ctx, client.StartDirectConversation{People: []string{"carol"}}); r.StatusCode() != 404 {
		t.Fatalf("bob to carol: %d", r.StatusCode())
	}
	if r, _ := bob.StartDirectConversationWithResponse(ctx, client.StartDirectConversation{People: []string{"agent-bob"}}); r.StatusCode() != 403 {
		t.Fatalf("bob to an agent: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := bob.StartDirectConversationWithResponse(ctx, client.StartDirectConversation{People: []string{"bob"}}); r.StatusCode() != 400 {
		t.Fatalf("bob to himself: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := bob.StartDirectConversationWithResponse(ctx, client.StartDirectConversation{People: []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}}); r.StatusCode() != 400 {
		t.Fatalf("nine others: %d", r.StatusCode())
	}
	if r, _ := agent.StartDirectConversationWithResponse(ctx, client.StartDirectConversation{People: []string{"dave"}}); r.StatusCode() != 403 {
		t.Fatalf("an agent starts one: %d %s", r.StatusCode(), r.Body)
	}
	// A token without chat:write starts nothing.
	tok, err := h.ui(fixture.SessionBob).CreateUserTokenWithResponse(ctx, client.CreateUserToken{Name: "chat-read", Scopes: &[]string{"chat:read"}})
	want(t, "a chat:read token", tok, err, 201)
	if r, _ := h.as(tok.JSON201.Token).StartDirectConversationWithResponse(ctx, client.StartDirectConversation{People: []string{"dave"}}); r.StatusCode() != 403 {
		t.Fatalf("chat:read starts one: %d", r.StatusCode())
	}
	if got := read(h.as(tok.JSON201.Token), bd.Id); len(got) != 2 {
		t.Fatalf("chat:read reads: %v", got)
	}

	// Outside collaborators: erin collaborates on site, outside acme. No
	// direct conversations until an owner lets them.
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO repo_grants (repo_id, principal_id, role_id)
		SELECT $1, $2, r.id FROM roles r WHERE r.enterprise_id IS NULL AND r.level = 'repo' AND r.name = 'write'`, fixture.RepoSite, erinID); err != nil {
		t.Fatal(err)
	}
	if r, _ := erin.StartDirectConversationWithResponse(ctx, client.StartDirectConversation{People: []string{"bob"}}); r.StatusCode() != 403 {
		t.Fatalf("erin starts one: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := bob.StartDirectConversationWithResponse(ctx, client.StartDirectConversation{People: []string{"erin"}}); r.StatusCode() != 403 {
		t.Fatalf("bob to erin: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := bob.UpdateOrganizationChatWithResponse(ctx, "acme", client.OrgChatSettings{Enabled: true, OutsideCollaboratorsDirect: ptr(true)}); r.StatusCode() != 403 {
		t.Fatalf("bob lets them: %d", r.StatusCode())
	}
	oc, err := alice.UpdateOrganizationChatWithResponse(ctx, "acme", client.OrgChatSettings{Enabled: true, OutsideCollaboratorsDirect: ptr(true)})
	want(t, "alice lets them", oc, err, 200)
	if !val(oc.JSON200.OutsideCollaboratorsDirect) {
		t.Fatalf("the org's chat: %s", oc.Body)
	}
	if a := h.srv.Last(t); a.Event != "org.chat.updated" || a.Detail["outside_collaborators_direct"] != true {
		t.Fatalf("audit: %+v", a)
	}
	// Leaving it out changes nothing.
	if r, _ := alice.UpdateOrganizationChatWithResponse(ctx, "acme", client.OrgChatSettings{Enabled: true}); !val(r.JSON200.OutsideCollaboratorsDirect) {
		t.Fatalf("left out: %s", r.Body)
	}
	// erin shares no org with bob: an invitation, which she answers.
	be := start(bob, 201, "erin")
	if !slices.Equal(logins(be.People), []string{"bob"}) || !slices.Equal(invitees(be), []string{"erin"}) {
		t.Fatalf("bob and erin: %+v", be)
	}
	if r, _ := erin.GetConversationWithResponse(ctx, be.Id); r.StatusCode() != 404 {
		t.Fatalf("erin reads before accepting: %d", r.StatusCode())
	}
	post(bob, be.Id, "welcome", 201)
	inv, err := erin.ListDirectInvitationsWithResponse(ctx)
	want(t, "erin's invitations", inv, err, 200)
	if len(inv.JSON200.Items) != 1 || val(inv.JSON200.Items[0].Inviter).Login != "bob" || !slices.Equal(logins(&inv.JSON200.Items[0].People), []string{"bob"}) {
		t.Fatalf("erin's invitations: %s", inv.Body)
	}
	// The same again counts erin as invited: the same conversation.
	if again := start(bob, 200, "erin"); again.Id != be.Id {
		t.Fatalf("bob to erin again: %v", again.Id)
	}
	if r, _ := bob.AnswerDirectInvitationWithResponse(ctx, inv.JSON200.Items[0].Id, client.AnswerDirectInvitation{Accept: true}); r.StatusCode() != 404 {
		t.Fatalf("bob answers erin's: %d", r.StatusCode())
	}
	ans, err := erin.AnswerDirectInvitationWithResponse(ctx, inv.JSON200.Items[0].Id, client.AnswerDirectInvitation{Accept: true})
	want(t, "erin accepts", ans, err, 200)
	if !ans.JSON200.Joined {
		t.Fatalf("accepted: %s", ans.Body)
	}
	if a := h.srv.Last(t); a.Event != "chat.direct.answered" || a.Resource != "conversation:"+be.Id.String() || a.Detail["accepted"] != true {
		t.Fatalf("audit: %+v", a)
	}
	if got := read(erin, be.Id); !slices.Equal(got, []string{"welcome"}) {
		t.Fatalf("erin reads: %v", got)
	}
	if r, _ := erin.AnswerDirectInvitationWithResponse(ctx, inv.JSON200.Items[0].Id, client.AnswerDirectInvitation{Accept: false}); r.StatusCode() != 400 {
		t.Fatalf("answering twice: %d", r.StatusCode())
	}
	// erin lets anyone of the enterprise in at once: dave needs no invitation.
	settings(erin, client.ChatSettingsDirectFromEnterprise)
	if de := start(dave, 201, "erin"); !slices.Equal(logins(de.People), []string{"dave", "erin"}) {
		t.Fatalf("dave and erin: %+v", de)
	}
	// Once the owner says no again, erin reads none of it.
	if r, _ := alice.UpdateOrganizationChatWithResponse(ctx, "acme", client.OrgChatSettings{Enabled: true, OutsideCollaboratorsDirect: ptr(false)}); r.StatusCode() != 200 {
		t.Fatalf("alice stops them: %d", r.StatusCode())
	}
	if r, _ := erin.GetConversationWithResponse(ctx, be.Id); r.StatusCode() != 404 {
		t.Fatalf("erin reads, no longer let: %d", r.StatusCode())
	}
	if lc, _ := erin.ListUserConversationsWithResponse(ctx, nil); len(lc.JSON200.Items) != 0 {
		t.Fatalf("erin's list: %s", lc.Body)
	}

	// Nobody new: dave is invited, even by people of his org.
	settings(dave, client.ChatSettingsDirectFromNobody)
	group := start(bob, 201, "dave", "alice")
	if !slices.Equal(logins(group.People), []string{"alice", "bob"}) || !slices.Equal(invitees(group), []string{"dave"}) {
		t.Fatalf("the group: %+v", group)
	}
	// dave declines; bob invites him again by adding him, and withdraws it.
	di, _ := dave.ListDirectInvitationsWithResponse(ctx)
	if len(di.JSON200.Items) != 1 || !slices.Equal(logins(&di.JSON200.Items[0].People), []string{"alice", "bob"}) {
		t.Fatalf("dave's invitations: %s", di.Body)
	}
	// CH2's list of invitations has it too, and its decline answers it.
	all, err := dave.ListChatInvitationsWithResponse(ctx)
	want(t, "dave's invitations of every kind", all, err, 200)
	if len(all.JSON200.Items) != 1 || all.JSON200.Items[0].Id != di.JSON200.Items[0].Id || val(all.JSON200.Items[0].Kind) != client.ChatInvitationKindDirect {
		t.Fatalf("listChatInvitations: %s", all.Body)
	}
	if r, _ := dave.DeclineChatInvitationWithResponse(ctx, di.JSON200.Items[0].Id); r.StatusCode() != 200 {
		t.Fatalf("dave declines: %d %s", r.StatusCode(), r.Body)
	}
	if g, _ := bob.GetConversationWithResponse(ctx, group.Id); len(invitees(g.JSON200)) != 0 {
		t.Fatalf("declined, still pending: %s", g.Body)
	}
	add, err := alice.AddDirectConversationPersonWithResponse(ctx, group.Id, client.AddDirectPerson{Login: "dave"})
	want(t, "alice adds dave", add, err, 200)
	if add.JSON200.Joined || add.JSON200.InvitationId == nil {
		t.Fatalf("added: %s", add.Body)
	}
	if a := h.srv.Last(t); a.Event != "chat.direct.added" || a.Detail["joined"] != false {
		t.Fatalf("audit: %+v", a)
	}
	if r, _ := alice.AddDirectConversationPersonWithResponse(ctx, group.Id, client.AddDirectPerson{Login: "bob"}); r.StatusCode() != 400 {
		t.Fatalf("adding a member: %d", r.StatusCode())
	}
	if r, _ := bob.WithdrawDirectInvitationWithResponse(ctx, *add.JSON200.InvitationId); r.StatusCode() != 404 {
		t.Fatalf("bob withdraws alice's: %d", r.StatusCode())
	}
	if r, _ := alice.WithdrawDirectInvitationWithResponse(ctx, *add.JSON200.InvitationId); r.StatusCode() != 204 {
		t.Fatalf("alice withdraws: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := alice.WithdrawDirectInvitationWithResponse(ctx, *add.JSON200.InvitationId); r.StatusCode() != 400 {
		t.Fatalf("withdrawing twice: %d", r.StatusCode())
	}
	if r, _ := dave.ListDirectInvitationsWithResponse(ctx); len(r.JSON200.Items) != 0 {
		t.Fatalf("withdrawn, still listed: %s", r.Body)
	}
	settings(dave, client.ChatSettingsDirectFromOrgs)
	if r, _ := alice.AddDirectConversationPersonWithResponse(ctx, group.Id, client.AddDirectPerson{Login: "dave"}); r.StatusCode() != 200 || !r.JSON200.Joined {
		t.Fatalf("alice adds dave at once: %d %s", r.StatusCode(), r.Body)
	}
	post(alice, group.Id, "from alice", 201)
	post(bob, group.Id, "from bob", 201)

	// Blocking. An invitation from bob to dave is pending first.
	settings(dave, client.ChatSettingsDirectFromNobody)
	ab := start(alice, 201, "bob")
	if r, _ := bob.AddDirectConversationPersonWithResponse(ctx, ab.Id, client.AddDirectPerson{Login: "dave"}); r.StatusCode() != 200 || r.JSON200.Joined {
		t.Fatalf("bob invites dave: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := dave.BlockUserWithResponse(ctx, "carol"); r.StatusCode() != 404 {
		t.Fatalf("blocking another enterprise's: %d", r.StatusCode())
	}
	if r, _ := dave.BlockUserWithResponse(ctx, "dave"); r.StatusCode() != 400 {
		t.Fatalf("blocking yourself: %d", r.StatusCode())
	}
	if r, _ := dave.BlockUserWithResponse(ctx, "bob"); r.StatusCode() != 204 {
		t.Fatalf("dave blocks bob: %d %s", r.StatusCode(), r.Body)
	}
	if a := h.srv.Last(t); a.Event != "user.block.added" || a.Detail["changed"] != true {
		t.Fatalf("audit: %+v", a)
	}
	if r, _ := dave.BlockUserWithResponse(ctx, "bob"); r.StatusCode() != 204 {
		t.Fatalf("blocking again: %d", r.StatusCode())
	}
	bl, err := dave.ListChatBlocksWithResponse(ctx)
	want(t, "dave's blocks", bl, err, 200)
	if len(bl.JSON200.Items) != 1 || bl.JSON200.Items[0].User.Login != "bob" {
		t.Fatalf("dave's blocks: %s", bl.Body)
	}
	if r, _ := bob.ListChatBlocksWithResponse(ctx); len(r.JSON200.Items) != 0 {
		t.Fatalf("bob sees dave's blocks: %s", r.Body)
	}
	// bob's invitation is dropped, unseen.
	if r, _ := dave.ListDirectInvitationsWithResponse(ctx); len(r.JSON200.Items) != 0 {
		t.Fatalf("a blocked person's invitation: %s", r.Body)
	}
	// Neither starts with the other, nor adds the other.
	if r, _ := bob.StartDirectConversationWithResponse(ctx, client.StartDirectConversation{People: []string{"dave"}}); r.StatusCode() != 403 {
		t.Fatalf("bob starts with dave: %d", r.StatusCode())
	}
	if r, _ := dave.StartDirectConversationWithResponse(ctx, client.StartDirectConversation{People: []string{"bob", "alice"}}); r.StatusCode() != 403 {
		t.Fatalf("dave starts with bob: %d", r.StatusCode())
	}
	if g, _ := alice.GetConversationWithResponse(ctx, ab.Id); len(invitees(g.JSON200)) != 0 {
		t.Fatalf("bob's invitation of dave stays: %s", g.Body)
	}
	if r, _ := bob.AddDirectConversationPersonWithResponse(ctx, ab.Id, client.AddDirectPerson{Login: "dave"}); r.StatusCode() != 403 {
		t.Fatalf("bob adds dave: %d", r.StatusCode())
	}
	if r, _ := alice.AddDirectConversationPersonWithResponse(ctx, ab.Id, client.AddDirectPerson{Login: "dave"}); r.StatusCode() != 403 {
		t.Fatalf("alice adds dave beside bob: %d", r.StatusCode())
	}
	// bob writes nowhere dave is; dave doesn't see what bob wrote there.
	post(bob, bd.Id, "x", 403)
	post(bob, group.Id, "x", 403)
	if g, _ := bob.GetConversationWithResponse(ctx, group.Id); g.JSON200.ViewerCan.Write {
		t.Fatalf("bob can write in the group: %s", g.Body)
	}
	if got := read(dave, bd.Id); !slices.Equal(got, []string{"sure"}) {
		t.Fatalf("dave reads bob and him: %v", got)
	}
	if got := read(dave, group.Id); !slices.Equal(got, []string{"from alice"}) {
		t.Fatalf("dave reads the group: %v", got)
	}
	if got := read(alice, group.Id); !slices.Equal(got, []string{"from alice", "from bob"}) {
		t.Fatalf("alice reads the group: %v", got)
	}
	if got := read(bob, bd.Id); !slices.Equal(got, []string{"lunch?", "sure"}) {
		t.Fatalf("bob reads his own: %v", got)
	}
	post(dave, bd.Id, "still here", 201)

	// Following: dave hears the group's history from the start, without
	// bob's, and alice's next message as it comes.
	feed, stop := context.WithCancel(ctx)
	defer stop()
	go h.srv.RunChatFeed(feed)
	from0, _ := json.Marshal(map[uuid.UUID]int64{group.Id: 0})
	sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cursor := client.CursorParam(base64.RawURLEncoding.EncodeToString(from0))
	sr, err := dave.StreamChat(sctx, &client.StreamChatParams{Conversation: []uuid.UUID{group.Id}, Cursor: &cursor})
	if err != nil || sr.StatusCode != 200 {
		t.Fatalf("follow: %v %v", sr, err)
	}
	defer sr.Body.Close()
	lines := bufio.NewScanner(sr.Body)
	var heard []string
	for len(heard) < 2 {
		if !lines.Scan() {
			t.Fatalf("the stream ended: %v (heard %v)", lines.Err(), heard)
		}
		var e client.ChatEvent
		if err := json.Unmarshal(lines.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		if e.Type == client.ChatEventTypeMessage {
			heard = append(heard, e.Message.Body)
			if len(heard) == 1 {
				post(alice, group.Id, "live", 201)
			}
		}
	}
	if !slices.Equal(heard, []string{"from alice", "live"}) {
		t.Fatalf("dave heard %v", heard)
	}
	cancel()

	// Unblocked: bob writes again, and dave sees him.
	if r, _ := dave.UnblockUserWithResponse(ctx, "bob"); r.StatusCode() != 204 {
		t.Fatalf("unblock: %d", r.StatusCode())
	}
	post(bob, bd.Id, "back", 201)
	if got := read(dave, bd.Id); !slices.Equal(got, []string{"lunch?", "sure", "still here", "back"}) {
		t.Fatalf("dave reads, unblocked: %v", got)
	}

	// Your conversations list the direct ones with their people.
	lc, err := bob.ListUserConversationsWithResponse(ctx, nil)
	want(t, "bob's conversations", lc, err, 200)
	var found bool
	for _, c := range lc.JSON200.Items {
		if c.Id == bd.Id {
			found = slices.Equal(logins(c.People), []string{"bob", "dave"}) && c.ViewerCan.Write
		}
	}
	if !found {
		t.Fatalf("bob's list: %s", lc.Body)
	}

	// Leaving: dave goes, and reads it no more; when bob goes too the
	// conversation stays, for retention and holds.
	if r, _ := dave.LeaveDirectConversationWithResponse(ctx, bd.Id); r.StatusCode() != 204 {
		t.Fatalf("dave leaves: %d %s", r.StatusCode(), r.Body)
	}
	if a := h.srv.Last(t); a.Event != "chat.direct.left" || a.Resource != "conversation:"+bd.Id.String() {
		t.Fatalf("audit: %+v", a)
	}
	if r, _ := dave.GetConversationWithResponse(ctx, bd.Id); r.StatusCode() != 404 {
		t.Fatalf("dave reads after leaving: %d", r.StatusCode())
	}
	if g, _ := bob.GetConversationWithResponse(ctx, bd.Id); !slices.Equal(logins(g.JSON200.People), []string{"bob"}) {
		t.Fatalf("after dave left: %s", g.Body)
	}
	// Starting with dave again makes a new one: the old has only bob.
	settings(dave, client.ChatSettingsDirectFromOrgs)
	if again := start(bob, 201, "dave"); again.Id == bd.Id {
		t.Fatal("a conversation dave left was found again")
	}
	if r, _ := bob.LeaveDirectConversationWithResponse(ctx, bd.Id); r.StatusCode() != 204 {
		t.Fatalf("bob leaves: %d", r.StatusCode())
	}
	var msgs, gone int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT (SELECT count(*) FROM chat_messages WHERE conversation_id = $1),
		(SELECT count(*) FROM conversation_departures WHERE conversation_id = $1)`, bd.Id).Scan(&msgs, &gone); err != nil {
		t.Fatal(err)
	}
	if msgs != 4 || gone != 2 {
		t.Fatalf("after everyone left: %d messages, %d departures", msgs, gone)
	}
	var people int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM hagane_chat_people($1)`, bd.Id).Scan(&people); err != nil || people != 2 {
		t.Fatalf("hagane_chat_people: %d %v", people, err)
	}
	if r, _ := bob.GetConversationWithResponse(ctx, bd.Id); r.StatusCode() != 404 {
		t.Fatalf("bob reads after leaving: %d", r.StatusCode())
	}
}
