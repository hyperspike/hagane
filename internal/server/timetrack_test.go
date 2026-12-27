package server_test

import (
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestTimeTracking: estimates and time spent by the API and by a
// triager's comment, summed on the issue and its milestone, and on the
// timeline; a reader's /spend is only text.
func TestTimeTracking(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	ms, err := alice.CreateMilestoneWithResponse(ctx, "acme", "site", client.CreateMilestone{Title: "M1"})
	want(t, "milestone", ms, err, 201)
	is, err := alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "Timed", Milestone: &ms.JSON201.Id})
	want(t, "issue", is, err, 201)
	n := is.JSON201.Number

	e, err := alice.SetIssueEstimateWithResponse(ctx, "acme", "site", n, client.SetIssueEstimate{Minutes: 240})
	want(t, "estimate", e, err, 200)
	a, err := alice.AddIssueTimeWithResponse(ctx, "acme", "site", n, client.AddIssueTime{Minutes: 30, Note: ptr("review")})
	want(t, "time", a, err, 201)
	d, err := dave.AddIssueTimeWithResponse(ctx, "acme", "site", n, client.AddIssueTime{Minutes: 30})
	want(t, "dave can't", d, err, 403)
	c, err := alice.CreateIssueCommentWithResponse(ctx, "acme", "site", n, client.IssueCommentBody{Body: "Done.\n/spend 1h 30m\n/estimate 1d"})
	want(t, "comment", c, err, 201)
	c, err = dave.CreateIssueCommentWithResponse(ctx, "acme", "site", n, client.IssueCommentBody{Body: "/spend 8h"})
	want(t, "dave's comment", c, err, 201)

	g, err := dave.GetIssueTimeWithResponse(ctx, "acme", "site", n)
	want(t, "read", g, err, 200)
	if deref(g.JSON200.EstimateMinutes) != 480 || g.JSON200.SpentMinutes != 120 || len(g.JSON200.Entries) != 2 || g.JSON200.Entries[1].CommentId == nil ||
		g.JSON200.Entries[0].User == nil || g.JSON200.Entries[0].User.Login != "alice" {
		t.Fatalf("time %+v", g.JSON200)
	}
	m, err := alice.ListMilestonesWithResponse(ctx, "acme", "site", nil)
	want(t, "milestones", m, err, 200)
	if len(m.JSON200.Items) != 1 || deref(m.JSON200.Items[0].EstimateMinutes) != 480 || deref(m.JSON200.Items[0].SpentMinutes) != 120 {
		t.Errorf("milestones %+v", m.JSON200.Items)
	}
	tl, err := alice.ListIssueTimelineWithResponse(ctx, "acme", "site", n, nil)
	want(t, "timeline", tl, err, 200)
	kinds := map[client.TimelineItemKind]int{}
	for _, x := range tl.JSON200.Items {
		kinds[x.Kind]++
	}
	if kinds[client.TimelineEstimated] != 2 || kinds[client.TimelineTimeSpent] != 2 {
		t.Errorf("timeline kinds %v", kinds)
	}
	del, err := alice.DeleteIssueTimeWithResponse(ctx, "acme", "site", n, g.JSON200.Entries[0].Id)
	want(t, "delete", del, err, 204)
	z, err := alice.SetIssueEstimateWithResponse(ctx, "acme", "site", n, client.SetIssueEstimate{Minutes: 0})
	want(t, "clear", z, err, 200)
	if z.JSON200.EstimateMinutes != nil || z.JSON200.SpentMinutes != 90 {
		t.Errorf("after %+v", z.JSON200)
	}
}
