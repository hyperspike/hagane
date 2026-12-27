package server_test

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

type inboxHarness struct {
	refsHarness
}

func newInboxHarness(t *testing.T) inboxHarness {
	h := inboxHarness{refsHarness{newHarness(t), t}}
	h.notify() // the first run starts from now
	return h
}

func (h inboxHarness) notify() {
	h.t.Helper()
	if err := h.srv.Notifications(ctx); err != nil {
		h.t.Fatal(err)
	}
}

func (h inboxHarness) list(c *client.ClientWithResponses, state client.ListNotificationsParamsState) []client.Notification {
	h.t.Helper()
	h.notify()
	r, err := c.ListNotificationsWithResponse(ctx, &client.ListNotificationsParams{State: &state})
	want(h.t, "inbox", r, err, 200)
	return r.JSON200.Items
}

// unread is c's unread threads, as "repo#n reason event by actor", then
// marks them done. Access entries are marked done unlisted.
func (h inboxHarness) unread(c *client.ClientWithResponses) []string {
	h.t.Helper()
	out := []string{}
	for _, n := range h.list(c, client.ListUnread) {
		if n.Subject == client.SubjectAccess {
			// Being given access is TestAccessAnnouncements'.
			h.mark(c, n, client.MarkDone)
			continue
		}
		out = append(out, fmt.Sprintf("%s#%d %s %s by %s", strings.TrimPrefix(n.Repository, "acme/"), n.Number, n.Reason, n.Event, n.Actor.Login))
		h.mark(c, n, client.MarkDone)
	}
	return out
}

func (h inboxHarness) mark(c *client.ClientWithResponses, n client.Notification, s client.MarkNotificationState) int64 {
	h.t.Helper()
	r, err := c.MarkNotificationWithResponse(ctx, n.Id, client.MarkNotification{State: s, Seen: n.UpdatedAt})
	want(h.t, "mark", r, err, 200)
	return r.JSON200.Marked
}

func (h inboxHarness) check(what string, c *client.ClientWithResponses, want ...string) {
	h.t.Helper()
	if got := h.unread(c); !slices.Equal(got, want) {
		h.t.Errorf("%s: %q, want %q", what, got, want)
	}
}

func (h inboxHarness) comment(c *client.ClientWithResponses, repo string, n int64, body string) uuid.UUID {
	h.t.Helper()
	r, err := c.CreateIssueCommentWithResponse(ctx, "acme", repo, n, client.IssueCommentBody{Body: body})
	want(h.t, "comment", r, err, 201)
	return r.JSON201.Id
}

func (h inboxHarness) follow(c *client.ClientWithResponses, repo string, n int64, l client.IssueSubscriptionLevel) {
	h.t.Helper()
	r, err := c.SetIssueSubscriptionWithResponse(ctx, "acme", repo, n, client.IssueSubscription{Level: l})
	want(h.t, "subscribe", r, err, 200)
}

func (h inboxHarness) watch(c *client.ClientWithResponses, repo string, l client.RepoSubscriptionLevel) {
	h.t.Helper()
	r, err := c.SetRepoSubscriptionWithResponse(ctx, "acme", repo, client.RepoSubscription{Level: l})
	want(h.t, "watch", r, err, 200)
}

// TestNotificationReasons: who is told of what, and why.
func TestNotificationReasons(t *testing.T) {
	t.Parallel()
	h := newInboxHarness(t)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)

	// Named, once; code and whoever wrote it don't count; nobody else hears.
	n := h.issue(alice, "site", "Hello", "@bob @BOB `@dave` @alice @nobody")
	at := "site#" + strconv.Itoa(int(n))
	h.check("bob is named", bob, at+" mention issue.opened by alice")
	h.check("dave is in code", dave)
	h.check("alice wrote it", alice)

	// An edit tells only whom it newly names.
	u, err := alice.UpdateIssueWithResponse(ctx, "acme", "site", n, client.UpdateIssue{Body: ptr("@bob and @dave")})
	want(t, "edit", u, err, 200)
	h.check("named before", bob)
	h.check("newly named", dave, at+" mention issue.edited by alice")
	u, err = alice.UpdateIssueWithResponse(ctx, "acme", "site", n, client.UpdateIssue{Title: ptr("Hello, all")})
	want(t, "retitle", u, err, 200)
	h.check("a new title", bob)

	// Its author hears of comments, those who commented too.
	c := h.comment(bob, "site", n, "Hi")
	got := h.list(alice, client.ListUnread)
	if len(got) != 1 || got[0].CommentId == nil || *got[0].CommentId != c || got[0].Title != "Hello, all" {
		t.Errorf("alice's: %+v", got)
	}
	h.check("the author", alice, at+" author issue_comment.created by bob")
	h.check("whoever commented", bob)
	h.comment(dave, "site", n, "And me")
	h.check("one who took part", bob, at+" participating issue_comment.created by dave")

	// Unread, the more personal reason stays, and the thread is one row.
	h.comment(alice, "site", n, "@bob?")
	h.comment(dave, "site", n, "bob is out")
	h.check("two at once", bob, at+" mention issue_comment.created by dave")

	// Assigned: only them.
	a, err := alice.AddIssueAssigneesWithResponse(ctx, "acme", "site", n, client.IssueAssigneeLogins{Assignees: []string{"bob"}})
	want(t, "assign", a, err, 200)
	h.check("assigned", bob, at+" assigned issue.assigned by alice")
	h.unread(dave)
	st := client.Closed
	u, err = alice.UpdateIssueWithResponse(ctx, "acme", "site", n, client.UpdateIssue{State: &st})
	want(t, "close", u, err, 200)
	h.check("closed", dave, at+" participating issue.closed by alice")
}

