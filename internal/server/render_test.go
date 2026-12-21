package server_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

func TestRenderIssueBodies(t *testing.T) {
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
