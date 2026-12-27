package server_test

import (
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestPinnedIssues: triagers pin up to three issues, in order; readers see
// them; pull requests and confidential issues aren't pinned, and an issue
// made confidential leaves the pins.
func TestPinnedIssues(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	var nums []int64
	for _, title := range []string{"one", "two", "three", "four"} {
		r, err := alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: title})
		want(t, "issue "+title, r, err, 201)
		nums = append(nums, r.JSON201.Number)
	}
	pin := func(c *client.ClientWithResponses, n int64, pos *int, status int) []string {
		t.Helper()
		var body client.PinIssue
		body.Position = pos
		r, err := c.PinIssueWithResponse(ctx, "acme", "site", n, body)
		want(t, "pin", r, err, status)
		var out []string
		if r.JSON200 != nil {
			for _, i := range r.JSON200.Items {
				out = append(out, i.Title)
			}
		}
		return out
	}
	pin(alice, nums[0], nil, 200)
	pin(alice, nums[1], nil, 200)
	if got := pin(alice, nums[2], ptr(0), 200); len(got) != 3 || got[0] != "three" || got[1] != "one" || got[2] != "two" {
		t.Fatalf("pins %v", got)
	}
	pin(alice, nums[3], nil, 409)
	if got := pin(alice, nums[1], ptr(0), 200); got[0] != "two" || got[1] != "three" || got[2] != "one" {
		t.Fatalf("moved: %v", got)
	}
	pin(dave, nums[3], nil, 403) // a reader
	pin(bob, nums[3], nil, 403)  // a reader of site too

	l, err := dave.ListPinnedIssuesWithResponse(ctx, "acme", "site")
	want(t, "dave lists pins", l, err, 200)
	if len(l.JSON200.Items) != 3 {
		t.Fatalf("dave's pins %+v", l.JSON200.Items)
	}
	// Made confidential: unpinned, and the rest close up.
	c, err := alice.UpdateIssueWithResponse(ctx, "acme", "site", nums[2], client.UpdateIssue{Confidential: ptr(true)})
	want(t, "confidential", c, err, 200)
	l, err = alice.ListPinnedIssuesWithResponse(ctx, "acme", "site")
	want(t, "pins after", l, err, 200)
	if len(l.JSON200.Items) != 2 || l.JSON200.Items[0].Title != "two" || l.JSON200.Items[1].Title != "one" {
		t.Fatalf("after confidential: %+v", l.JSON200.Items)
	}
	pin(alice, nums[2], nil, 400)
	u, err := alice.UnpinIssueWithResponse(ctx, "acme", "site", nums[1])
	want(t, "unpin", u, err, 200)
	if len(u.JSON200.Items) != 1 || u.JSON200.Items[0].Title != "one" {
		t.Fatalf("after unpin %+v", u.JSON200.Items)
	}
	u, err = alice.UnpinIssueWithResponse(ctx, "acme", "site", nums[1])
	want(t, "unpin again", u, err, 404)
}

// TestSavedReplies: each user's own, never another's.
func TestSavedReplies(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	r, err := alice.CreateSavedReplyWithResponse(ctx, client.SavedReplyBody{Title: "Thanks", Body: "Thanks, merged!"})
	want(t, "save", r, err, 201)
	id := r.JSON201.Id
	_, err = alice.CreateSavedReplyWithResponse(ctx, client.SavedReplyBody{Title: "Dupe", Body: "Closing as a duplicate of #"})
	if err != nil {
		t.Fatal(err)
	}
	l, err := alice.ListSavedRepliesWithResponse(ctx)
	want(t, "list", l, err, 200)
	if len(l.JSON200.Items) != 2 || l.JSON200.Items[0].Title != "Dupe" {
		t.Fatalf("alice's %+v", l.JSON200.Items)
	}
	lb, err := bob.ListSavedRepliesWithResponse(ctx)
	want(t, "bob's", lb, err, 200)
	if len(lb.JSON200.Items) != 0 {
		t.Fatalf("bob sees %+v", lb.JSON200.Items)
	}
	ub, err := bob.UpdateSavedReplyWithResponse(ctx, id, client.SavedReplyBody{Title: "x", Body: "y"})
	want(t, "bob edits alice's", ub, err, 404)
	u, err := alice.UpdateSavedReplyWithResponse(ctx, id, client.SavedReplyBody{Title: "Thanks", Body: "Thank you!"})
	want(t, "edit", u, err, 200)
	if u.JSON200.Body != "Thank you!" {
		t.Fatalf("edited %+v", u.JSON200)
	}
	d, err := bob.DeleteSavedReplyWithResponse(ctx, id)
	want(t, "bob deletes alice's", d, err, 404)
	d, err = alice.DeleteSavedReplyWithResponse(ctx, id)
	want(t, "delete", d, err, 204)
	ag, err := h.as(fixture.TokenAgentBob).ListSavedRepliesWithResponse(ctx)
	if err != nil || ag.StatusCode() < 400 {
		t.Fatalf("an agent reads saved replies: %d", ag.StatusCode())
	}
}

