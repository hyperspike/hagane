package server_test

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/webhook"
)

// TestConfidentialComments: a confidential comment on an ordinary issue is
// seen by its author and those with the permission, and by nobody else, the
// issue's own author included, through every read there is.
func TestConfidentialComments(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave, carol := h.as(fixture.TokenAlice), h.as(fixture.TokenDave), h.as(fixture.TokenCarol)

	r, err := dave.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "Ordinary"})
	want(t, "dave opens one", r, err, 201)
	n := r.JSON201.Number
	o, err := dave.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "Another"})
	want(t, "dave opens another", o, err, 201)
	other := o.JSON201.Number

	c, err := alice.CreateIssueCommentWithResponse(ctx, "acme", "site", n, client.IssueCommentBody{
		Body: "Internally: " + secretWord + ", see #" + strconv.FormatInt(other, 10), Confidential: ptr(true)})
	want(t, "alice writes one", c, err, 201)
	if !c.JSON201.Confidential {
		t.Fatalf("alice's comment %+v", c.JSON201)
	}
	pub, err := alice.CreateIssueCommentWithResponse(ctx, "acme", "site", n, client.IssueCommentBody{Body: "Publicly, hello"})
	want(t, "alice writes an ordinary one", pub, err, 201)
	if a, err := alice.AddIssueCommentReactionWithResponse(ctx, "acme", "site", n, c.JSON201.Id, client.CreateReaction{Content: client.ReactionHeart}); err != nil || a.StatusCode() != 200 {
		t.Fatalf("react: %v %s", err, a.Body)
	}

	for who, token := range map[string]string{"dave, the issue's author": fixture.TokenDave, "anonymous": "", "bob, whose app has repo:read": fixture.TokenBobReadOnly} {
		if got := h.sweep(token, n, other); len(got) != 0 {
			t.Errorf("%s reads it from %v", who, got)
		}
	}
	got := h.sweep(fixture.TokenAlice, n, other)
	for _, op := range []string{"listIssueComments", "listIssueTimeline", "listRepoEvents"} {
		if !slices.Contains(got, op) {
			t.Errorf("alice doesn't read it from %s, only %v", op, got)
		}
	}
	// Not indexed (v1): nobody finds the issue by its word.
	if a, d := h.total(alice, secretWord), h.total(dave, secretWord); a != 0 || d != 0 {
		t.Errorf("search finds it: alice %d, dave %d", a, d)
	}
	// The count is of what everyone sees.
	g, err := dave.GetIssueWithResponse(ctx, "acme", "site", n, nil)
	want(t, "get", g, err, 200)
	if g.JSON200.Comments != 1 {
		t.Errorf("dave counts %d comments", g.JSON200.Comments)
	}
	// Its reference to another issue shows only to who sees the comment.
	referenced := func(cl *client.ClientWithResponses) bool {
		t.Helper()
		tl, err := cl.ListIssueTimelineWithResponse(ctx, "acme", "site", other, nil)
		want(t, "timeline", tl, err, 200)
		return slices.ContainsFunc(tl.JSON200.Items, func(i client.TimelineItem) bool { return i.Kind == "referenced" })
	}
	if !referenced(alice) || referenced(dave) {
		t.Errorf("the reference: alice %v, dave %v", referenced(alice), referenced(dave))
	}
	// To dave it is a comment nobody wrote.
	e, err := dave.UpdateIssueCommentWithResponse(ctx, "acme", "site", n, c.JSON201.Id, client.IssueCommentBody{Body: "hm"})
	want(t, "dave edits it", e, err, 404)

	// It stays confidential.
	e, err = alice.UpdateIssueCommentWithResponse(ctx, "acme", "site", n, c.JSON201.Id, client.IssueCommentBody{Body: "Still " + secretWord, Confidential: ptr(false)})
	want(t, "alice publishes it", e, err, 400)
	e, err = alice.UpdateIssueCommentWithResponse(ctx, "acme", "site", n, c.JSON201.Id, client.IssueCommentBody{Body: "Still " + secretWord})
	want(t, "alice edits it", e, err, 200)
	if !e.JSON200.Confidential {
		t.Error("an edit published it")
	}

	// An outsider sees their own, and not alice's.
	cc, err := carol.CreateIssueCommentWithResponse(ctx, "acme", "site", n, client.IssueCommentBody{Body: "Mine", Confidential: ptr(true)})
	want(t, "carol writes one", cc, err, 201)
	l, err := carol.ListIssueCommentsWithResponse(ctx, "acme", "site", n, nil)
	want(t, "carol lists", l, err, 200)
	var bodies []string
	for _, x := range l.JSON200.Items {
		bodies = append(bodies, x.Body)
	}
	if !slices.Equal(bodies, []string{"Publicly, hello", "Mine"}) {
		t.Errorf("carol reads %q", bodies)
	}

	// Making the issue confidential and public again leaves them as they were.
	for _, v := range []bool{true, false} {
		u, err := alice.UpdateIssueWithResponse(ctx, "acme", "site", n, client.UpdateIssue{Confidential: ptr(v)})
		want(t, "set the issue", u, err, 200)
	}
	if got := h.sweep(fixture.TokenDave, n); len(got) != 0 {
		t.Errorf("dave reads it from %v once the issue was public again", got)
	}
}

