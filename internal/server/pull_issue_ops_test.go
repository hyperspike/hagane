package server_test

import (
	"slices"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// okStatus fails unless r answered 2xx.
func okStatus(t *testing.T, what string, r interface {
	StatusCode() int
}, err error, body func() []byte) {
	t.Helper()
	if err != nil || r.StatusCode()/100 != 2 {
		t.Fatalf("%s: %d %v %s", what, status(r, err), err, body())
	}
}

// refused fails unless r answered 403 or 404.
func refused(t *testing.T, what string, r interface {
	StatusCode() int
}, err error, body func() []byte) {
	t.Helper()
	if err != nil || r.StatusCode() != 403 && r.StatusCode() != 404 {
		t.Fatalf("%s: %d %v %s, want 403 or 404", what, status(r, err), err, body())
	}
}

// TestPullsOnlyIssueOps: as on GitHub, the pull request permissions alone
// (an Actions job's pull-requests: write, a token's pulls:write) comment
// on, label, assign, react to and read the timeline of a pull request,
// though those are issue operations, and read the repo's labels; on an
// issue they do none of it.
func TestPullsOnlyIssueOps(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	jobs, _ := jobTokens(t, h, "on: push\njobs:\n  pulls:\n    runs-on: linux\n    permissions: {contents: read, pull-requests: write}\n    steps: [{run: echo}]\n", 1)
	job := h.as(jobs["pulls"])
	alice := h.as(fixture.TokenAlice)
	tok, err := h.ui(fixture.SessionBob).CreateUserTokenWithResponse(ctx, client.CreateUserToken{Name: "pulls", Scopes: &[]string{"repo:read", "pulls:write"}})
	want(t, "a token with pulls:write", tok, err, 201)
	pat := h.as(tok.JSON201.Token)
	h.srv.Git.Push(fixture.RepoWidgets, "feature/x", "a change", map[string]string{"job.txt": "job\n"})

	lb, err := alice.CreateLabelWithResponse(ctx, "acme", "widgets", client.CreateLabel{Name: "bug", Color: "#d73a4a"})
	want(t, "a label", lb, err, 201)
	is, err := alice.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "alice's issue"})
	want(t, "alice's issue", is, err, 201)
	issue := is.JSON201.Number
	ac, err := alice.CreateIssueCommentWithResponse(ctx, "acme", "widgets", issue, client.IssueCommentBody{Body: "alice's"})
	want(t, "alice's comment on her issue", ac, err, 201)

	cr, err := job.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "a job's", Head: "feature/x", Base: "main"})
	want(t, "the job opens a pull request", cr, err, 201)
	pull := cr.JSON201.Number
	pc, err := alice.CreateIssueCommentWithResponse(ctx, "acme", "widgets", pull, client.IssueCommentBody{Body: "alice on the pull request"})
	want(t, "alice's comment on the pull request", pc, err, 201)

	for _, c := range []struct {
		who string
		cl  *client.ClientWithResponses
	}{{"the job", job}, {"pulls:write", pat}} {
		who, cl := c.who, c.cl

		// 1. Comments.
		mc, err := cl.CreateIssueCommentWithResponse(ctx, "acme", "widgets", pull, client.IssueCommentBody{Body: who + " comments"})
		okStatus(t, who+" comments on the pull request", mc, err, func() []byte { return mc.Body })
		lc, err := cl.ListIssueCommentsWithResponse(ctx, "acme", "widgets", pull, nil)
		okStatus(t, who+" lists its comments", lc, err, func() []byte { return lc.Body })
		if len(lc.JSON200.Items) < 2 {
			t.Fatalf("%s: comments %s", who, lc.Body)
		}
		uc, err := cl.UpdateIssueCommentWithResponse(ctx, "acme", "widgets", pull, mc.JSON201.Id, client.IssueCommentBody{Body: who + " edits"})
		okStatus(t, who+" edits its comment", uc, err, func() []byte { return uc.Body })

		// 3. Reactions, on the pull request and on alice's comment.
		ar, err := cl.AddIssueReactionWithResponse(ctx, "acme", "widgets", pull, client.CreateReaction{Content: client.ReactionHeart})
		okStatus(t, who+" reacts to the pull request", ar, err, func() []byte { return ar.Body })
		acr, err := cl.AddIssueCommentReactionWithResponse(ctx, "acme", "widgets", pull, pc.JSON201.Id, client.CreateReaction{Content: client.ReactionHeart})
		okStatus(t, who+" reacts to alice's comment", acr, err, func() []byte { return acr.Body })
		lc, err = cl.ListIssueCommentsWithResponse(ctx, "acme", "widgets", pull, nil)
		okStatus(t, who+" lists the comments again", lc, err, func() []byte { return lc.Body })
		i := slices.IndexFunc(lc.JSON200.Items, func(x client.IssueComment) bool { return x.Id == pc.JSON201.Id })
		if i < 0 || lc.JSON200.Items[i].Reactions.Counts["heart"] == 0 {
			t.Fatalf("%s: its reaction reads back: %s", who, lc.Body)
		}
		rr, err := cl.RemoveIssueReactionWithResponse(ctx, "acme", "widgets", pull, client.ReactionHeart)
		okStatus(t, who+" takes its reaction back", rr, err, func() []byte { return rr.Body })
		rcr, err := cl.RemoveIssueCommentReactionWithResponse(ctx, "acme", "widgets", pull, pc.JSON201.Id, client.ReactionHeart)
		okStatus(t, who+" takes its comment reaction back", rcr, err, func() []byte { return rcr.Body })

		// The timeline.
		tl, err := cl.ListIssueTimelineWithResponse(ctx, "acme", "widgets", pull, nil)
		okStatus(t, who+" reads the timeline", tl, err, func() []byte { return tl.Body })
		if !slices.ContainsFunc(tl.JSON200.Items, func(x client.TimelineItem) bool { return x.Comment != nil }) {
			t.Fatalf("%s: the timeline has no comments: %s", who, tl.Body)
		}

		dc, err := cl.DeleteIssueCommentWithResponse(ctx, "acme", "widgets", pull, mc.JSON201.Id)
		okStatus(t, who+" deletes its comment", dc, err, func() []byte { return dc.Body })

		// 2. Labels and assignees, which read back.
		ll, err := cl.ListLabelsWithResponse(ctx, "acme", "widgets", nil)
		okStatus(t, who+" lists the repo's labels", ll, err, func() []byte { return ll.Body })
		if len(ll.JSON200.Items) == 0 {
			t.Fatalf("%s: no labels: %s", who, ll.Body)
		}
		al, err := cl.AddIssueLabelsWithResponse(ctx, "acme", "widgets", pull, client.IssueLabelNames{Labels: []string{"bug"}})
		okStatus(t, who+" labels the pull request", al, err, func() []byte { return al.Body })
		if len(al.JSON200.Labels) != 1 || al.JSON200.Labels[0].Name != "bug" {
			t.Fatalf("%s: labels read back %s", who, al.Body)
		}
		rl, err := cl.RemoveIssueLabelWithResponse(ctx, "acme", "widgets", pull, lb.JSON201.Id)
		okStatus(t, who+" unlabels it", rl, err, func() []byte { return rl.Body })
		sl, err := cl.SetIssueLabelsWithResponse(ctx, "acme", "widgets", pull, client.IssueLabelNames{Labels: []string{"bug"}})
		okStatus(t, who+" sets its labels", sl, err, func() []byte { return sl.Body })
		if len(sl.JSON200.Labels) != 1 {
			t.Fatalf("%s: labels set %s", who, sl.Body)
		}
		aa, err := cl.AddIssueAssigneesWithResponse(ctx, "acme", "widgets", pull, client.IssueAssigneeLogins{Assignees: []string{"alice"}})
		okStatus(t, who+" assigns it", aa, err, func() []byte { return aa.Body })
		if len(aa.JSON200.Assignees) != 1 || aa.JSON200.Assignees[0].Login != "alice" {
			t.Fatalf("%s: assignees read back %s", who, aa.Body)
		}
		ra, err := cl.RemoveIssueAssigneeWithResponse(ctx, "acme", "widgets", pull, "alice")
		okStatus(t, who+" unassigns it", ra, err, func() []byte { return ra.Body })

		// Asking for reviews is a pull request's triage too.
		rq, err := cl.RequestPullReviewersWithResponse(ctx, "acme", "widgets", pull, client.PullReviewerLogins{Reviewers: &[]string{"alice"}})
		okStatus(t, who+" asks alice to review", rq, err, func() []byte { return rq.Body })
		rrq, err := cl.RemovePullReviewRequestWithResponse(ctx, "acme", "widgets", pull, "alice")
		okStatus(t, who+" takes the request back", rrq, err, func() []byte { return rrq.Body })

		// 4. Search finds the pull request, and not the issue.
		se, err := cl.SearchIssuesWithResponse(ctx, &client.SearchIssuesParams{Q: "repo:acme/widgets"})
		okStatus(t, who+" searches", se, err, func() []byte { return se.Body })
		if len(se.JSON200.Items) != 1 || se.JSON200.Items[0].Number != pull {
			t.Fatalf("%s: search finds %s", who, se.Body)
		}

		// None of it on an issue.
		ic, err := cl.CreateIssueCommentWithResponse(ctx, "acme", "widgets", issue, client.IssueCommentBody{Body: "no"})
		refused(t, who+" comments on an issue", ic, err, func() []byte { return ic.Body })
		lic, err := cl.ListIssueCommentsWithResponse(ctx, "acme", "widgets", issue, nil)
		refused(t, who+" lists an issue's comments", lic, err, func() []byte { return lic.Body })
		uic, err := cl.UpdateIssueCommentWithResponse(ctx, "acme", "widgets", issue, ac.JSON201.Id, client.IssueCommentBody{Body: "no"})
		refused(t, who+" edits an issue's comment", uic, err, func() []byte { return uic.Body })
		dic, err := cl.DeleteIssueCommentWithResponse(ctx, "acme", "widgets", issue, ac.JSON201.Id)
		refused(t, who+" deletes an issue's comment", dic, err, func() []byte { return dic.Body })
		il, err := cl.AddIssueLabelsWithResponse(ctx, "acme", "widgets", issue, client.IssueLabelNames{Labels: []string{"bug"}})
		refused(t, who+" labels an issue", il, err, func() []byte { return il.Body })
		isl, err := cl.SetIssueLabelsWithResponse(ctx, "acme", "widgets", issue, client.IssueLabelNames{Labels: []string{"bug"}})
		refused(t, who+" sets an issue's labels", isl, err, func() []byte { return isl.Body })
		ia, err := cl.AddIssueAssigneesWithResponse(ctx, "acme", "widgets", issue, client.IssueAssigneeLogins{Assignees: []string{"alice"}})
		refused(t, who+" assigns an issue", ia, err, func() []byte { return ia.Body })
		ir, err := cl.AddIssueReactionWithResponse(ctx, "acme", "widgets", issue, client.CreateReaction{Content: client.ReactionHeart})
		refused(t, who+" reacts to an issue", ir, err, func() []byte { return ir.Body })
		icr, err := cl.AddIssueCommentReactionWithResponse(ctx, "acme", "widgets", issue, ac.JSON201.Id, client.CreateReaction{Content: client.ReactionHeart})
		refused(t, who+" reacts to an issue's comment", icr, err, func() []byte { return icr.Body })
		it, err := cl.ListIssueTimelineWithResponse(ctx, "acme", "widgets", issue, nil)
		refused(t, who+" reads an issue's timeline", it, err, func() []byte { return it.Body })
		gi, err := cl.GetIssueWithResponse(ctx, "acme", "widgets", issue, nil)
		refused(t, who+" reads an issue", gi, err, func() []byte { return gi.Body })
		ci, err := cl.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "no"})
		refused(t, who+" opens an issue", ci, err, func() []byte { return ci.Body })
		// A number with nothing is refused alike.
		nn, err := cl.ListIssueCommentsWithResponse(ctx, "acme", "widgets", 999, nil)
		refused(t, who+" lists a missing number's comments", nn, err, func() []byte { return nn.Body })
	}

	// Nobody's role widens: dave, with the read role, comments on the pull
	// request but labels it no more than before, by either permission.
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO repo_grants (repo_id, principal_id, role_id)
		SELECT $1, $2, r.id FROM roles r WHERE r.enterprise_id IS NULL AND r.level = 'repo' AND r.name = 'read'`, fixture.RepoWidgets, fixture.Dave); err != nil {
		t.Fatal(err)
	}
	dave := h.as(fixture.TokenDave)
	dc, err := dave.CreateIssueCommentWithResponse(ctx, "acme", "widgets", pull, client.IssueCommentBody{Body: "dave"})
	want(t, "dave comments on the pull request", dc, err, 201)
	dl, err := dave.AddIssueLabelsWithResponse(ctx, "acme", "widgets", pull, client.IssueLabelNames{Labels: []string{"bug"}})
	refused(t, "dave labels the pull request", dl, err, func() []byte { return dl.Body })
	dr, err := dave.RequestPullReviewersWithResponse(ctx, "acme", "widgets", pull, client.PullReviewerLogins{Reviewers: &[]string{"alice"}})
	refused(t, "dave asks for a review", dr, err, func() []byte { return dr.Body })

	// The issue kept nothing of theirs.
	gi, err := alice.GetIssueWithResponse(ctx, "acme", "widgets", issue, nil)
	want(t, "alice reads her issue", gi, err, 200)
	if len(gi.JSON200.Labels) != 0 || len(gi.JSON200.Assignees) != 0 || gi.JSON200.Comments != 1 {
		t.Fatalf("the issue: %s", gi.Body)
	}
}

// TestReadsKind: hagane_reads_kind, which search, references, notifications
// and chat go by, reads a pull request by either permission and an issue
// by the issue one alone.
func TestReadsKind(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, c := range []struct {
		perms, kind string
		want        bool
	}{
		{"{repo.issues.read}", "issue", true},
		{"{repo.pulls.read}", "issue", false},
		{"{repo.issues.read}", "pull", true},
		{"{repo.pulls.read}", "pull", true},
		{"{repo.metadata.read}", "pull", false},
		{"{}", "issue", false},
	} {
		var got bool
		if err := h.srv.DB.Super.QueryRow(ctx, `SELECT hagane_reads_kind($1::text[], $2)`, c.perms, c.kind).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("hagane_reads_kind(%s, %s) = %t", c.perms, c.kind, got)
		}
	}
}
