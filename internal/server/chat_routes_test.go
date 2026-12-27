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
