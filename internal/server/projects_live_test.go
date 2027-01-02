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

// TestProjectsLive: live planning (LD1, 00238). A sync socket that follows
// a project hears when it, or an issue on it, changes; one it can't read
// is refused.
func TestProjectsLive(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	feed, stop := context.WithCancel(ctx)
	defer stop()
	go h.srv.RunChatFeed(feed)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)

	pr, err := alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Live"})
	want(t, "project", pr, err, 201)
	project := pr.JSON201.Id
	c, err := alice.SetProjectCollaboratorWithResponse(ctx, "acme", pr.JSON201.Number, "bob", client.SetProjectRole{Role: client.ProjectRoleWrite})
	want(t, "bob writes", c, err, 200)
	iss := openIssue(t, bob, "widgets", "Live card")
	item := addIssue(t, bob, pr.JSON201.Number, "widgets", iss.Number, 201)

	url := "ws" + strings.TrimPrefix(h.ts.URL, "http") + "/api/ui/sync"
	hd := http.Header{}
	hd.Set("Cookie", "__Host-session="+fixture.SessionAlice)
	hd.Set("Origin", h.ts.URL)
	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: hd})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	send := func(v any) {
		t.Helper()
		b, _ := json.Marshal(v)
		if err := conn.Write(ctx, websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
	}
	// next is the next message that isn't about alice's inbox.
	next := func() map[string]any {
		t.Helper()
		for {
			_, b, err := conn.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var m map[string]any
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatal(err)
			}
			if m["type"] != "inbox" {
				return m
			}
		}
	}

	send(map[string]any{"type": "follow", "projects": []string{"00000000-0000-0000-0000-000000000002"}})
	if m := next(); m["type"] != "error" || m["code"] != "not_found" {
		t.Fatalf("an unreadable project: %v", m)
	}
	send(map[string]any{"type": "follow", "projects": []string{project.String()}})
	// Followed once the hub has checked it; a change before then isn't missed
	// by the tab, which has just read the project.
	time.Sleep(200 * time.Millisecond)

	// bob moves the card.
	u, err := bob.UpdateProjectItemWithResponse(ctx, "acme", pr.JSON201.Number, item.Id,
		client.UpdateProjectItem{Fields: &[]client.SetProjectItemValue{{Field: "status", Value: "In progress"}}})
	want(t, "move the card", u, err, 200)
	if m := next(); m["type"] != "project" {
		t.Fatalf("after a move: %v", m)
	}
	// bob renames its issue.
	time.Sleep(1100 * time.Millisecond)
	title := "Live card, renamed"
	ui, err := bob.UpdateIssueWithResponse(ctx, "acme", "widgets", iss.Number, client.UpdateIssue{Title: &title})
	want(t, "rename the issue", ui, err, 200)
	if m := next(); m["type"] != "project" {
		t.Fatalf("after a rename: %v", m)
	}
	// Its labels, assignees and milestone, as a card's editor changes them.
	lb, err := bob.CreateLabelWithResponse(ctx, "acme", "widgets", client.CreateLabel{Name: "live", Color: "#d73a4a"})
	want(t, "label", lb, err, 201)
	ms, err := bob.CreateMilestoneWithResponse(ctx, "acme", "widgets", client.CreateMilestone{Title: "Live"})
	want(t, "milestone", ms, err, 201)
	for _, c := range []struct {
		what string
		do   func() (interface{ StatusCode() int }, error)
	}{
		{"a label", func() (interface{ StatusCode() int }, error) {
			return bob.AddIssueLabelsWithResponse(ctx, "acme", "widgets", iss.Number, client.IssueLabelNames{Labels: []string{"live"}})
		}},
		{"an assignee", func() (interface{ StatusCode() int }, error) {
			return bob.AddIssueAssigneesWithResponse(ctx, "acme", "widgets", iss.Number, client.IssueAssigneeLogins{Assignees: []string{"bob"}})
		}},
		{"a milestone", func() (interface{ StatusCode() int }, error) {
			return bob.UpdateIssueWithResponse(ctx, "acme", "widgets", iss.Number, client.UpdateIssue{Milestone: &ms.JSON201.Id})
		}},
	} {
		time.Sleep(1100 * time.Millisecond)
		r, err := c.do()
		if err != nil || r.StatusCode() != 200 {
			t.Fatalf("%s: %v %v", c.what, r, err)
		}
		if m := next(); m["type"] != "project" {
			t.Fatalf("after %s: %v", c.what, m)
		}
	}
}
