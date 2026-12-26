package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// The sync hub (/api/ui/sync): a session's socket follows a thread and
// hears what's written in it; no session, or another origin, gets no socket.
func TestChatSync(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	bob := h.as(fixture.TokenBob)
	feed, stop := context.WithCancel(ctx)
	defer stop()
	go h.srv.RunChatFeed(feed)

	iss, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Socket"})
	want(t, "the issue", iss, err, 201)
	url := "ws" + strings.TrimPrefix(h.ts.URL, "http") + "/api/ui/sync"
	dial := func(session, origin string) (*websocket.Conn, *http.Response, error) {
		hd := http.Header{}
		if session != "" {
			hd.Set("Cookie", "__Host-session="+session)
		}
		hd.Set("Origin", origin)
		return websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: hd})
	}

	if _, r, err := dial("", h.ts.URL); err == nil || r == nil || r.StatusCode != 401 {
		t.Fatalf("no session: %v %v", r, err)
	}
	if _, r, err := dial(fixture.SessionBob, "https://evil.example"); err == nil || r == nil || r.StatusCode != 403 {
		t.Fatalf("another origin: %v %v", r, err)
	}
	conn, _, err := dial(fixture.SessionBob, h.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	read := func() map[string]any {
		t.Helper()
		_, b, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	send := func(v any) {
		b, _ := json.Marshal(v)
		if err := conn.Write(ctx, websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
	}

	// A conversation bob can't read is refused; a bad message is told so.
	send(map[string]any{"type": "follow", "conversations": []string{"00000000-0000-0000-0000-000000000001"}})
	if m := read(); m["type"] != "error" || m["code"] != "not_found" {
		t.Fatalf("an unreadable follow: %v", m)
	}
	send(map[string]any{"type": "nonsense"})
	if m := read(); m["type"] != "error" || m["code"] != "invalid_request" {
		t.Fatalf("nonsense: %v", m)
	}

	send(map[string]any{"type": "follow", "conversations": []string{iss.JSON201.Id.String()}})
	if m := read(); m["type"] != "keepalive" {
		t.Fatalf("following: %v", m)
	}
	m1, err := bob.CreateIssueChatMessageWithResponse(ctx, "acme", "widgets", iss.JSON201.Number, nil, client.CreateChatMessage{Body: "over the socket"})
	want(t, "bob writes", m1, err, 201)
	m := read()
	msg, _ := m["message"].(map[string]any)
	if m["type"] != "message" || msg["body"] != "over the socket" || m["cursor"] == "" {
		t.Fatalf("heard: %v", m)
	}
	// Bob read up to what he wrote: his marker moved too.
	if m := read(); m["type"] != "read" {
		t.Fatalf("the marker: %v", m)
	}
}