// TestNotificationsPrivate: nobody hears of what they can't read, then or
// later.
func TestNotificationsPrivate(t *testing.T) {
	t.Parallel()
	h := newInboxHarness(t)
	alice, bob, dave, carol := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenCarol)
	h.issue(alice, "widgets", "Secret", "@bob @dave @carol")
	var rows int
	h.notify()
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM notifications`).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("%d notifications made, want bob's alone (%v)", rows, err)
	}
	if got := h.list(dave, client.ListInbox); len(got) != 0 {
		t.Errorf("dave: %+v", got)
	}
	if got := h.list(carol, client.ListInbox); len(got) != 0 {
		t.Errorf("carol: %+v", got)
	}
	if got := h.list(bob, client.ListInbox); len(got) != 1 {
		t.Fatalf("bob: %+v", got)
	}
	// Bob loses the repo: the thread, and the count, are gone.
	if _, err := h.srv.DB.Super.Exec(ctx, `DELETE FROM repo_grants WHERE principal_id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	if got := h.list(bob, client.ListInbox); len(got) != 0 {
		t.Errorf("bob, without the repo: %+v", got)
	}
	n, err := bob.CountNotificationsWithResponse(ctx, nil)
	want(t, "count", n, err, 200)
	if n.JSON200.Unread != 0 {
		t.Errorf("bob counts %d", n.JSON200.Unread)
	}
	anon, err := h.as("").ListNotificationsWithResponse(ctx, nil)
	want(t, "anonymous", anon, err, 401)
}

// TestSubscriptions: muting beats being named, a followed thread beats an
// ignored repo, and watching hears of everything.
func TestSubscriptions(t *testing.T) {
	t.Parallel()
	h := newInboxHarness(t)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	n := h.issue(alice, "site", "One", "")
	at := "site#" + strconv.Itoa(int(n))
	h.watch(dave, "site", client.RepoWatching)
	h.comment(alice, "site", n, "Hm")
	h.check("watching", dave, at+" watching issue_comment.created by alice")
	h.check("not watching", bob)

	h.follow(bob, "site", n, client.ThreadSubscribed)
	h.follow(dave, "site", n, client.ThreadMuted)
	h.comment(alice, "site", n, "@dave")
	h.check("subscribed", bob, at+" subscribed issue_comment.created by alice")
	h.check("muted, and named", dave)

	h.watch(bob, "site", client.RepoIgnored)
	other := h.issue(alice, "site", "Two", "@bob")
	h.check("ignores the repo", bob)
	h.comment(alice, "site", n, "More")
	h.check("but follows this", bob, at+" subscribed issue_comment.created by alice")

	h.watch(bob, "site", client.RepoParticipating)
	h.comment(alice, "site", other, "@bob")
	h.check("back to the default", bob, "site#"+strconv.Itoa(int(other))+" mention issue_comment.created by alice")
	g, err := dave.GetIssueSubscriptionWithResponse(ctx, "acme", "site", n)
	want(t, "dave's", g, err, 200)
	if g.JSON200.Level != client.ThreadStateMuted || g.JSON200.Notification == nil || *g.JSON200.Notification != client.NotificationDone || g.JSON200.NotifiedAt == nil {
		t.Errorf("dave's subscription %+v", g.JSON200)
	}
	r, err := h.as(fixture.TokenDave).SetRepoSubscriptionWithResponse(ctx, "acme", "widgets", client.RepoSubscription{Level: client.RepoWatching})
	want(t, "a repo dave can't see", r, err, 404)
	s, err := h.as("").SetRepoSubscriptionWithResponse(ctx, "acme", "site", client.RepoSubscription{Level: client.RepoWatching})
	want(t, "anonymous", s, err, 401)
}

