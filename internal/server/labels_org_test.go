package server_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestOrgLabels: an org label shows in every repo of the org, changes
// everywhere at once, can't be changed from a repo, and a repo's own
// label of the same name keeps it hidden there.
func TestOrgLabels(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	// widgets has its own "bug" first.
	own, err := bob.CreateLabelWithResponse(ctx, "acme", "widgets", client.CreateLabel{Name: "bug", Color: "#111111"})
	want(t, "widgets' own bug", own, err, 201)
	r, err := bob.CreateOrgLabelWithResponse(ctx, "acme", client.CreateLabel{Name: "bug", Color: "#d73a4a"})
	want(t, "a writer makes an org label", r, err, 403)
	r, err = alice.CreateOrgLabelWithResponse(ctx, "acme", client.CreateLabel{Name: "bug", Color: "#d73a4a"})
	want(t, "org label", r, err, 201)
	id := r.JSON201.Id
	labels := func(repo string) map[string]client.Label {
		t.Helper()
		l, err := alice.ListLabelsWithResponse(ctx, "acme", repo, nil)
		want(t, "labels of "+repo, l, err, 200)
		m := map[string]client.Label{}
		for _, x := range l.JSON200.Items {
			m[x.Name] = x
		}
		return m
	}
	site := labels("site")
	if l, ok := site["bug"]; !ok || l.Org == nil || !*l.Org || l.Color != "#d73a4a" {
		t.Fatalf("site's bug %+v", site)
	}
	if l := labels("widgets")["bug"]; l.Org != nil && *l.Org || l.Color != "#111111" {
		t.Fatalf("widgets' bug %+v", l)
	}
	// On an issue, then renamed in the org: renamed on the issue too.
	is, err := alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "x", Labels: &[]string{"bug"}})
	want(t, "issue", is, err, 201)
	u, err := alice.UpdateOrgLabelWithResponse(ctx, "acme", id, client.UpdateOrgLabel{Name: ptr("defect"), Color: ptr("00ff00")})
	want(t, "rename", u, err, 200)
	g, err := alice.GetIssueWithResponse(ctx, "acme", "site", is.JSON201.Number, nil)
	want(t, "issue after", g, err, 200)
	if len(g.JSON200.Labels) != 1 || g.JSON200.Labels[0].Name != "defect" || g.JSON200.Labels[0].Color != "#00ff00" {
		t.Fatalf("issue's labels %+v", g.JSON200.Labels)
	}
	// Changing it from a repo is refused; archiving it there isn't.
	copyID := labels("site")["defect"].Id
	ul, err := alice.UpdateLabelWithResponse(ctx, "acme", "site", copyID, client.UpdateLabel{Name: ptr("x")})
	want(t, "rename the copy", ul, err, 409)
	ul, err = alice.UpdateLabelWithResponse(ctx, "acme", "site", copyID, client.UpdateLabel{Archived: ptr(true)})
	want(t, "archive the copy", ul, err, 200)
	dl, err := alice.DeleteLabelWithResponse(ctx, "acme", "site", copyID)
	want(t, "delete the copy", dl, err, 409)
	// widgets' own bug deleted: the org's defect was there already, under its new name.
	if _, ok := labels("widgets")["defect"]; !ok {
		t.Fatalf("widgets lacks defect")
	}
	// Deleted in the org: gone from repos and issues.
	d, err := alice.DeleteOrgLabelWithResponse(ctx, "acme", id)
	want(t, "delete", d, err, 204)
	if _, ok := labels("site")["defect"]; ok {
		t.Fatalf("site keeps defect")
	}
	g, err = alice.GetIssueWithResponse(ctx, "acme", "site", is.JSON201.Number, nil)
	want(t, "issue after delete", g, err, 200)
	if len(g.JSON200.Labels) != 0 {
		t.Fatalf("issue keeps %+v", g.JSON200.Labels)
	}
	lo, err := h.as(fixture.TokenDave).ListOrgLabelsWithResponse(ctx, "acme", nil)
	want(t, "a member lists org labels", lo, err, 200)
}

// TestTransferIssue: an issue moves within the enterprise, keeping its
// comments and the labels the other repo has, and its old number forwards;
// not to a more visible repo, and not for one who can't triage both.
func TestTransferIssue(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	for _, repo := range []string{"widgets", "handbook"} {
		l, err := alice.CreateLabelWithResponse(ctx, "acme", repo, client.CreateLabel{Name: "bug", Color: "#aa0000"})
		want(t, "label", l, err, 201)
	}
	l, err := alice.CreateLabelWithResponse(ctx, "acme", "widgets", client.CreateLabel{Name: "widgets-only", Color: "#00aa00"})
	want(t, "label", l, err, 201)
	is, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Move me", Labels: &[]string{"bug", "widgets-only"}})
	want(t, "issue", is, err, 201)
	n := is.JSON201.Number
	c, err := bob.CreateIssueCommentWithResponse(ctx, "acme", "widgets", n, client.IssueCommentBody{Body: "a comment"})
	want(t, "comment", c, err, 201)

	// private widgets to public site: refused.
	tr, err := alice.TransferIssueWithResponse(ctx, "acme", "widgets", n, client.TransferIssue{Repository: "acme/site"})
	want(t, "to a public repo", tr, err, 409)
	// bob can't triage handbook.
	tr, err = bob.TransferIssueWithResponse(ctx, "acme", "widgets", n, client.TransferIssue{Repository: "acme/handbook"})
	if err != nil || tr.StatusCode() != 403 && tr.StatusCode() != 404 {
		t.Fatalf("bob transfers: %d %s", tr.StatusCode(), tr.Body)
	}
	// widgets is private; handbook internal is more visible: refused too. Make handbook private.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE repos SET visibility = 'private' WHERE id = $1`, fixture.RepoHandbook); err != nil {
		t.Fatal(err)
	}
	tr, err = alice.TransferIssueWithResponse(ctx, "acme", "widgets", n, client.TransferIssue{Repository: "acme/handbook"})
	want(t, "transfer", tr, err, 200)
	moved := tr.JSON200
	if len(moved.Labels) != 1 || moved.Labels[0].Name != "bug" || moved.Title != "Move me" {
		t.Fatalf("moved %+v", moved)
	}
	cs, err := alice.ListIssueCommentsWithResponse(ctx, "acme", "handbook", moved.Number, nil)
	want(t, "comments there", cs, err, 200)
	if len(cs.JSON200.Items) != 1 {
		t.Fatalf("comments %+v", cs.JSON200.Items)
	}
	// The old number forwards.
	g, err := alice.GetIssueWithResponse(ctx, "acme", "widgets", n, nil, func(_ context.Context, r *http.Request) error { return nil })
	if err != nil || g.StatusCode() != 200 || g.JSON200.Title != "Move me" || g.JSON200.Number != moved.Number {
		t.Fatalf("old number: %d %s", g.StatusCode(), g.Body)
	}
	tl, err := alice.ListIssueTimelineWithResponse(ctx, "acme", "handbook", moved.Number, nil)
	want(t, "timeline", tl, err, 200)
	found := false
	for _, e := range tl.JSON200.Items {
		found = found || e.Kind == "transferred"
	}
	if !found {
		t.Fatalf("no transferred event in %s", tl.Body)
	}
}
