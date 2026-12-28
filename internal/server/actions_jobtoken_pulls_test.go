package server_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestJobTokenPullsWithoutIssues: as on GitHub, a job token with
// pull-requests: write and no issues permission opens a pull request (it
// was a 500: numbering it needed repo.issues.create), reads, reviews and
// retitles it, but opens no issue and comments on none.
func TestJobTokenPullsWithoutIssues(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	jobs, _ := jobTokens(t, h, "on: push\njobs:\n  pulls:\n    runs-on: linux\n    permissions: {contents: read, pull-requests: write}\n    steps: [{run: echo}]\n", 1)
	job := h.as(jobs["pulls"])
	alice := h.as(fixture.TokenAlice)
	h.srv.Git.Push(fixture.RepoWidgets, "feature/x", "a change", map[string]string{"job.txt": "job\n"})

	cr, err := job.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "a job's", Head: "feature/x", Base: "main"})
	if err != nil || cr.StatusCode() != 201 {
		t.Fatalf("the job opens a pull request: %d %v %s", status(cr, err), err, cr.Body)
	}
	n := cr.JSON201.Number
	g, err := job.GetPullWithResponse(ctx, "acme", "widgets", n)
	want(t, "the job reads it", g, err, 200)
	lp, err := job.ListPullsWithResponse(ctx, "acme", "widgets", nil)
	want(t, "the job lists pull requests", lp, err, 200)
	if len(lp.JSON200.Items) != 1 {
		t.Fatalf("pulls %+v", lp.JSON200.Items)
	}
	rv, err := job.CreatePullReviewWithResponse(ctx, "acme", "widgets", n, client.CreatePullReview{Event: client.ReviewEventComment,
		Body: ptr("from the job")})
	want(t, "the job reviews it", rv, err, 201)
	up, err := job.UpdatePullWithResponse(ctx, "acme", "widgets", n, client.UpdatePull{Title: ptr("a job's, retitled")})
	want(t, "the job retitles it", up, err, 200)

	// Issues are another permission.
	ci, err := job.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "a job's issue"})
	if err != nil || ci.StatusCode() != 403 && ci.StatusCode() != 404 {
		t.Fatalf("the job opens an issue: %d %v %s", status(ci, err), err, ci.Body)
	}
	is, err := alice.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "alice's issue"})
	want(t, "alice's issue", is, err, 201)
	ic, err := job.CreateIssueCommentWithResponse(ctx, "acme", "widgets", is.JSON201.Number, client.IssueCommentBody{Body: "no"})
	if err != nil || ic.StatusCode() != 403 && ic.StatusCode() != 404 {
		t.Fatalf("the job comments on an issue: %d %v %s", status(ic, err), err, ic.Body)
	}

	// In the store: the job's credential numbers a pull request, not an
	// issue.
	var cred, who string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT id::text, principal_id::text FROM credentials WHERE task_id IS NOT NULL`).Scan(&cred, &who); err != nil {
		t.Fatal(err)
	}
	for kind, ok := range map[string]bool{"pull": true, "issue": false} {
		tx, err := h.srv.DB.App.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('hagane.principal_id', $1, true), set_config('hagane.credential_id', $2, true)`, who, cred); err != nil {
			t.Fatal(err)
		}
		_, err = tx.Exec(ctx, `SELECT hagane_next_issue_number($1, $2)`, fixture.RepoWidgets, kind)
		if (err == nil) != ok || err != nil && !strings.Contains(err.Error(), "42501") {
			t.Errorf("numbering a %s: %v", kind, err)
		}
		_ = tx.Rollback(ctx)
	}
}
