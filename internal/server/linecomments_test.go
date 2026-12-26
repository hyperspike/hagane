package server_test

import (
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestLineCommentTimeline: a thread started outside a review is in the
// timeline once; its replies aren't.
func TestLineCommentTimeline(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main"})
	want(t, "open", cr, err, 201)
	lc, err := alice.CreatePullReviewCommentWithResponse(ctx, "acme", "widgets", 1, client.CreatePullReviewComment{Body: "Hmm.",
		Path: ptr("pkg/w/w.go"), Line: ptr(1)})
	want(t, "a thread", lc, err, 201)
	rp, err := bob.CreatePullReviewCommentWithResponse(ctx, "acme", "widgets", 1, client.CreatePullReviewComment{Body: "Fixed.",
		InReplyTo: &lc.JSON201.Id})
	want(t, "a reply", rp, err, 201)
	tl, err := alice.ListIssueTimelineWithResponse(ctx, "acme", "widgets", 1, nil)
	want(t, "timeline", tl, err, 200)
	n := 0
	for _, it := range tl.JSON200.Items {
		if it.Kind != client.TimelineLineCommented {
			continue
		}
		n++
		d := *it.Data
		if it.Actor == nil || it.Actor.Login != "alice" || d["comment_id"] != lc.JSON201.Id.String() || d["path"] != "pkg/w/w.go" ||
			d["line"] != float64(1) || d["side"] != "right" {
			t.Fatalf("entry %+v %v", it.Actor, d)
		}
	}
	if n != 1 {
		t.Fatalf("%d line_commented entries", n)
	}
}
