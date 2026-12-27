package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestChatHaganeConversation: CH4 part two, slice 1 (00221). Your Hagane
// conversation is your inbox's entries whose reason you route to chat, the
// personal ones by default; a change to your inbox tells your sync socket.
func TestChatHaganeConversation(t *testing.T) {
	t.Parallel()
	h := newInboxHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	feed, stop := context.WithCancel(ctx)
	defer stop()
	go h.srv.RunChatFeed(feed)

	// bob's sync socket, following nothing.
	url := "ws" + strings.TrimPrefix(h.ts.URL, "http") + "/api/ui/sync"
	hd := http.Header{}
	hd.Set("Cookie", "__Host-session="+fixture.SessionBob)
	hd.Set("Origin", h.ts.URL)
	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: hd})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()

	route := client.ListNotificationsParamsRouteRouteChat
	chat := func() []string {
		t.Helper()
		h.notify()
		r, err := bob.ListNotificationsWithResponse(ctx, &client.ListNotificationsParams{Route: &route})
		want(t, "bob's Hagane conversation", r, err, 200)
		out := []string{}
		for _, n := range r.JSON200.Items {
			out = append(out, string(n.Reason))
		}
		return out
	}

	// bob is named in one issue, and hears of another he opened.
	mine := h.issue(bob, "widgets", "Bob's", "")
	h.issue(alice, "widgets", "Named", "@bob have a look")
	h.comment(alice, "widgets", mine, "seen it")
	if got := chat(); !slices.Equal(got, []string{"mention"}) {
		t.Errorf("the default routes: %v", got)
	}
	if got := h.list(bob, client.ListInbox); len(got) != 2 {
		t.Errorf("the inbox has both: %d", len(got))
	}
	cr := client.CountNotificationsParamsRouteRouteChat
	c, err := bob.CountNotificationsWithResponse(ctx, &client.CountNotificationsParams{Route: &cr})
	want(t, "count", c, err, 200)
	if c.JSON200.Unread != 1 {
		t.Errorf("bob's Hagane conversation counts %d unread", c.JSON200.Unread)
	}

	// The socket heard of it.
	rctx, done := context.WithTimeout(ctx, 10*time.Second)
	defer done()
	_, b, err := conn.Read(rctx)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil || m["type"] != "inbox" {
		t.Errorf("the socket: %s %v", b, err)
	}

	// bob routes what he opened instead.
	s, err := bob.GetChatSettingsWithResponse(ctx)
	want(t, "settings", s, err, 200)
	if got := deref(s.JSON200.ChatReasons); len(got) != 6 || !slices.Contains(got, client.ReasonAccess) {
		t.Errorf("the default chat reasons: %v", got)
	}
	set := *s.JSON200
	set.ChatReasons = &[]client.NotificationReason{client.ReasonAuthor, client.ReasonAuthor}
	u, err := bob.SetChatSettingsWithResponse(ctx, set)
	want(t, "route author", u, err, 200)
	if got := deref(u.JSON200.ChatReasons); !slices.Equal(got, []client.NotificationReason{client.ReasonAuthor}) {
		t.Errorf("the saved chat reasons: %v", got)
	}
	if got := chat(); !slices.Equal(got, []string{"author"}) {
		t.Errorf("routing author: %v", got)
	}
	set.ChatReasons = &[]client.NotificationReason{}
	u, err = bob.SetChatSettingsWithResponse(ctx, set)
	want(t, "route nothing", u, err, 200)
	if got := chat(); len(got) != 0 {
		t.Errorf("routing nothing: %v", got)
	}
	bad := client.ListNotificationsParamsRoute("email")
	if r, _ := bob.ListNotificationsWithResponse(ctx, &client.ListNotificationsParams{Route: &bad}); r.StatusCode() != 400 {
		t.Errorf("route email: %d", r.StatusCode())
	}
}

// TestAccessAnnouncements: CH4 part two, slice 2 (00222). Being added to an
// org, a team or a repo, or made the human an agent acts for, is an inbox
// entry with reason access, in your Hagane conversation by default; losing
// the access takes it away, and access you gave yourself says nothing.
func TestAccessAnnouncements(t *testing.T) {
	t.Parallel()
	h := newInboxHarness(t)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	access := func(c *client.ClientWithResponses) []string {
		t.Helper()
		out := []string{}
		for _, n := range h.list(c, client.ListInbox) {
			if n.Subject == client.SubjectAccess {
				out = append(out, string(deref(n.AccessKind))+" "+deref(n.AccessName)+" "+n.Event+" by "+n.Actor.Login)
			}
		}
		slices.Sort(out)
		return out
	}

	// dave leaves acme and alice adds him back.
	rm, err := alice.RemoveOrgMemberWithResponse(ctx, "acme", "dave")
	want(t, "remove dave", rm, err, 204)
	om, err := alice.SetOrgMemberWithResponse(ctx, "acme", "dave", client.SetOrgMember{})
	want(t, "add dave", om, err, 200)
	tm, err := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "Core"})
	want(t, "a team", tm, err, 201)
	at, err := alice.AddTeamMemberWithResponse(ctx, "acme", tm.JSON201.Slug, "dave", client.SetTeamMember{})
	want(t, "dave in core", at, err, 204)
	co, err := alice.SetCollaboratorWithResponse(ctx, "acme", "widgets", "dave", client.SetCollaborator{Role: "read"})
	want(t, "dave on widgets", co, err, 200)
	// The fixture's agent is acme's, as agents made through the API are.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET org_id = (SELECT id FROM orgs WHERE login = 'acme') WHERE id = $1`,
		fixture.AgentBob); err != nil {
		t.Fatal(err)
	}
	// No API hands an agent to someone else yet: the database does, as alice.
	tx, err := h.srv.DB.Super.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('hagane.principal_id', $1, true)`, fixture.Alice); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE principals SET on_behalf_of = $1 WHERE id = $2`, fixture.Dave, fixture.AgentBob); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	want4 := []string{"agent acme/agent-bob access.agent by alice", "org acme access.org by alice", "repo acme/widgets access.repo by alice",
		"team acme/" + tm.JSON201.Slug + " access.team by alice"}
	if got := access(dave); !slices.Equal(got, want4) {
		t.Errorf("dave is told:\n%q\nwant\n%q", got, want4)
	}
	route := client.ListNotificationsParamsRouteRouteChat
	r, err := dave.ListNotificationsWithResponse(ctx, &client.ListNotificationsParams{Route: &route})
	want(t, "dave's Hagane conversation", r, err, 200)
	if len(r.JSON200.Items) != 4 {
		t.Errorf("dave's Hagane conversation has %d", len(r.JSON200.Items))
	}
	// alice made the team, and is in it: she isn't told.
	if got := access(alice); len(got) != 0 {
		t.Errorf("alice is told of her own: %q", got)
	}

	// Losing the repo, and the agent, takes their entries.
	rc, err := alice.RemoveCollaboratorWithResponse(ctx, "acme", "widgets", "dave")
	want(t, "remove from widgets", rc, err, 204)
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET on_behalf_of = $1 WHERE id = $2`, fixture.Bob, fixture.AgentBob); err != nil {
		t.Fatal(err)
	}
	if got := access(dave); !slices.Equal(got, []string{want4[1], want4[3]}) {
		t.Errorf("after losing widgets and the agent: %q", got)
	}
}