// TestMarkNotifications: read and done, never what came since, and only
// one's own.
func TestMarkNotifications(t *testing.T) {
	t.Parallel()
	h := newInboxHarness(t)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	a := h.issue(alice, "site", "A", "@bob")
	h.srv.Advance(time.Minute)
	h.issue(alice, "site", "B", "@bob")
	h.srv.Advance(time.Minute)
	h.issue(alice, "site", "C", "@bob")
	all := h.list(bob, client.ListUnread)
	if len(all) != 3 || all[0].Title != "C" {
		t.Fatalf("inbox %+v", all)
	}
	// By page.
	lim, seen := 1, []string{}
	var cur *string
	for {
		p, err := bob.ListNotificationsWithResponse(ctx, &client.ListNotificationsParams{Limit: &lim, Cursor: cur})
		want(t, "page", p, err, 200)
		seen = append(seen, p.JSON200.Items[0].Title)
		if cur = p.JSON200.NextCursor; cur == nil {
			break
		}
	}
	if !slices.Equal(seen, []string{"C", "B", "A"}) {
		t.Errorf("pages %v", seen)
	}

	old := all[2]
	if m := h.mark(dave, old, client.MarkDone); m != 0 {
		t.Errorf("dave marked %d of bob's", m)
	}
	h.srv.Advance(time.Minute)
	h.comment(alice, "site", a, "@bob again")
	h.notify()
	if m := h.mark(bob, old, client.MarkRead); m != 0 {
		t.Error("marked what came since read")
	}
	now := h.list(bob, client.ListUnread)
	if len(now) != 3 || now[0].Title != "A" {
		t.Fatalf("new activity comes first: %+v", now)
	}
	if m := h.mark(bob, now[0], client.MarkRead); m != 1 {
		t.Errorf("marked %d", m)
	}
	c, err := bob.CountNotificationsWithResponse(ctx, nil)
	want(t, "count", c, err, 200)
	if c.JSON200.Unread != 2 || c.JSON200.More || len(h.list(bob, client.ListInbox)) != 3 {
		t.Errorf("count %+v", c.JSON200)
	}
	m, err := bob.MarkNotificationsWithResponse(ctx, client.MarkNotification{State: client.MarkDone, Seen: now[0].UpdatedAt})
	want(t, "all done", m, err, 200)
	if m.JSON200.Marked != 3 || len(h.list(bob, client.ListInbox)) != 0 || len(h.list(bob, client.ListDone)) != 3 {
		t.Errorf("marked %d", m.JSON200.Marked)
	}
	h.comment(alice, "site", a, "@bob, once more")
	h.check("done comes back", bob, "site#"+strconv.Itoa(int(a))+" mention issue_comment.created by alice")
}

