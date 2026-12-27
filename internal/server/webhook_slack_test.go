package server_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/webhook"
)

// TestWebhookSlack: a slack hook gets a Slack message for what people read
// in a channel, and nothing for the rest.
func TestWebhookSlack(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	git, W := h.srv.Git, fixture.RepoWidgets
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	rcv := newReceiver(t)
	w := webhook.New(h.srv.DB.App, webhook.Options{HTTP: rcv.Client(), Secrets: h.srv.Secrets, URL: "https://forge.example/",
		Now: func() time.Time { return fixture.Now }})
	r, err := alice.CreateRepoWebhookWithResponse(ctx, "acme", "widgets", client.CreateWebhook{Url: rcv.URL + "/slack",
		Events: []string{"*"}, Format: ptr(client.WebhookSlack)})
	want(t, "a slack hook", r, err, 201)
	texts := func() []string {
		t.Helper()
		if err := h.srv.Pushes(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, g := range rcv.take("/slack") {
			var m struct{ Text string }
			if err := json.Unmarshal(g.body, &m); err != nil || m.Text == "" {
				t.Fatalf("not a Slack message: %s", g.body)
			}
			if g.header.Get("X-Hub-Signature-256") != "" && g.header.Get("X-GitHub-Event") != "" {
				t.Errorf("GitHub's headers on a Slack message: %v", g.header)
			}
			out = append(out, m.Text)
		}
		return out
	}

	is, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Broken <thing>", Body: ptr("It & that\nfails")})
	want(t, "issue", is, err, 201)
	got := texts()
	if len(got) != 1 || !strings.Contains(got[0], "*bob* opened issue <https://forge.example/acme/widgets/issues/") ||
		!strings.Contains(got[0], "Broken &lt;thing&gt;>") || !strings.Contains(got[0], "\n>It &amp; that\n>fails") {
		t.Fatalf("opened: %q", got)
	}
	lb, err := alice.CreateLabelWithResponse(ctx, "acme", "widgets", client.CreateLabel{Name: "bug", Color: "#d73a4a"})
	want(t, "a label", lb, err, 201)
	if got := texts(); len(got) != 0 {
		t.Errorf("a label made: %q", got)
	}
	git.PushAs(W, "main", "Fix it\n\nLonger", map[string]string{"a.txt": "a"}, 0)
	got = texts()
	if len(got) != 1 || !strings.Contains(got[0], "pushed 1 commit to `main` of <https://forge.example/acme/widgets|acme/widgets>") ||
		!strings.Contains(got[0], " Fix it") || strings.Contains(got[0], "Longer") {
		t.Fatalf("pushed: %q", got)
	}
}
