package server_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

func TestRenderIssueBodies(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob := h.as(fixture.TokenBob)
	body := "**Steps**: see [the guide](docs/guide.md) and ![shot](img/s.png)\n\n<script>alert(1)</script>\n\n- [x] done"
	is, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Rendered", Body: &body})
	want(t, "open", is, err, 201)
	if is.JSON201.BodyHtml != nil && *is.JSON201.BodyHtml != "" {
		t.Fatalf("html without render=html: %s", is.Body)
	}
	cm, err := bob.CreateIssueCommentWithResponse(ctx, "acme", "widgets", 1, client.IssueCommentBody{Body: "A *comment*"})
	want(t, "comment", cm, err, 201)

	html := client.GetIssueParamsRenderRenderHTML
	g, err := bob.GetIssueWithResponse(ctx, "acme", "widgets", 1, &client.GetIssueParams{Render: &html})
	want(t, "get rendered", g, err, 200)
	got := val(g.JSON200.BodyHtml)
	for _, w := range []string{"<strong>Steps</strong>", `href="/acme/widgets/blob/main/docs/guide.md"`,
		`src="/api/v1/repos/acme/widgets/raw?`, `type="checkbox"`} {
		if !strings.Contains(got, w) {
			t.Errorf("body_html lacks %s: %s", w, got)
		}
	}
	if strings.Contains(got, "<script") {
		t.Errorf("not sanitized: %s", got)
	}
	if g.JSON200.Body != body {
		t.Errorf("body changed: %q", g.JSON200.Body)
	}

	plain, err := bob.GetIssueWithResponse(ctx, "acme", "widgets", 1, nil)
	want(t, "get plain", plain, err, 200)
	if val(plain.JSON200.BodyHtml) != "" {
		t.Errorf("html without asking: %s", plain.Body)
	}

	lh := client.ListIssuesParamsRenderRenderHTML
	l, err := bob.ListIssuesWithResponse(ctx, "acme", "widgets", &client.ListIssuesParams{Render: &lh})
	want(t, "list rendered", l, err, 200)
	if len(l.JSON200.Items) != 1 || !strings.Contains(val(l.JSON200.Items[0].BodyHtml), "<strong>Steps</strong>") {
		t.Errorf("list: %s", l.Body)
	}
	ch := client.ListIssueCommentsParamsRenderRenderHTML
	c, err := bob.ListIssueCommentsWithResponse(ctx, "acme", "widgets", 1, &client.ListIssueCommentsParams{Render: &ch})
	want(t, "comments rendered", c, err, 200)
	if len(c.JSON200.Items) != 1 || !strings.Contains(val(c.JSON200.Items[0].BodyHtml), "<em>comment</em>") {
		t.Errorf("comments: %s", c.Body)
	}
	th := client.ListIssueTimelineParamsRenderRenderHTML
	tl, err := bob.ListIssueTimelineWithResponse(ctx, "acme", "widgets", 1, &client.ListIssueTimelineParams{Render: &th})
	want(t, "timeline rendered", tl, err, 200)
	found := false
	for _, it := range tl.JSON200.Items {
		if it.Kind == client.TimelineComment {
			found = strings.Contains(val(it.Comment.BodyHtml), "<em>comment</em>")
		}
	}
	if !found {
		t.Errorf("timeline: %s", tl.Body)
	}
}

func TestRenderReviewBodies(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	p, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "X", Head: "feature/x", Base: "main"})
	want(t, "open", p, err, 201)
	n := p.JSON201.Number
	r, err := alice.CreatePullReviewWithResponse(ctx, "acme", "widgets", n, client.CreatePullReview{Event: client.ReviewEventComment,
		Body: ptr("Looks **fine**"), Comments: &[]client.ReviewCommentDraft{{Path: "pkg/w/w.go", Line: 1, Body: "a `name`"}}})
	want(t, "review", r, err, 201)

	plain, err := bob.ListPullReviewsWithResponse(ctx, "acme", "widgets", n, nil)
	want(t, "reviews", plain, err, 200)
	if val(plain.JSON200.Items[0].BodyHtml) != "" {
		t.Errorf("html without asking: %s", plain.Body)
	}
	rh := client.ListPullReviewsParamsRenderRenderHTML
	rv, err := bob.ListPullReviewsWithResponse(ctx, "acme", "widgets", n, &client.ListPullReviewsParams{Render: &rh})
	want(t, "reviews rendered", rv, err, 200)
	if !strings.Contains(val(rv.JSON200.Items[0].BodyHtml), "<strong>fine</strong>") {
		t.Errorf("review: %s", rv.Body)
	}
	ch := client.ListPullReviewCommentsParamsRenderRenderHTML
	lc, err := bob.ListPullReviewCommentsWithResponse(ctx, "acme", "widgets", n, &client.ListPullReviewCommentsParams{Render: &ch})
	want(t, "line comments rendered", lc, err, 200)
	if len(lc.JSON200.Items) != 1 || !strings.Contains(val(lc.JSON200.Items[0].BodyHtml), "<code>name</code>") {
		t.Errorf("line comments: %s", lc.Body)
	}
}

// TestRenderCached: a rendered body comes from the results cache the
// second time, and two viewers share it only when they see the same
// links: one who can't see a confidential issue never gets the HTML made
// for one who can, though the body is the same.
func TestRenderCached(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave, carol := h.as(fixture.TokenAlice), h.as(fixture.TokenDave), h.as(fixture.TokenCarol)
	r, err := carol.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "A hole: " + secretWord, Confidential: ptr(true)})
	want(t, "carol reports", r, err, 201)
	pub, err := dave.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "Ordinary",
		Body: ptr("Like #" + strconv.FormatInt(r.JSON201.Number, 10) + "?")})
	want(t, "dave opens another", pub, err, 201)
	markupKeys := func() int {
		n := 0
		for _, k := range h.srv.Results.Keys() {
			if strings.HasPrefix(k, "hagane:c:markup:") {
				n++
			}
		}
		return n
	}
	html := client.GetIssueParamsRenderRenderHTML
	get := func(c *client.ClientWithResponses) string {
		t.Helper()
		g, err := c.GetIssueWithResponse(ctx, "acme", "site", pub.JSON201.Number, &client.GetIssueParams{Render: &html})
		want(t, "get rendered", g, err, 200)
		return val(g.JSON200.BodyHtml)
	}
	before := markupKeys()
	var seen, unseen string
	for i := range 2 {
		a, d := get(alice), get(dave)
		if !strings.Contains(a, secretWord) {
			t.Fatalf("read %d: alice's HTML lacks the issue she sees: %s", i, a)
		}
		if strings.Contains(d, secretWord) {
			t.Fatalf("read %d: dave's HTML names an issue he can't see: %s", i, d)
		}
		if i == 1 && (a != seen || d != unseen) {
			t.Fatal("a second read rendered differently")
		}
		seen, unseen = a, d
	}
	if n := markupKeys() - before; n != 2 {
		t.Fatalf("%d bodies stored, want 2: one for each set of links", n)
	}
}