// TestConfidentialCommentsNarrowed: a token that doesn't name the
// permission can't write one, nor read its owner's; an agent's needs it too.
func TestConfidentialCommentsNarrowed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob := h.as(fixture.TokenBob)
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO credentials (principal_id, kind, secret_hash, permissions) VALUES
		($1, 'token', $2, $3), ($1, 'token', $4, $5)`, fixture.Bob, fixture.Hash("bob-issues"), specmeta.Scopes["issues:write"],
		fixture.Hash("bob-confidential"), append(slices.Clone(specmeta.Scopes["issues:write"]), specmeta.Scopes["issues:confidential"]...)); err != nil {
		t.Fatal(err)
	}
	r, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Plain"})
	want(t, "bob opens one", r, err, 201)
	n := r.JSON201.Number
	x, err := h.as("bob-issues").CreateIssueCommentWithResponse(ctx, "acme", "widgets", n, client.IssueCommentBody{Body: "x", Confidential: ptr(true)})
	want(t, "a narrow token writes one", x, err, 403)
	c, err := bob.CreateIssueCommentWithResponse(ctx, "acme", "widgets", n, client.IssueCommentBody{Body: "hush " + secretWord, Confidential: ptr(true)})
	want(t, "bob writes one", c, err, 201)
	for name, c := range map[string]struct {
		c    *client.ClientWithResponses
		sees bool
	}{"bob": {bob, true}, "his agent": {h.as(fixture.TokenAgentBob), false}, "issues:write": {h.as("bob-issues"), false},
		"issues:confidential": {h.as("bob-confidential"), true}} {
		l, err := c.c.ListIssueCommentsWithResponse(ctx, "acme", "widgets", n, nil)
		want(t, name, l, err, 200)
		if got := strings.Contains(string(l.Body), secretWord); got != c.sees {
			t.Errorf("%s sees it: %v", name, got)
		}
	}
}

// TestConfidentialCommentNotifications: a confidential comment is told only
// to those who see it.
func TestConfidentialCommentNotifications(t *testing.T) {
	t.Parallel()
	h := newInboxHarness(t)
	alice, bob, carol, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenCarol), h.as(fixture.TokenDave)
	n := h.issue(dave, "site", "Hello", "")
	h.unread(alice)
	c, err := carol.CreateIssueCommentWithResponse(ctx, "acme", "site", n, client.IssueCommentBody{Body: "@alice @bob " + secretWord, Confidential: ptr(true)})
	want(t, "carol writes one", c, err, 201)
	h.check("dave, the issue's author", dave)
	h.check("bob, named, who only reads the repo", bob)
	h.check("alice, named, who holds the permission", alice, "site#"+strconv.FormatInt(n, 10)+" mention issue_comment.created by carol")
}

// TestConfidentialForeignHooks: hooks in GitHub's and Gitea's formats, which
// have no word for confidential, get a confidential issue or comment only
// when they are set to send them.
func TestConfidentialForeignHooks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	rcv := newReceiver(t)
	now := fixture.Now
	w := webhook.New(h.srv.DB.App, webhook.Options{HTTP: rcv.Client(), Secrets: h.srv.Secrets, URL: "https://forge.example/", Now: func() time.Time { return now }})
	tick := func() {
		t.Helper()
		if _, err := w.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []client.WebhookFormat{client.WebhookGitHub, client.WebhookGitea} {
		for _, conf := range []bool{false, true} {
			r, err := alice.CreateRepoWebhookWithResponse(ctx, "acme", "site", client.CreateWebhook{Url: fmt.Sprintf("%s/%s/%v", rcv.URL, f, conf),
				Events: []string{"*"}, Secret: ptr("sixteen-chars-or-more"), Format: ptr(f), Confidential: &conf})
			want(t, "hook", r, err, 201)
		}
	}
	tick()
	for _, f := range []string{"github", "gitea"} {
		rcv.take("/" + f + "/false")
		rcv.take("/" + f + "/true")
	}
	secret, err := alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: secretWord, Confidential: ptr(true)})
	want(t, "a confidential issue", secret, err, 201)
	pub, err := alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "Ordinary"})
	want(t, "a public issue", pub, err, 201)
	c, err := alice.CreateIssueCommentWithResponse(ctx, "acme", "site", pub.JSON201.Number, client.IssueCommentBody{Body: "Internally: " + secretWord, Confidential: ptr(true)})
	want(t, "a confidential comment", c, err, 201)
	open, err := alice.CreateIssueCommentWithResponse(ctx, "acme", "site", pub.JSON201.Number, client.IssueCommentBody{Body: "Out loud"})
	want(t, "a public comment", open, err, 201)
	tick()
	for _, f := range []string{"github", "gitea"} {
		plain, asked := rcv.take("/"+f+"/false"), rcv.take("/"+f+"/true")
		for _, d := range plain {
			if strings.Contains(string(d.body), secretWord) {
				t.Errorf("%s: a plain hook got %s", f, d.body)
			}
		}
		if len(plain) != 2 || len(asked) != 4 {
			t.Errorf("%s: plain got %d, asked %d", f, len(plain), len(asked))
		}
	}
}