// TestReviewNotifications: reviews asked for, given, pending and merged;
// teams, with the teams below them, but not at an agent's word.
func TestReviewNotifications(t *testing.T) {
	t.Parallel()
	h := newInboxHarness(t)
	_, tok := addErin(t, h.harness)
	alice, bob, erin := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(tok)
	for _, x := range [][2]string{{"eng", ""}, {"db", "eng"}} {
		body := client.CreateTeam{Name: x[0]}
		if x[1] != "" {
			body.Parent = &x[1]
		}
		c, err := alice.CreateTeamWithResponse(ctx, "acme", body)
		want(t, "create "+x[0], c, err, 201)
	}
	sr, err := alice.SetTeamRepositoryWithResponse(ctx, "acme", "eng", "widgets", client.SetTeamRepository{Role: "write"})
	want(t, "eng writes widgets", sr, err, 200)
	am, err := alice.AddTeamMemberWithResponse(ctx, "acme", "db", "erin", client.SetTeamMember{})
	want(t, "erin on db", am, err, 204)

	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main", Body: ptr("cc @acme/eng")})
	want(t, "open", cr, err, 201)
	n := cr.JSON201.Issue.Number
	at := "widgets#" + strconv.Itoa(int(n))
	h.check("her team's parent is named", erin, at+" team_mention pull.opened by bob")
	rq, err := bob.RequestPullReviewersWithResponse(ctx, "acme", "widgets", n, client.PullReviewerLogins{Reviewers: &[]string{"alice"}, TeamReviewers: &[]string{"eng"}})
	want(t, "ask", rq, err, 200)
	h.check("asked", alice, at+" review_requested pull.review_requested by bob")
	h.check("her team is asked", erin, at+" review_requested pull.review_requested by bob")

	// A pending review tells nobody; submitted, its line comments count.
	rv, err := alice.CreatePullReviewWithResponse(ctx, "acme", "widgets", n, client.CreatePullReview{Event: client.ReviewEventPending})
	want(t, "pending", rv, err, 201)
	lc, err := alice.CreatePullReviewCommentWithResponse(ctx, "acme", "widgets", n, client.CreatePullReviewComment{Body: "@erin?", Path: ptr("pkg/w/w.go"),
		Line: ptr(1), ReviewId: &rv.JSON201.Id})
	want(t, "its comment", lc, err, 201)
	h.check("pending", erin)
	h.check("pending, the author", bob)
	s, err := alice.SubmitPullReviewWithResponse(ctx, "acme", "widgets", n, rv.JSON201.Id, client.SubmitPullReview{Event: client.SubmitPullReviewEvent("comment")})
	want(t, "submit", s, err, 200)
	h.check("submitted", erin, at+" mention pull_review.submitted by alice")
	h.check("submitted, the author", bob, at+" author pull_review.submitted by alice")

	// Bob's agent: named, it hears; it can't page a team, and its thread's
	// news goes to bob.
	agent := h.as(fixture.TokenAgentBob)
	var login string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT login FROM principals WHERE id = $1`, fixture.AgentBob).Scan(&login); err != nil {
		t.Fatal(err)
	}
	h.comment(agent, "widgets", n, "@acme/eng @alice")
	h.check("an agent names her team", erin)
	h.check("and alice", alice, at+" mention issue_comment.created by "+login)
	h.check("bob hears of his agent", bob, at+" author issue_comment.created by "+login)
	h.comment(alice, "widgets", n, "Thanks")
	h.check("an agent isn't told of threads", agent)
	h.comment(alice, "widgets", n, "@"+login+" go on")
	h.check("only of its name", agent, at+" mention issue_comment.created by alice")
	h.unread(bob)

	m, err := bob.MergePullWithResponse(ctx, "acme", "widgets", n, nil, client.MergePull{})
	want(t, "merge", m, err, 200)
	got := h.list(alice, client.ListUnread)
	if len(got) != 1 || got[0].Event != "pull.merged" || !got[0].Merged || !got[0].PullRequest {
		t.Errorf("merged: %+v", got)
	}
}

// TestNotifyOnce: a second worker, or a replay, tells nobody twice, and one
// post names at most 20.
func TestNotifyOnce(t *testing.T) {
	t.Parallel()
	h := newInboxHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	h.issue(alice, "site", "One", "@bob")
	h.check("told", bob, "site#1 mention issue.opened by alice")
	var moved bool
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT hagane_notify_advance(enterprise_id, seq) FROM notification_cursors WHERE enterprise_id = $1`,
		fixture.EnterpriseAcme).Scan(&moved); err != nil || moved {
		t.Fatalf("the cursor moved again: %v %v", moved, err)
	}
	h.check("again", bob)
	many := ""
	for i := range 25 {
		many += fmt.Sprintf("@p%d ", i)
	}
	h.issue(alice, "site", "Many", many+"@bob")
	h.check("the 26th named", bob)
}

// TestMentionable: people who can read the repo, for those of its
// enterprise.
func TestMentionable(t *testing.T) {
	t.Parallel()
	h := newInboxHarness(t)
	alice, carol := h.as(fixture.TokenAlice), h.as(fixture.TokenCarol)
	tm, err := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "docs"})
	want(t, "team", tm, err, 201)
	get := func(c *client.ClientWithResponses, repo, q string) []string {
		t.Helper()
		r, err := c.ListMentionableWithResponse(ctx, "acme", repo, &client.ListMentionableParams{Q: &q})
		want(t, "mentionable", r, err, 200)
		out := []string{}
		for _, m := range r.JSON200.Items {
			out = append(out, m.Login)
		}
		return out
	}
	if got := get(alice, "widgets", "d"); !slices.Equal(got, []string{"acme/docs"}) {
		t.Errorf("widgets: %v (dave can't read it)", got)
	}
	if got := get(alice, "site", "D"); !slices.Equal(got, []string{"dave", "acme/docs"}) {
		t.Errorf("site: %v", got)
	}
	if got := get(alice, "site", "%"); len(got) != 0 {
		t.Errorf("a wildcard: %v", got)
	}
	if got := get(carol, "site", ""); len(got) != 0 {
		t.Errorf("another enterprise: %v", got)
	}
	if got := get(h.as(""), "site", ""); len(got) != 0 {
		t.Errorf("anonymous: %v", got)
	}
}