// TestIssueEdits: every earlier version of a description and a comment,
// with who wrote and who replaced it; a version's text can be deleted by
// someone with repo.issues.delete only.
func TestIssueEdits(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	r, err := dave.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "Typo", Body: ptr("v1")})
	want(t, "issue", r, err, 201)
	n := r.JSON201.Number
	for _, step := range []struct {
		c    *client.ClientWithResponses
		body string
	}{{dave, "v2 with secret hunter2"}, {alice, "v3"}} {
		u, err := step.c.UpdateIssueWithResponse(ctx, "acme", "site", n, client.UpdateIssue{Body: ptr(step.body)})
		want(t, "edit", u, err, 200)
	}
	// A title change alone keeps no version.
	u, err := alice.UpdateIssueWithResponse(ctx, "acme", "site", n, client.UpdateIssue{Title: ptr("Typos")})
	want(t, "rename", u, err, 200)
	e, err := dave.ListIssueEditsWithResponse(ctx, "acme", "site", n)
	want(t, "edits", e, err, 200)
	es := e.JSON200.Items
	if len(es) != 2 || deref(es[0].Body) != "v2 with secret hunter2" || es[0].Author.Login != "dave" || es[0].ReplacedBy.Login != "alice" ||
		deref(es[1].Body) != "v1" || es[1].Author.Login != "dave" || es[1].ReplacedBy.Login != "dave" {
		t.Fatalf("edits %+v", es)
	}
	d, err := bob.DeleteIssueEditWithResponse(ctx, "acme", "site", n, es[0].Id)
	want(t, "a reader deletes a version", d, err, 403)
	d, err = alice.DeleteIssueEditWithResponse(ctx, "acme", "site", n, es[0].Id)
	want(t, "alice deletes a version", d, err, 204)
	e, err = dave.ListIssueEditsWithResponse(ctx, "acme", "site", n)
	want(t, "edits after", e, err, 200)
	if v := e.JSON200.Items[0]; !v.Deleted || v.Body != nil {
		t.Fatalf("deleted version %+v", v)
	}

	c, err := dave.CreateIssueCommentWithResponse(ctx, "acme", "site", n, client.IssueCommentBody{Body: "first"})
	want(t, "comment", c, err, 201)
	cid := c.JSON201.Id
	uc, err := dave.UpdateIssueCommentWithResponse(ctx, "acme", "site", n, cid, client.IssueCommentBody{Body: "second"})
	want(t, "edit comment", uc, err, 200)
	ce, err := alice.ListIssueCommentEditsWithResponse(ctx, "acme", "site", n, cid)
	want(t, "comment edits", ce, err, 200)
	if len(ce.JSON200.Items) != 1 || deref(ce.JSON200.Items[0].Body) != "first" || ce.JSON200.Items[0].Author.Login != "dave" {
		t.Fatalf("comment edits %+v", ce.JSON200.Items)
	}
	// The site's issue edits aren't the widgets issue's.
	other, err := alice.ListIssueEditsWithResponse(ctx, "acme", "widgets", n)
	if err != nil || other.StatusCode() != 404 && (other.JSON200 == nil || len(other.JSON200.Items) != 0) {
		t.Fatalf("widgets' %d", other.StatusCode())
	}
}

// TestBulkUpdateIssues: one request, each issue changed as by hand; all or
// none.
func TestBulkUpdateIssues(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob, dave := h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	for _, l := range []string{"bug", "triage"} {
		r, err := bob.CreateLabelWithResponse(ctx, "acme", "widgets", client.CreateLabel{Name: l, Color: "#aa0000"})
		want(t, "label", r, err, 201)
	}
	var nums []int64
	for _, title := range []string{"a", "b", "c"} {
		r, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: title, Labels: &[]string{"triage"}})
		want(t, "issue", r, err, 201)
		nums = append(nums, r.JSON201.Number)
	}
	closed := client.Closed
	b, err := bob.BulkUpdateIssuesWithResponse(ctx, "acme", "widgets", client.BulkUpdateIssues{Numbers: nums[:2], State: &closed,
		AddLabels: &[]string{"bug"}, RemoveLabels: &[]string{"triage"}, AddAssignees: &[]string{"bob"}})
	want(t, "bulk", b, err, 200)
	for _, i := range b.JSON200.Items {
		if i.State != client.Closed || len(i.Labels) != 1 || i.Labels[0].Name != "bug" || len(i.Assignees) != 1 {
			t.Fatalf("bulk-updated %+v", i)
		}
	}
	// One bad number: none changes.
	b, err = bob.BulkUpdateIssuesWithResponse(ctx, "acme", "widgets", client.BulkUpdateIssues{Numbers: []int64{nums[2], 999}, State: &closed})
	want(t, "bulk with a missing issue", b, err, 404)
	g, err := bob.GetIssueWithResponse(ctx, "acme", "widgets", nums[2], nil)
	want(t, "c", g, err, 200)
	if g.JSON200.State != client.Open {
		t.Fatalf("c changed: %+v", g.JSON200)
	}
	b, err = dave.BulkUpdateIssuesWithResponse(ctx, "acme", "site", client.BulkUpdateIssues{Numbers: []int64{1}, State: &closed})
	if err != nil || b.StatusCode() < 400 {
		t.Fatalf("dave bulk-edits site: %d", b.StatusCode())
	}
}
