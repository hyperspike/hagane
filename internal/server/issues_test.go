package server_test

import (
	"slices"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestIssues: issues, labels, milestones, assignees, comments, reactions,
// the lock, the timeline and the outbox, at each permission tier: alice
// owns the org, bob writes widgets (private), dave and carol (another
// enterprise) only read site (public).
func TestIssues(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave, carol := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenCarol)
	anon := h.as("")

	// Labels and milestones: writers manage them.
	mk := func(c *client.ClientWithResponses, repo string, l client.CreateLabel, status int) client.Label {
		t.Helper()
		r, err := c.CreateLabelWithResponse(ctx, "acme", repo, l)
		want(t, "label "+l.Name, r, err, status)
		if r.JSON201 != nil {
			return *r.JSON201
		}
		return client.Label{}
	}
	bug := mk(alice, "widgets", client.CreateLabel{Name: "bug", Color: "D73A4A"}, 201)
	if bug.Color != "#d73a4a" {
		t.Fatalf("label %+v", bug)
	}
	mk(alice, "widgets", client.CreateLabel{Name: "BUG", Color: "#000000"}, 409)
	kindBug := mk(bob, "widgets", client.CreateLabel{Name: "kind/bug", Color: "#ff0000", Exclusive: ptr(true)}, 201)
	kindFeat := mk(bob, "widgets", client.CreateLabel{Name: "kind/feature", Color: "#00ff00", Exclusive: ptr(true)}, 201)
	mk(dave, "widgets", client.CreateLabel{Name: "x", Color: "#000000"}, 404) // can't see widgets
	mk(dave, "site", client.CreateLabel{Name: "x", Color: "#000000"}, 403)    // reads site only
	m, err := alice.CreateMilestoneWithResponse(ctx, "acme", "widgets", client.CreateMilestone{Title: "v1"})
	want(t, "milestone", m, err, 201)
	v1 := m.JSON201.Id

	// Opening issues.
	wi, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "It breaks", Body: ptr("Steps: frob"),
		Labels: &[]string{"Bug", "kind/bug"}, Assignees: &[]string{"bob"}, Milestone: &v1})
	want(t, "bob opens a widgets issue", wi, err, 201)
	w1 := *wi.JSON201
	if w1.Number != 1 || len(w1.Labels) != 2 || len(w1.Assignees) != 1 || w1.Assignees[0].Login != "bob" ||
		w1.Milestone == nil || w1.Milestone.Title != "v1" || w1.Author.Login != "bob" || !w1.ViewerCan.Triage || w1.Milestone.OpenIssues != 1 {
		t.Fatalf("issue %+v", w1)
	}
	if a := h.srv.Last(t); a.Event != "issue.created" || a.Actor != "bob" {
		t.Fatalf("audit %+v", a)
	}
	si, err := dave.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "Typo on the front page"})
	want(t, "dave opens a site issue", si, err, 201)
	s1 := *si.JSON201
	if s1.Number != 1 || s1.ViewerCan.Triage || !s1.ViewerCan.Edit || !s1.ViewerCan.Close || s1.ViewerCan.Delete {
		t.Fatalf("dave's issue %+v", s1)
	}
	r, err := dave.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "x", Labels: &[]string{"bug"}})
	want(t, "dave labels on open: refused, not dropped", r, err, 403)
	r, err = carol.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "From another enterprise"})
	want(t, "carol opens a site issue", r, err, 201)
	if r.JSON201.Number != 2 {
		t.Fatalf("carol's issue %+v", r.JSON201)
	}
	r, err = anon.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "x"})
	want(t, "anonymous", r, err, 401)
	r, err = dave.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "x"})
	want(t, "dave on widgets", r, err, 404)
	r, err = bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "x", Labels: &[]string{"nope"}})
	want(t, "an unknown label", r, err, 400)
	r, err = bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "x", Assignees: &[]string{"dave"}})
	want(t, "assigning someone who can't see it", r, err, 400)
	r, err = bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "x", Labels: &[]string{"kind/bug", "kind/feature"}})
	want(t, "two labels of an exclusive scope", r, err, 400)
	l, err := h.as(fixture.TokenBobReadOnly).ListIssuesWithResponse(ctx, "acme", "widgets", nil)
	want(t, "a repo:read token", l, err, 403)
	if code(t, l.Body) != "insufficient_scope" {
		t.Fatalf("problem %s", l.Body)
	}
	l, err = anon.ListIssuesWithResponse(ctx, "acme", "site", nil)
	want(t, "anonymous lists a public repo's issues", l, err, 200)
	if len(l.JSON200.Items) != 2 || l.JSON200.Items[0].Number != 2 || l.JSON200.Items[1].Author.Login != "dave" {
		t.Fatalf("site issues %+v", l.JSON200.Items)
	}

	// An agent's issue: its human may edit it.
	ai, err := h.as(fixture.TokenAgentBob).CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Found by the agent"})
	want(t, "the agent opens one", ai, err, 201)
	if a := ai.JSON201.Author; a.Kind != client.PrincipalRefKindAgent || a.OnBehalfOf == nil || *a.OnBehalfOf != "bob" || ai.JSON201.Number != 2 {
		t.Fatalf("agent's issue %+v", ai.JSON201)
	}

	// Labels on an issue: a new exclusive label replaces its scope's other.
	al, err := bob.AddIssueLabelsWithResponse(ctx, "acme", "widgets", 1, client.IssueLabelNames{Labels: []string{"kind/feature"}})
	want(t, "add kind/feature", al, err, 200)
	names := func(ls []client.Label) []string {
		var out []string
		for _, l := range ls {
			out = append(out, l.Name)
		}
		return out
	}
	if got := names(al.JSON200.Labels); !slices.Equal(got, []string{"bug", "kind/feature"}) {
		t.Fatalf("labels %v", got)
	}
	sl, err := bob.SetIssueLabelsWithResponse(ctx, "acme", "widgets", 1, client.IssueLabelNames{Labels: []string{"kind/bug", "kind/feature"}})
	want(t, "set two of a scope", sl, err, 400)
	rl, err := bob.RemoveIssueLabelWithResponse(ctx, "acme", "widgets", 1, kindFeat.Id)
	want(t, "remove kind/feature", rl, err, 200)
	rl, err = bob.RemoveIssueLabelWithResponse(ctx, "acme", "widgets", 1, kindBug.Id)
	want(t, "remove one it hasn't", rl, err, 404)
	sl, err = dave.SetIssueLabelsWithResponse(ctx, "acme", "site", 1, client.IssueLabelNames{Labels: []string{}})
	want(t, "dave labels his own", sl, err, 403)

	// Assignees.
	aa, err := bob.AddIssueAssigneesWithResponse(ctx, "acme", "widgets", 1, client.IssueAssigneeLogins{Assignees: []string{"alice"}})
	want(t, "assign alice", aa, err, 200)
	if len(aa.JSON200.Assignees) != 2 {
		t.Fatalf("assignees %+v", aa.JSON200.Assignees)
	}
	ra, err := bob.RemoveIssueAssigneeWithResponse(ctx, "acme", "widgets", 1, "bob")
	want(t, "unassign bob", ra, err, 200)
	ra, err = bob.RemoveIssueAssigneeWithResponse(ctx, "acme", "widgets", 1, "bob")
	want(t, "again", ra, err, 404)

	// Editing and closing: the author, or a triager.
	u, err := dave.UpdateIssueWithResponse(ctx, "acme", "site", 1, client.UpdateIssue{Title: ptr("Typo on the home page")})
	want(t, "dave retitles his", u, err, 200)
	u, err = carol.UpdateIssueWithResponse(ctx, "acme", "site", 1, client.UpdateIssue{Body: ptr("mine now")})
	want(t, "carol edits dave's", u, err, 403)
	u, err = carol.UpdateIssueWithResponse(ctx, "acme", "site", 1, client.UpdateIssue{State: ptr(client.Closed)})
	want(t, "carol closes dave's", u, err, 403)
	u, err = dave.UpdateIssueWithResponse(ctx, "acme", "site", 1, client.UpdateIssue{State: ptr(client.Closed),
		StateReason: ptr(client.UpdateIssueStateReasonNotPlanned)})
	want(t, "dave closes his", u, err, 200)
	if u.JSON200.State != client.Closed || u.JSON200.StateReason == nil || *u.JSON200.StateReason != client.StateReasonNotPlanned || u.JSON200.ClosedBy == nil || u.JSON200.ClosedBy.Login != "dave" {
		t.Fatalf("closed %+v", u.JSON200)
	}
	u, err = dave.UpdateIssueWithResponse(ctx, "acme", "site", 1, client.UpdateIssue{Milestone: &v1})
	want(t, "dave sets a milestone", u, err, 403)
	u, err = alice.UpdateIssueWithResponse(ctx, "acme", "site", 1, client.UpdateIssue{State: ptr(client.Open)})
	want(t, "alice reopens it", u, err, 200)
	if u.JSON200.StateReason == nil || *u.JSON200.StateReason != client.StateReasonReopened || u.JSON200.ClosedBy != nil {
		t.Fatalf("reopened %+v", u.JSON200)
	}
	u, err = bob.UpdateIssueWithResponse(ctx, "acme", "widgets", 2, client.UpdateIssue{Body: ptr("Bob tidies his agent's")})
	want(t, "bob edits his agent's issue", u, err, 200)

	// The lock.
	lk, err := alice.LockIssueWithResponse(ctx, "acme", "site", 1, client.LockIssue{Reason: ptr(client.TooHeated)})
	want(t, "alice locks it", lk, err, 200)
	if !lk.JSON200.Locked || lk.JSON200.ViewerCan.Edit != true {
		t.Fatalf("locked %+v", lk.JSON200)
	}
	g, err := dave.GetIssueWithResponse(ctx, "acme", "site", 1, nil)
	want(t, "dave reads it", g, err, 200)
	if g.JSON200.ViewerCan.Edit || g.JSON200.ViewerCan.Comment {
		t.Fatalf("viewer_can while locked %+v", g.JSON200.ViewerCan)
	}
	c, err := dave.CreateIssueCommentWithResponse(ctx, "acme", "site", 1, client.IssueCommentBody{Body: "but"})
	want(t, "dave comments while locked", c, err, 409)
	u, err = dave.UpdateIssueWithResponse(ctx, "acme", "site", 1, client.UpdateIssue{Title: ptr("x")})
	want(t, "dave edits while locked", u, err, 409)
	rx, err := dave.AddIssueReactionWithResponse(ctx, "acme", "site", 1, client.CreateReaction{Content: client.ReactionPlusOne})
	want(t, "dave reacts while locked", rx, err, 409)
	lk, err = dave.LockIssueWithResponse(ctx, "acme", "site", 1, client.LockIssue{})
	want(t, "dave locks", lk, err, 403)
	c, err = alice.CreateIssueCommentWithResponse(ctx, "acme", "site", 1, client.IssueCommentBody{Body: "Cooling off."})
	want(t, "alice comments while locked", c, err, 201)
	ul, err := alice.UnlockIssueWithResponse(ctx, "acme", "site", 1)
	want(t, "alice unlocks", ul, err, 200)

	// Comments.
	c, err = dave.CreateIssueCommentWithResponse(ctx, "acme", "site", 1, client.IssueCommentBody{Body: "Fixed in my head"})
	want(t, "dave comments", c, err, 201)
	dc := *c.JSON201
	if !dc.ViewerCan.Edit || dc.Author.Login != "dave" {
		t.Fatalf("comment %+v", dc)
	}
	uc, err := carol.UpdateIssueCommentWithResponse(ctx, "acme", "site", 1, dc.Id, client.IssueCommentBody{Body: "no"})
	want(t, "carol edits dave's comment", uc, err, 403)
	uc, err = dave.UpdateIssueCommentWithResponse(ctx, "acme", "site", 1, dc.Id, client.IssueCommentBody{Body: "Fixed for real"})
	want(t, "dave edits his comment", uc, err, 200)
	if uc.JSON200.Body != "Fixed for real" || uc.JSON200.EditedAt == nil {
		t.Fatalf("edited %+v", uc.JSON200)
	}
	cr, err := carol.AddIssueCommentReactionWithResponse(ctx, "acme", "site", 1, dc.Id, client.CreateReaction{Content: client.ReactionHeart})
	want(t, "carol hearts it", cr, err, 200)
	if cr.JSON200.Counts["heart"] != 1 || !slices.Equal(cr.JSON200.Viewer, []client.ReactionContent{client.ReactionHeart}) {
		t.Fatalf("reactions %+v", cr.JSON200)
	}
	dl, err := carol.DeleteIssueCommentWithResponse(ctx, "acme", "site", 1, dc.Id)
	want(t, "carol deletes dave's comment", dl, err, 403)
	lc, err := anon.ListIssueCommentsWithResponse(ctx, "acme", "site", 1, nil)
	want(t, "anonymous reads the comments", lc, err, 200)
	if len(lc.JSON200.Items) != 2 || lc.JSON200.Items[1].Reactions.Counts["heart"] != 1 || lc.JSON200.Items[1].ViewerCan.Edit {
		t.Fatalf("comments %+v", lc.JSON200.Items)
	}
	dl, err = alice.DeleteIssueCommentWithResponse(ctx, "acme", "site", 1, dc.Id)
	want(t, "alice deletes it", dl, err, 204)
	g, err = dave.GetIssueWithResponse(ctx, "acme", "site", 1, nil)
	want(t, "the count", g, err, 200)
	if g.JSON200.Comments != 1 {
		t.Fatalf("comments %d", g.JSON200.Comments)
	}

	// Reactions on the issue.
	for _, who := range []*client.ClientWithResponses{dave, dave, carol} {
		rx, err = who.AddIssueReactionWithResponse(ctx, "acme", "site", 1, client.CreateReaction{Content: client.ReactionPlusOne})
		want(t, "+1", rx, err, 200)
	}
	if rx.JSON200.Counts["+1"] != 2 {
		t.Fatalf("reactions %+v", rx.JSON200)
	}
	rr, err := dave.RemoveIssueReactionWithResponse(ctx, "acme", "site", 1, client.ReactionPlusOne)
	want(t, "dave takes his back", rr, err, 200)
	if rr.JSON200.Counts["+1"] != 1 || len(rr.JSON200.Viewer) != 0 {
		t.Fatalf("reactions %+v", rr.JSON200)
	}
	rr, err = dave.RemoveIssueReactionWithResponse(ctx, "acme", "site", 1, client.ReactionPlusOne)
	want(t, "again", rr, err, 404)

	// The timeline.
	tl, err := dave.ListIssueTimelineWithResponse(ctx, "acme", "site", 1, nil)
	want(t, "timeline", tl, err, 200)
	var kinds []string
	for _, it := range tl.JSON200.Items {
		kinds = append(kinds, string(it.Kind))
	}
	if w := []string{"renamed", "closed", "reopened", "locked", "comment", "unlocked"}; !slices.Equal(kinds, w) {
		t.Fatalf("timeline %v, want %v", kinds, w)
	}
	if it := tl.JSON200.Items[0]; it.Actor == nil || it.Actor.Login != "dave" || it.Data == nil || (*it.Data)["to"] != "Typo on the home page" {
		t.Fatalf("renamed %+v", it)
	}
	if it := tl.JSON200.Items[4]; it.Comment == nil || it.Comment.Body != "Cooling off." || it.Actor.Login != "alice" {
		t.Fatalf("comment %+v", it)
	}

	// Listing and filters.
	list := func(c *client.ClientWithResponses, repo string, p client.ListIssuesParams) []int64 {
		t.Helper()
		l, err := c.ListIssuesWithResponse(ctx, "acme", repo, &p)
		want(t, "list", l, err, 200)
		var out []int64
		for _, i := range l.JSON200.Items {
			out = append(out, i.Number)
		}
		return out
	}
	for what, c := range map[string]struct {
		p    client.ListIssuesParams
		want []int64
	}{
		"open":            {client.ListIssuesParams{}, []int64{2, 1}},
		"labeled bug":     {client.ListIssuesParams{Labels: ptr("BUG")}, []int64{1}},
		"assigned alice":  {client.ListIssuesParams{Assignee: ptr("alice")}, []int64{1}},
		"unassigned":      {client.ListIssuesParams{Assignee: ptr("none")}, []int64{2}},
		"in v1":           {client.ListIssuesParams{Milestone: ptr(v1.String())}, []int64{1}},
		"no milestone":    {client.ListIssuesParams{Milestone: ptr("none")}, []int64{2}},
		"by bob":          {client.ListIssuesParams{Author: ptr("bob")}, []int64{1}},
		"by nobody":       {client.ListIssuesParams{Author: ptr("nobody")}, nil},
		"text":            {client.ListIssuesParams{Q: ptr("frob")}, []int64{1}},
		"oldest first":    {client.ListIssuesParams{Direction: ptr(client.ListIssuesParamsDirectionDirectionAsc)}, []int64{1, 2}},
		"closed":          {client.ListIssuesParams{State: ptr(client.ListIssuesParamsStateIssueStateClosed)}, nil},
		"one page of one": {client.ListIssuesParams{Limit: ptr(1)}, []int64{2}},
	} {
		if got := list(bob, "widgets", c.p); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", what, got, c.want)
		}
	}
	lp, err := bob.ListIssuesWithResponse(ctx, "acme", "widgets", &client.ListIssuesParams{Limit: ptr(1)})
	want(t, "page 1", lp, err, 200)
	lp, err = bob.ListIssuesWithResponse(ctx, "acme", "widgets", &client.ListIssuesParams{Limit: ptr(1), Cursor: lp.JSON200.NextCursor})
	want(t, "page 2", lp, err, 200)
	if len(lp.JSON200.Items) != 1 || lp.JSON200.Items[0].Number != 1 || lp.JSON200.NextCursor != nil {
		t.Fatalf("page 2 %+v", lp.JSON200)
	}

	// Milestones count their issues; deleting one leaves its issues.
	ms, err := bob.ListMilestonesWithResponse(ctx, "acme", "widgets", nil)
	want(t, "milestones", ms, err, 200)
	if len(ms.JSON200.Items) != 1 || ms.JSON200.Items[0].OpenIssues != 1 {
		t.Fatalf("milestones %+v", ms.JSON200.Items)
	}
	um, err := alice.UpdateMilestoneWithResponse(ctx, "acme", "widgets", v1, client.UpdateMilestone{State: ptr(client.Closed)})
	want(t, "close v1", um, err, 200)
	if um.JSON200.ClosedAt == nil {
		t.Fatalf("milestone %+v", um.JSON200)
	}
	dm, err := alice.DeleteMilestoneWithResponse(ctx, "acme", "widgets", v1)
	want(t, "delete v1", dm, err, 204)
	g, err = bob.GetIssueWithResponse(ctx, "acme", "widgets", 1, nil)
	want(t, "issue 1", g, err, 200)
	if g.JSON200.Milestone != nil || len(g.JSON200.Labels) != 1 {
		t.Fatalf("after the milestone went %+v", g.JSON200)
	}

	// Labels: archiving keeps it on issues, deleting takes it off.
	ul2, err := bob.UpdateLabelWithResponse(ctx, "acme", "widgets", bug.Id, client.UpdateLabel{Archived: ptr(true), Name: ptr("defect")})
	want(t, "archive and rename bug", ul2, err, 200)
	if !ul2.JSON200.Archived || ul2.JSON200.Name != "defect" {
		t.Fatalf("label %+v", ul2.JSON200)
	}
	dlb, err := bob.DeleteLabelWithResponse(ctx, "acme", "widgets", bug.Id)
	want(t, "delete it", dlb, err, 204)
	g, err = bob.GetIssueWithResponse(ctx, "acme", "widgets", 1, nil)
	want(t, "issue 1", g, err, 200)
	if len(g.JSON200.Labels) != 0 {
		t.Fatalf("labels after delete %+v", g.JSON200.Labels)
	}

	// Deleting: soft, admins only, and the number isn't reused.
	d, err := bob.DeleteIssueWithResponse(ctx, "acme", "widgets", 2)
	want(t, "bob (write) deletes", d, err, 403)
	d, err = alice.DeleteIssueWithResponse(ctx, "acme", "widgets", 2)
	want(t, "alice (admin) deletes", d, err, 204)
	g, err = bob.GetIssueWithResponse(ctx, "acme", "widgets", 2, nil)
	want(t, "gone", g, err, 404)
	r, err = bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Next"})
	want(t, "the next", r, err, 201)
	if r.JSON201.Number != 3 {
		t.Fatalf("number %d after a delete", r.JSON201.Number)
	}

	// The outbox: events, in order, to those who may read them.
	ev, err := bob.ListRepoEventsWithResponse(ctx, "acme", "widgets", nil)
	want(t, "widgets events", ev, err, 200)
	var types []string
	for _, e := range ev.JSON200.Items {
		types = append(types, e.Type)
		if e.Repository.FullName != "acme/widgets" {
			t.Fatalf("event %+v", e)
		}
	}
	for _, w := range []string{"label.created", "milestone.created", "issue.opened", "issue.labeled", "issue.unlabeled",
		"issue.assigned", "issue.unassigned", "issue.edited", "milestone.edited", "label.edited", "label.deleted", "issue.deleted"} {
		if !slices.Contains(types, w) {
			t.Errorf("no %s in %v", w, types)
		}
	}
	first := ev.JSON200.Items[0]
	if first.Type != "label.created" || first.Actor.Login != "alice" {
		t.Fatalf("first event %+v", first)
	}
	after := ev.JSON200.Items[len(ev.JSON200.Items)-2].Seq
	ev, err = bob.ListRepoEventsWithResponse(ctx, "acme", "widgets", &client.ListRepoEventsParams{After: ptr(after)})
	want(t, "after", ev, err, 200)
	if len(ev.JSON200.Items) != 1 || ev.JSON200.Items[0].Type != "issue.opened" || ev.JSON200.NextAfter != ev.JSON200.Items[0].Seq {
		t.Fatalf("after %d: %+v", after, ev.JSON200)
	}
	if n, ok := ev.JSON200.Items[0].Payload["issue"].(map[string]any)["number"].(float64); !ok || n != 3 {
		t.Fatalf("payload %+v", ev.JSON200.Items[0].Payload)
	}
	ev, err = h.as(fixture.TokenBobReadOnly).ListRepoEventsWithResponse(ctx, "acme", "widgets", nil)
	want(t, "a token without issues:read", ev, err, 200)
	if len(ev.JSON200.Items) != 0 {
		t.Fatalf("a repo:read token saw %d issue events", len(ev.JSON200.Items))
	}
	ev, err = carol.ListRepoEventsWithResponse(ctx, "acme", "site", nil)
	want(t, "carol, site's events", ev, err, 200)
	if len(ev.JSON200.Items) == 0 || ev.JSON200.Items[0].Type != "issue.opened" {
		t.Fatalf("site events %+v", ev.JSON200.Items)
	}

	// An archived repo is read-only.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE repos SET archived = true WHERE id = $1`, fixture.RepoSite); err != nil {
		t.Fatal(err)
	}
	r, err = dave.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "x"})
	want(t, "on an archived repo", r, err, 409)
	if code(t, r.Body) != "archived" {
		t.Fatalf("problem %s", r.Body)
	}
	g, err = dave.GetIssueWithResponse(ctx, "acme", "site", 1, nil)
	want(t, "still readable", g, err, 200)
	if g.JSON200.ViewerCan.Comment || g.JSON200.ViewerCan.Edit {
		t.Fatalf("viewer_can on an archived repo %+v", g.JSON200.ViewerCan)
	}
}
