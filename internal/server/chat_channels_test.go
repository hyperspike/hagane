package server_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// Channels (CH2, 00184): members create them; open ones are joined, private
// ones by invitation; channel admins manage, the org's owners archive and
// delete without reading a private one; team channels are their team's,
// nested teams included; every write is audited.
func TestChatChannels(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, erinTok := addErin(t, h)
	bob, dave, agent, carol, alice := h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenAgentBob), h.as(fixture.TokenCarol), h.as(fixture.TokenAlice)
	erin := h.as(erinTok)
	audit := func(event string, id uuid.UUID) {
		t.Helper()
		if a := h.srv.Last(t); a.Event != event || a.Resource != "conversation:"+id.String() {
			t.Fatalf("audit, want %s: %+v", event, a)
		}
	}
	member := func(c *client.ClientWithResponses, id uuid.UUID, login string, role client.SetConversationMemberRole) int {
		t.Helper()
		r, err := c.SetConversationMemberWithResponse(ctx, id, login, client.SetConversationMember{Role: &role})
		if err != nil {
			t.Fatal(err)
		}
		return r.StatusCode()
	}

	// Creating: members may; names are the org's.
	gc, err := bob.CreateOrgChannelWithResponse(ctx, "acme", client.CreateChannel{Name: "general", Topic: ptr("Anything")})
	want(t, "bob creates general", gc, err, 201)
	general := gc.JSON201.Id
	if gc.JSON201.Kind != client.ConversationKindChannel || val(gc.JSON201.Role) != client.ConversationRoleAdmin || !gc.JSON201.ViewerCan.Manage ||
		val(gc.JSON201.Org) != "acme" || gc.JSON201.Private {
		t.Fatalf("general: %s", gc.Body)
	}
	audit("chat.channel.created", general)
	if r, _ := dave.CreateOrgChannelWithResponse(ctx, "acme", client.CreateChannel{Name: "general"}); r.StatusCode() != 409 {
		t.Fatalf("a name taken: %d", r.StatusCode())
	}
	if r, _ := dave.CreateOrgChannelWithResponse(ctx, "acme", client.CreateChannel{Name: "Bad Name"}); r.StatusCode() != 400 {
		t.Fatalf("a bad name: %d", r.StatusCode())
	}
	for who, c := range map[string]*client.ClientWithResponses{"erin, outside the org": erin, "carol": carol, "agent-bob": agent} {
		if r, _ := c.CreateOrgChannelWithResponse(ctx, "acme", client.CreateChannel{Name: "mine"}); r.StatusCode() != 403 && r.StatusCode() != 404 {
			t.Fatalf("%s creates a channel: %d", who, r.StatusCode())
		}
	}
	tok, err := h.ui(fixture.SessionBob).CreateUserTokenWithResponse(ctx, client.CreateUserToken{Name: "chat-reader", Scopes: &[]string{"chat:read"}})
	want(t, "a chat:read token", tok, err, 201)
	if r, _ := h.as(tok.JSON201.Token).CreateOrgChannelWithResponse(ctx, "acme", client.CreateChannel{Name: "mine"}); r.StatusCode() != 403 {
		t.Fatalf("chat:read creates: %d", r.StatusCode())
	}
	if r, _ := h.as(tok.JSON201.Token).GetConversationWithResponse(ctx, general); r.StatusCode() != 200 {
		t.Fatalf("chat:read reads: %d", r.StatusCode())
	}
	if r, _ := h.as(tok.JSON201.Token).CreateConversationMessageWithResponse(ctx, general, nil, client.CreateChatMessage{Body: "x"}); r.StatusCode() != 403 {
		t.Fatalf("chat:read writes: %d", r.StatusCode())
	}

	// Joining an open channel, and its admins adding people.
	if s := member(dave, general, "dave", client.SetConversationMemberRoleMember); s != 200 {
		t.Fatalf("dave joins: %d", s)
	}
	audit("chat.member.set", general)
	if s := member(dave, general, "alice", client.SetConversationMemberRoleMember); s != 403 {
		t.Fatalf("dave adds alice: %d", s)
	}
	if s := member(dave, general, "dave", client.SetConversationMemberRoleAdmin); s != 403 {
		t.Fatalf("dave makes himself admin: %d", s)
	}
	if s := member(bob, general, "erin", client.SetConversationMemberRoleMember); s != 400 {
		t.Fatalf("bob adds erin, outside the org: %d", s)
	}
	if s := member(bob, general, "alice", client.SetConversationMemberRoleMember); s != 200 {
		t.Fatalf("bob adds alice: %d", s)
	}
	ms, err := dave.ListConversationMembersWithResponse(ctx, general)
	want(t, "general's members", ms, err, 200)
	if len(ms.JSON200.Items) != 3 || ms.JSON200.Items[0].Principal.Login != "bob" || ms.JSON200.Items[0].Role != client.ConversationMemberRoleAdmin {
		t.Fatalf("members: %s", ms.Body)
	}
	if lc, _ := dave.ListUserConversationsWithResponse(ctx, nil); len(lc.JSON200.Items) != 1 || lc.JSON200.Items[0].Id != general {
		t.Fatalf("dave's list: %s", lc.Body)
	}
	if r, _ := dave.RemoveConversationMemberWithResponse(ctx, general, "alice"); r.StatusCode() != 403 {
		t.Fatalf("dave removes alice: %d", r.StatusCode())
	}
	if r, _ := dave.RemoveConversationMemberWithResponse(ctx, general, "dave"); r.StatusCode() != 204 {
		t.Fatalf("dave leaves: %d", r.StatusCode())
	}
	audit("chat.member.removed", general)

	// Moderation: the channel's admins delete others' messages.
	dm, err := dave.CreateConversationMessageWithResponse(ctx, general, nil, client.CreateChatMessage{Body: "Lunch?"})
	want(t, "dave writes, not a member", dm, err, 201)
	bm, err := bob.CreateConversationMessageWithResponse(ctx, general, nil, client.CreateChatMessage{Body: "Noon"})
	want(t, "bob writes", bm, err, 201)
	if r, _ := dave.DeleteConversationMessageWithResponse(ctx, general, bm.JSON201.Id); r.StatusCode() != 403 {
		t.Fatalf("dave deletes bob's: %d", r.StatusCode())
	}
	if r, _ := bob.DeleteConversationMessageWithResponse(ctx, general, dm.JSON201.Id); r.StatusCode() != 204 {
		t.Fatalf("bob moderates: %d", r.StatusCode())
	}

	// Settings: the channel's managers.
	if r, _ := dave.UpdateConversationWithResponse(ctx, general, client.UpdateConversation{Topic: ptr("mine")}); r.StatusCode() != 403 {
		t.Fatalf("dave sets the topic: %d", r.StatusCode())
	}
	up, err := bob.UpdateConversationWithResponse(ctx, general, client.UpdateConversation{Name: ptr("town-square"), Repository: ptr("widgets")})
	want(t, "bob renames", up, err, 200)
	if up.JSON200.Name != "town-square" || val(up.JSON200.Repository) != "acme/widgets" || up.JSON200.Topic != "Anything" {
		t.Fatalf("renamed: %s", up.Body)
	}
	if a := h.srv.Last(t); a.Event != "chat.channel.updated" || a.Detail["was_name"] != "general" {
		t.Fatalf("audit: %+v", a)
	}
	if r, _ := bob.UpdateConversationWithResponse(ctx, general, client.UpdateConversation{Repository: ptr("nope")}); r.StatusCode() != 400 {
		t.Fatalf("an unknown repo: %d", r.StatusCode())
	}

	// A private channel: by invitation.
	pc, err := bob.CreateOrgChannelWithResponse(ctx, "acme", client.CreateChannel{Name: "core", Private: ptr(true)})
	want(t, "bob creates core", pc, err, 201)
	core := pc.JSON201.Id
	if r, _ := dave.GetConversationWithResponse(ctx, core); r.StatusCode() != 404 {
		t.Fatalf("dave sees core: %d", r.StatusCode())
	}
	if s := member(bob, core, "dave", client.SetConversationMemberRoleMember); s != 400 {
		t.Fatalf("adding to a private channel without inviting: %d", s)
	}
	if s := member(dave, core, "dave", client.SetConversationMemberRoleMember); s != 404 {
		t.Fatalf("dave joins core: %d", s)
	}
	if r, _ := bob.CreateConversationInvitationWithResponse(ctx, core, client.CreateChatInvitation{Login: "erin"}); r.StatusCode() != 400 {
		t.Fatalf("inviting erin, outside the org: %d", r.StatusCode())
	}
	inv, err := bob.CreateConversationInvitationWithResponse(ctx, core, client.CreateChatInvitation{Login: "dave"})
	want(t, "bob invites dave", inv, err, 201)
	if inv.JSON201.State != client.ChatInvitationPending || val(inv.JSON201.Invitee).Login != "dave" {
		t.Fatalf("the invitation: %s", inv.Body)
	}
	audit("chat.invitation.created", core)
	again, err := bob.CreateConversationInvitationWithResponse(ctx, core, client.CreateChatInvitation{Login: "dave"})
	want(t, "inviting again", again, err, 201)
	if again.JSON201.Id != inv.JSON201.Id {
		t.Fatalf("a second pending invitation: %s", again.Body)
	}
	mine, err := dave.ListChatInvitationsWithResponse(ctx)
	want(t, "dave's invitations", mine, err, 200)
	if len(mine.JSON200.Items) != 1 || val(mine.JSON200.Items[0].Name) != "core" || val(mine.JSON200.Items[0].Org) != "acme" ||
		val(mine.JSON200.Items[0].Inviter).Login != "bob" {
		t.Fatalf("dave's invitations: %s", mine.Body)
	}
	if r, _ := alice.AcceptChatInvitationWithResponse(ctx, inv.JSON201.Id); r.StatusCode() != 404 {
		t.Fatalf("alice accepts dave's: %d", r.StatusCode())
	}
	dc, err := dave.DeclineChatInvitationWithResponse(ctx, inv.JSON201.Id)
	want(t, "dave declines", dc, err, 200)
	if dc.JSON200.State != client.ChatInvitationDeclined {
		t.Fatalf("declined: %s", dc.Body)
	}
	if li, _ := bob.ListConversationInvitationsWithResponse(ctx, core); len(li.JSON200.Items) != 1 || li.JSON200.Items[0].State != client.ChatInvitationNotAccepted {
		t.Fatalf("what bob sees of it: %s", li.Body)
	}
	if r, _ := dave.AcceptChatInvitationWithResponse(ctx, inv.JSON201.Id); r.StatusCode() != 400 {
		t.Fatalf("accepting a declined one: %d", r.StatusCode())
	}
	inv, err = bob.CreateConversationInvitationWithResponse(ctx, core, client.CreateChatInvitation{Login: "dave"})
	want(t, "bob invites again", inv, err, 201)
	if r, _ := dave.WithdrawConversationInvitationWithResponse(ctx, core, inv.JSON201.Id); r.StatusCode() != 404 {
		t.Fatalf("dave withdraws: %d", r.StatusCode())
	}
	if r, _ := bob.WithdrawConversationInvitationWithResponse(ctx, core, inv.JSON201.Id); r.StatusCode() != 204 {
		t.Fatalf("bob withdraws: %d", r.StatusCode())
	}
	audit("chat.invitation.withdrawn", core)
	if l, _ := dave.ListChatInvitationsWithResponse(ctx); len(l.JSON200.Items) != 0 {
		t.Fatalf("a withdrawn invitation: %s", l.Body)
	}
	inv, err = bob.CreateConversationInvitationWithResponse(ctx, core, client.CreateChatInvitation{Login: "dave"})
	want(t, "bob invites a third time", inv, err, 201)
	ac, err := dave.AcceptChatInvitationWithResponse(ctx, inv.JSON201.Id)
	want(t, "dave accepts", ac, err, 200)
	audit("chat.invitation.accepted", core)
	if g, _ := dave.GetConversationWithResponse(ctx, core); g.StatusCode() != 200 || !g.JSON200.ViewerCan.Write || val(g.JSON200.Role) != client.ConversationRoleMember {
		t.Fatalf("dave in core: %d %s", g.StatusCode(), g.Body)
	}
	if r, _ := dave.CreateConversationInvitationWithResponse(ctx, core, client.CreateChatInvitation{Login: "alice"}); r.StatusCode() != 403 {
		t.Fatalf("a member invites: %d", r.StatusCode())
	}
	if s := member(bob, core, "dave", client.SetConversationMemberRoleAdmin); s != 200 {
		t.Fatalf("bob makes dave an admin: %d", s)
	}
	if _, err := bob.CreateConversationMessageWithResponse(ctx, core, nil, client.CreateChatMessage{Body: "for core only"}); err != nil {
		t.Fatal(err)
	}

	// The org's owner manages core without reading it.
	lo, err := alice.ListOrgChannelsWithResponse(ctx, "acme")
	want(t, "alice lists acme's channels", lo, err, 200)
	var seen client.Conversation
	for _, c := range lo.JSON200.Items {
		if c.Id == core {
			seen = c
		}
	}
	if seen.Id != core || seen.ViewerCan.Read || !seen.ViewerCan.Manage || seen.LastPos != 0 {
		t.Fatalf("core for alice: %s", lo.Body)
	}
	if r, _ := alice.CreateConversationInvitationWithResponse(ctx, core, client.CreateChatInvitation{Login: "alice"}); r.StatusCode() != 403 {
		t.Fatalf("alice invites herself: %d", r.StatusCode())
	}
	if s := member(alice, core, "alice", client.SetConversationMemberRoleMember); s != 403 {
		t.Fatalf("alice joins core: %d", s)
	}
	if r, _ := alice.UpdateConversationWithResponse(ctx, core, client.UpdateConversation{Private: ptr(false)}); r.StatusCode() != 403 {
		t.Fatalf("alice opens core: %d", r.StatusCode())
	}
	if r, _ := alice.ListConversationMembersWithResponse(ctx, core); r.StatusCode() != 403 {
		t.Fatalf("alice lists core's members: %d", r.StatusCode())
	}
	if r, _ := alice.ListConversationInvitationsWithResponse(ctx, core); r.StatusCode() != 403 {
		t.Fatalf("alice lists core's invitations: %d", r.StatusCode())
	}
	ar, err := alice.UpdateConversationWithResponse(ctx, core, client.UpdateConversation{Archived: ptr(true)})
	want(t, "alice archives core", ar, err, 200)
	if !ar.JSON200.Archived || ar.JSON200.ViewerCan.Read || ar.JSON200.LastPos != 0 {
		t.Fatalf("archived, for alice: %s", ar.Body)
	}
	if r, _ := bob.CreateConversationMessageWithResponse(ctx, core, nil, client.CreateChatMessage{Body: "x"}); r.StatusCode() != 409 {
		t.Fatalf("writing in archived core: %d", r.StatusCode())
	}
	if r, _ := bob.ListConversationMessagesWithResponse(ctx, core, nil); r.StatusCode() != 200 || len(r.JSON200.Items) != 1 {
		t.Fatalf("reading archived core: %d", r.StatusCode())
	}
	if r, _ := bob.CreateConversationInvitationWithResponse(ctx, core, client.CreateChatInvitation{Login: "alice"}); r.StatusCode() != 400 {
		t.Fatalf("inviting to an archived channel: %d", r.StatusCode())
	}
	if r, _ := dave.DeleteConversationWithResponse(ctx, general); r.StatusCode() != 403 {
		t.Fatalf("dave deletes general: %d", r.StatusCode())
	}
	if r, _ := alice.DeleteConversationWithResponse(ctx, core); r.StatusCode() != 204 {
		t.Fatalf("alice deletes core: %d", r.StatusCode())
	}
	audit("chat.channel.deleted", core)
	if r, _ := bob.GetConversationWithResponse(ctx, core); r.StatusCode() != 404 {
		t.Fatalf("a deleted channel: %d", r.StatusCode())
	}
	if lc, _ := dave.ListUserConversationsWithResponse(ctx, nil); len(lc.JSON200.Items) != 0 {
		t.Fatalf("dave's list after core went: %s", lc.Body)
	}

	// A team's channel: the team's, nested teams included.
	for _, tm := range []client.CreateTeam{{Name: "Platform"}, {Name: "Infra", Parent: ptr("platform")}} {
		r, err := alice.CreateTeamWithResponse(ctx, "acme", tm)
		want(t, "a team", r, err, 201)
	}
	if r, err := alice.AddTeamMemberWithResponse(ctx, "acme", "platform", "dave", client.SetTeamMember{}); err != nil || r.StatusCode() != 204 {
		t.Fatalf("dave in platform: %v", err)
	}
	if r, err := alice.AddTeamMemberWithResponse(ctx, "acme", "infra", "erin", client.SetTeamMember{}); err != nil || r.StatusCode() != 204 {
		t.Fatalf("erin in infra: %v", err)
	}
	if r, _ := bob.CreateOrgChannelWithResponse(ctx, "acme", client.CreateChannel{Name: "platform", Team: ptr("platform")}); r.StatusCode() != 403 {
		t.Fatalf("bob, not of the team, creates its channel: %d", r.StatusCode())
	}
	tc, err := dave.CreateOrgChannelWithResponse(ctx, "acme", client.CreateChannel{Name: "platform", Team: ptr("platform")})
	want(t, "dave creates platform's channel", tc, err, 201)
	if val(tc.JSON201.Team) != "platform" {
		t.Fatalf("the team's channel: %s", tc.Body)
	}
	team := tc.JSON201.Id
	if r, _ := bob.GetConversationWithResponse(ctx, team); r.StatusCode() != 404 {
		t.Fatalf("bob sees platform's channel: %d", r.StatusCode())
	}
	if r, _ := erin.CreateConversationMessageWithResponse(ctx, team, nil, client.CreateChatMessage{Body: "from infra"}); r.StatusCode() != 201 {
		t.Fatalf("erin, of a nested team, writes: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := alice.GetConversationWithResponse(ctx, team); r.StatusCode() != 200 || r.JSON200.ViewerCan.Read || !r.JSON200.ViewerCan.Manage {
		t.Fatalf("alice, the owner, on platform's channel: %d %s", r.StatusCode(), r.Body)
	}
	lb, _ := bob.ListOrgChannelsWithResponse(ctx, "acme")
	if len(lb.JSON200.Items) != 1 || lb.JSON200.Items[0].Id != general || !lb.JSON200.Items[0].ViewerCan.Manage {
		t.Fatalf("bob's view of acme's channels: %s", lb.Body)
	}
	le, _ := erin.ListOrgChannelsWithResponse(ctx, "acme")
	if len(le.JSON200.Items) != 2 || !le.JSON200.Items[0].ViewerCan.Join {
		t.Fatalf("erin's view of acme's channels: %s", le.Body)
	}
	if r, _ := carol.ListOrgChannelsWithResponse(ctx, "acme"); r.StatusCode() == 200 && len(r.JSON200.Items) != 0 {
		t.Fatalf("carol lists acme's channels: %s", r.Body)
	}

	// Chat off hides them all.
	if r, _ := alice.UpdateOrganizationChatWithResponse(ctx, "acme", client.OrgChatSettings{Enabled: false}); r.StatusCode() != 200 {
		t.Fatalf("chat off: %d", r.StatusCode())
	}
	if l, _ := alice.ListOrgChannelsWithResponse(ctx, "acme"); len(l.JSON200.Items) != 0 {
		t.Fatalf("channels with chat off: %s", l.Body)
	}
	if r, _ := bob.CreateOrgChannelWithResponse(ctx, "acme", client.CreateChannel{Name: "later"}); r.StatusCode() != 403 {
		t.Fatalf("creating with chat off: %d", r.StatusCode())
	}
}
