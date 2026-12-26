package server_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestActivity: the org, user and repo feeds show what each caller may
// read, newest first, with their subjects as they are now. bob works in
// widgets (private), dave in site (public); dave can't read widgets, and
// carol, of another enterprise, sees only site.
func TestActivity(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave, carol := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenCarol)
	agent := h.as(fixture.TokenAgentBob)
	git := h.srv.Git
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"bob": 42}
	drain := func() {
		t.Helper()
		if err := h.srv.Pushes(ctx); err != nil {
			t.Fatal(err)
		}
	}
	drain()
	clock := fixture.Now
	git.Clock = func() time.Time { return clock }
	step := func() { h.srv.Advance(time.Minute); clock = clock.Add(time.Minute) }

	r1, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Crash when frobbing"})
	want(t, "widgets#1", r1, err, 201)
	step()
	r2, err := dave.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "Typo on the front page"})
	want(t, "site#1", r2, err, 201)
	step()
	c, err := alice.CreateIssueCommentWithResponse(ctx, "acme", "site", 1, client.IssueCommentBody{Body: "**Also** see [the footer](https://x.example)."})
	want(t, "comment", c, err, 201)
	step()
	pr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Fix the frobber", Head: "feature/x", Base: "main"})
	want(t, "widgets#2", pr, err, 201)
	step()
	git.PushAs(fixture.RepoWidgets, "feature/x", "More", map[string]string{"pkg/w/more.go": "package w\n"}, 42)
	drain()
	step()
	rv, err := alice.CreatePullReviewWithResponse(ctx, "acme", "widgets", 2, client.CreatePullReview{Event: client.ReviewEventApprove,
		Body: ptr("Looks _good_.")})
	want(t, "review", rv, err, 201)
	step()
	ag, err := agent.CreateIssueCommentWithResponse(ctx, "acme", "widgets", 1, client.IssueCommentBody{Body: "Triaged."})
	want(t, "agent comment", ag, err, 201)
	step()
	// Noise the feed leaves out: an edit and a label.
	ed, err := dave.UpdateIssueWithResponse(ctx, "acme", "site", 1, client.UpdateIssue{Body: ptr("More detail.")})
	want(t, "edit", ed, err, 200)

	line := func(it client.ActivityItem) string {
		s := it.Subject
		var what string
		switch s.Kind {
		case client.ActivityKindIssue, client.ActivityKindPull:
			what = fmt.Sprintf("#%d %s", val(s.Number), val(s.Title))
		case client.ActivityKindComment:
			what = fmt.Sprintf("#%d %s: %s", val(s.Issue).Number, val(s.Issue).Title, val(s.Comment).Excerpt)
		case client.ActivityKindReview:
			what = fmt.Sprintf("#%d %s %s: %s", val(s.Pull).Number, val(s.Pull).Title, val(s.Review).State, val(s.Review).Excerpt)
		case client.ActivityKindPush:
			what = fmt.Sprintf("%s %s", val(s.RefKind), strings.TrimPrefix(val(s.Ref), "refs/heads/"))
		}
		return fmt.Sprintf("%s %s %s %s", it.Actor.Login, it.Type, it.Repository.FullName, what)
	}
	type feed func(*client.ClientWithResponses, string, string) (client.ActivityPage, int)
	org := func(c *client.ClientWithResponses, types, before string) (client.ActivityPage, int) {
		p := &client.ListOrgActivityParams{Limit: ptr(100)}
		if types != "" {
			p.Types = &types
		}
		if before != "" {
			p.Before, p.Limit = &before, ptr(2)
		}
		r, err := c.ListOrgActivityWithResponse(ctx, "acme", p)
		if err != nil {
			t.Fatal(err)
		}
		if r.JSON200 == nil {
			return client.ActivityPage{}, r.StatusCode()
		}
		return *r.JSON200, r.StatusCode()
	}
	check := func(name string, f feed, c *client.ClientWithResponses, types string, wantLines ...string) client.ActivityPage {
		t.Helper()
		p, code := f(c, types, "")
		if code != 200 {
			t.Fatalf("%s: %d", name, code)
		}
		var got []string
		for _, it := range p.Items {
			got = append(got, line(it))
		}
		if !slices.Equal(got, wantLines) {
			t.Fatalf("%s:\n got %q\nwant %q", name, got, wantLines)
		}
		return p
	}

	agentLine := "agent-bob issue_comment.created acme/widgets #1 Crash when frobbing: Triaged."
	review := "alice pull_review.submitted acme/widgets #2 Fix the frobber approved: Looks good."
	push := "bob push.updated acme/widgets branch feature/x"
	pull := "bob pull.opened acme/widgets #2 Fix the frobber"
	comment := "alice issue_comment.created acme/site #1 Typo on the front page: Also see the footer."
	site := "dave issue.opened acme/site #1 Typo on the front page"
	widgets := "bob issue.opened acme/widgets #1 Crash when frobbing"

	// Newest first; each caller sees what they may read.
	all := check("org, as bob", org, bob, "", agentLine, review, push, pull, comment, site, widgets)
	check("org, as dave", org, dave, "", comment, site)
	check("org, as carol", org, carol, "", comment, site)
	check("org, as alice", org, alice, "", agentLine, review, push, pull, comment, site, widgets)
	check("org, issues and comments", org, bob, "issues,comments", agentLine, comment, site, widgets)
	check("org, pushes", org, bob, "push", push)

	// The item's shape.
	it := all.Items[0]
	if val(it.Actor.OnBehalfOf) != "bob" || it.Repository.Visibility != client.Private || it.Org == nil || it.Org.Login != "acme" {
		t.Errorf("agent item: %+v", it)
	}
	if p := all.Items[2].Subject; val(p.Before) == "" || val(p.After) == "" || val(p.RefKind) != client.ActivitySubjectRefKindBranch {
		t.Errorf("push subject: %+v", p)
	}
	// The push consumer counted the commit the push added (F3).
	if p := all.Items[2].Subject; val(p.TotalCommits) != 1 || val(p.Forced) || p.Commits == nil || len(*p.Commits) != 1 ||
		(*p.Commits)[0].Message != "More" || (*p.Commits)[0].Sha != val(p.After) {
		t.Errorf("push commits: total %d forced %v commits %+v", val(p.TotalCommits), val(p.Forced), p.Commits)
	}
	if s := all.Items[3].Subject; val(s.BaseRef) != "main" || val(s.HeadRef) != "feature/x" || val(s.State) != client.Open {
		t.Errorf("pull subject: %+v", all.Items[3].Subject)
	}
	if all.NextBefore != nil {
		t.Errorf("one page, but next_before %q", *all.NextBefore)
	}

	// Paging: two at a time, to the end.
	var paged []string
	p, _ := org(bob, "", "")
	before := ""
	for range 10 {
		r, err := bob.ListOrgActivityWithResponse(ctx, "acme", &client.ListOrgActivityParams{Limit: ptr(2), Before: ptrOr(before)})
		want(t, "page", r, err, 200)
		for _, it := range r.JSON200.Items {
			paged = append(paged, line(it))
		}
		if r.JSON200.NextBefore == nil {
			break
		}
		before = *r.JSON200.NextBefore
	}
	var whole []string
	for _, it := range p.Items {
		whole = append(whole, line(it))
	}
	if !slices.Equal(paged, whole) {
		t.Fatalf("paged:\n %q\nwant %q", paged, whole)
	}

	// Filters: a repo, an actor, both.
	byRepo := func(c *client.ClientWithResponses, _, _ string) (client.ActivityPage, int) {
		r, err := c.ListOrgActivityWithResponse(ctx, "acme", &client.ListOrgActivityParams{Repo: ptr("site")})
		if err != nil {
			t.Fatal(err)
		}
		return *r.JSON200, r.StatusCode()
	}
	check("org, repo=site", byRepo, bob, "", comment, site)
	byActor := func(login, repo string) feed {
		return func(c *client.ClientWithResponses, _, _ string) (client.ActivityPage, int) {
			p := &client.ListOrgActivityParams{Actor: &login}
			if repo != "" {
				p.Repo = &repo
			}
			r, err := c.ListOrgActivityWithResponse(ctx, "acme", p)
			if err != nil {
				t.Fatal(err)
			}
			return *r.JSON200, r.StatusCode()
		}
	}
	check("org, actor=alice", byActor("alice", ""), bob, "", review, comment)
	check("org, actor=alice repo=site", byActor("alice", "site"), bob, "", comment)
	check("org, actor=nobody", byActor("nobody", ""), bob, "")

	// The user feed: what they did, and their agents for them.
	user := func(login, inOrg string) feed {
		return func(c *client.ClientWithResponses, types, _ string) (client.ActivityPage, int) {
			p := &client.ListUserActivityParams{}
			if types != "" {
				p.Types = &types
			}
			if inOrg != "" {
				p.Org = &inOrg
			}
			r, err := c.ListUserActivityWithResponse(ctx, login, p)
			if err != nil {
				t.Fatal(err)
			}
			if r.JSON200 == nil {
				return client.ActivityPage{}, r.StatusCode()
			}
			return *r.JSON200, r.StatusCode()
		}
	}
	check("bob, as alice", user("bob", ""), alice, "", agentLine, push, pull, widgets)
	check("bob, as dave", user("bob", ""), dave, "") // all in widgets
	check("alice, as dave", user("alice", ""), dave, "", comment)
	check("alice in acme, as bob", user("alice", "acme"), bob, "", review, comment)
	check("alice in another org", user("alice", "nosuch"), bob, "")
	if _, code := user("nobody", "")(bob, "", ""); code != 404 {
		t.Errorf("unknown user: %d", code)
	}

	// The repo feed.
	repo := func(c *client.ClientWithResponses, types, _ string) (client.ActivityPage, int) {
		r, err := c.ListRepoActivityWithResponse(ctx, "acme", "widgets", &client.ListRepoActivityParams{})
		if err != nil {
			t.Fatal(err)
		}
		if r.JSON200 == nil {
			return client.ActivityPage{}, r.StatusCode()
		}
		return *r.JSON200, r.StatusCode()
	}
	check("widgets, as bob", repo, bob, "", agentLine, review, push, pull, widgets)
	if _, code := repo(dave, "", ""); code != 404 {
		t.Errorf("widgets, as dave: %d", code)
	}

	// Subjects are read live: a new title shows, a deleted comment goes.
	step()
	ti, err := dave.UpdateIssueWithResponse(ctx, "acme", "site", 1, client.UpdateIssue{Title: ptr("Typo on the home page")})
	want(t, "retitle", ti, err, 200)
	dc, err := alice.DeleteIssueCommentWithResponse(ctx, "acme", "site", 1, c.JSON201.Id)
	want(t, "delete comment", dc, err, 204)
	check("org after edits, as dave", org, dave, "", "dave issue.opened acme/site #1 Typo on the home page")

	// A merge from the API: its pull.merged, and not the push Hagane made
	// for it (that event has no actor).
	step()
	mg, err := bob.MergePullWithResponse(ctx, "acme", "widgets", 2, nil, client.MergePull{})
	want(t, "merge", mg, err, 200)
	drain()
	check("pulls after the merge", org, bob, "pulls", "bob pull.merged acme/widgets #2 Fix the frobber", pull)
	check("pushes after the merge", org, bob, "push", push)

	// Bad parameters.
	bad := "pushes"
	if _, code := org(bob, bad, ""); code != 400 {
		t.Errorf("types=%s: %d", bad, code)
	}
	if _, code := org(bob, "", "not-a-cursor"); code != 400 {
		t.Errorf("a bad cursor: %d", code)
	}

	// The dashboard: every org the caller belongs to, and their own repos.
	mine := func(c *client.ClientWithResponses) client.ActivityPage {
		t.Helper()
		r, err := c.ListMyActivityWithResponse(ctx, &client.ListMyActivityParams{Limit: ptr(100)})
		if err != nil || r.JSON200 == nil {
			t.Fatalf("dashboard: %v %d", err, r.StatusCode())
		}
		return *r.JSON200
	}
	ids := func(p client.ActivityPage) []string {
		var out []string
		for _, it := range p.Items {
			out = append(out, it.Id.String())
		}
		return out
	}
	for name, c := range map[string]*client.ClientWithResponses{"bob": bob, "dave": dave} {
		inAcme, _ := org(c, "", "")
		if got, want := ids(mine(c)), ids(inAcme); !slices.Equal(got, want) {
			t.Errorf("%s's dashboard = %v, want acme's %v", name, got, want)
		}
	}
	key := &client.CreateUserRepositoryParams{IdempotencyKey: ptr(client.IdempotencyKeyParam("feed-notes"))}
	if r, err := bob.CreateUserRepositoryWithResponse(ctx, key, client.CreateRepository{Name: "notes", Visibility: ptr(client.Private)}); err != nil || r.StatusCode() != 201 {
		t.Fatalf("a personal repo: %v %d", err, r.StatusCode())
	}
	step()
	n, err := bob.CreateIssueWithResponse(ctx, "bob", "notes", client.CreateIssue{Title: "Groceries"})
	want(t, "an issue in bob's own repo", n, err, 201)
	if got := mine(bob).Items; len(got) == 0 || line(got[0]) != "bob issue.opened bob/notes #1 Groceries" {
		t.Errorf("bob's dashboard doesn't start with his own repo's issue: %v", got)
	}
	for _, it := range mine(dave).Items {
		if it.Repository.FullName == "bob/notes" {
			t.Errorf("dave's dashboard shows bob's private repo: %s", line(it))
		}
	}
}

func ptrOr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
