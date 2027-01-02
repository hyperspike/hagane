package server_test

import (
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestProjectItemViewerCan: an item's viewer_can says what the reader may
// change of its issue, as getIssue's does on the issue's repo, whatever
// they may do on the project; and the issue's own operations still
// decide.
func TestProjectItemViewerCan(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)

	pr, err := alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Edits"})
	want(t, "project", pr, err, 201)
	n := pr.JSON201.Number
	// dave reads widgets, so may open issues there but not triage them.
	co, err := alice.SetCollaboratorWithResponse(ctx, "acme", "widgets", "dave", client.SetCollaborator{Role: "read"})
	want(t, "dave reads widgets", co, err, 200)
	theirs := openIssue(t, bob, "widgets", "Bob's")
	mine := openIssue(t, dave, "widgets", "Dave's")
	addIssue(t, alice, n, "widgets", theirs.Number, 201)
	addIssue(t, alice, n, "widgets", mine.Number, 201)

	rights := func(c *client.ClientWithResponses) map[string][2]bool {
		t.Helper()
		r, err := c.ListProjectItemsWithResponse(ctx, "acme", n, &client.ListProjectItemsParams{})
		want(t, "list items", r, err, 200)
		out := map[string][2]bool{}
		for _, it := range r.JSON200.Items {
			out[it.Content.Title] = [2]bool{it.Content.ViewerCan.Edit, it.Content.ViewerCan.Triage}
		}
		return out
	}
	if got := rights(alice); got["Bob's"] != [2]bool{true, true} || got["Dave's"] != [2]bool{true, true} {
		t.Fatalf("alice: %v", got)
	}
	// A project reader with no more on the repo than reading it: only their own issue's title.
	if got := rights(dave); got["Bob's"] != [2]bool{false, false} || got["Dave's"] != [2]bool{true, false} {
		t.Fatalf("dave: %v", got)
	}
	// What it says is what the issue's operations do.
	title := "Dave's, renamed"
	u, err := dave.UpdateIssueWithResponse(ctx, "acme", "widgets", mine.Number, client.UpdateIssue{Title: &title})
	want(t, "dave renames his", u, err, 200)
	other := "Bob's, renamed"
	u, err = dave.UpdateIssueWithResponse(ctx, "acme", "widgets", theirs.Number, client.UpdateIssue{Title: &other})
	want(t, "dave renames bob's", u, err, 403)
	a, err := dave.AddIssueAssigneesWithResponse(ctx, "acme", "widgets", mine.Number, client.IssueAssigneeLogins{Assignees: []string{"dave"}})
	want(t, "dave assigns his", a, err, 403)

	// Locked, its author no longer edits it.
	lk, err := alice.LockIssueWithResponse(ctx, "acme", "widgets", mine.Number, client.LockIssue{})
	want(t, "lock", lk, err, 200)
	if got := rights(dave); got["Dave's, renamed"] != [2]bool{false, false} {
		t.Fatalf("dave, locked: %v", got)
	}
	// One item read alone says the same.
	r, err := bob.ListProjectItemsWithResponse(ctx, "acme", n, &client.ListProjectItemsParams{})
	want(t, "bob lists", r, err, 200)
	for _, it := range r.JSON200.Items {
		one, err := bob.GetProjectItemWithResponse(ctx, "acme", n, it.Id)
		want(t, "bob reads one", one, err, 200)
		if vc := one.JSON200.Content.ViewerCan; !vc.Edit || !vc.Triage {
			t.Fatalf("bob, who writes to widgets: %+v", vc)
		}
	}
}
