package server_test

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

type refsHarness struct {
	*harness
	t *testing.T
}

func (h refsHarness) issue(c *client.ClientWithResponses, repo, title, body string) int64 {
	h.t.Helper()
	r, err := c.CreateIssueWithResponse(ctx, "acme", repo, client.CreateIssue{Title: title, Body: &body})
	want(h.t, "open "+title, r, err, 201)
	return r.JSON201.Number
}

func (h refsHarness) state(c *client.ClientWithResponses, repo string, n int64) string {
	h.t.Helper()
	r, err := c.GetIssueWithResponse(ctx, "acme", repo, n, nil)
	want(h.t, "get", r, err, 200)
	return string(r.JSON200.State)
}

// referrers are what the issue's timeline says refers to it, as c sees it.
func (h refsHarness) referrers(c *client.ClientWithResponses, repo string, n int64) []string {
	h.t.Helper()
	r, err := c.ListIssueTimelineWithResponse(ctx, "acme", repo, n, nil)
	want(h.t, "timeline", r, err, 200)
	out := []string{}
	for _, it := range r.JSON200.Items {
		if it.Kind == client.TimelineReferenced {
			d := *it.Data
			out = append(out, d["repository"].(string)+"#"+strconv.Itoa(int(d["number"].(float64))))
		}
	}
	return out
}

func (h refsHarness) html(c *client.ClientWithResponses, repo string, n int64) string {
	h.t.Helper()
	r, err := c.GetIssueWithResponse(ctx, "acme", repo, n, &client.GetIssueParams{Render: ptr(client.GetIssueParamsRender("html"))})
	want(h.t, "rendered", r, err, 200)
	return *r.JSON200.BodyHtml
}

// TestIssueRefs: a reference shows on its target's timeline and as a link,
// only to those who can read the other end; an edit or a delete takes it
// away.
func TestIssueRefs(t *testing.T) {
	h := refsHarness{newHarness(t), t}
	alice, bob, dave, anon := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as("")
	pub := h.issue(alice, "site", "Public", "")
	priv := h.issue(bob, "widgets", "Secret plans", "See acme/site#"+strconv.Itoa(int(pub))+", twice: "+
		servertest.BaseURL+"/acme/site/issues/"+strconv.Itoa(int(pub))+". Not `acme/site#1`.")

	if got := h.referrers(bob, "site", pub); !slices.Equal(got, []string{"acme/widgets#" + strconv.Itoa(int(priv))}) {
		t.Fatalf("bob sees %v", got)
	}
	for name, c := range map[string]*client.ClientWithResponses{"dave": dave, "anonymous": anon} {
		if got := h.referrers(c, "site", pub); len(got) != 0 {
			t.Errorf("%s can't read widgets, and sees %v", name, got)
		}
	}

	// Links, for whoever is looking.
	about := h.issue(alice, "site", "About", "acme/widgets#"+strconv.Itoa(int(priv))+", #"+strconv.Itoa(int(pub))+", #999, @bob, @nobody and @acme/nope")
	got := h.html(bob, "site", about)
	for _, w := range []string{`<a href="/acme/widgets/issues/` + strconv.Itoa(int(priv)) + `" title="Secret plans"`,
		`<a href="/acme/site/issues/` + strconv.Itoa(int(pub)) + `"`, `<a href="/bob"`} {
		if !strings.Contains(got, w) {
			t.Errorf("no %s in %s", w, got)
		}
	}
	if strings.Count(got, "<a ") != 3 {
		t.Errorf("links to what isn't there: %s", got)
	}
	if got := h.html(anon, "site", about); strings.Contains(got, "Secret") || strings.Contains(got, "/acme/widgets") || strings.Contains(got, `"/bob"`) {
		t.Errorf("anonymous sees %s", got)
	}

	// Someone who can't read the target makes no reference to it.
	h.issue(dave, "site", "Guessing", "acme/widgets#"+strconv.Itoa(int(priv)))
	if got := h.referrers(alice, "widgets", priv); !slices.Equal(got, []string{"acme/site#" + strconv.Itoa(int(about))}) {
		t.Errorf("the private issue's referrers: %v", got)
	}

	// Comments: once for each issue; gone with the last of them.
	other := h.issue(bob, "widgets", "Other", "")
	ref := client.IssueCommentBody{Body: "Like #" + strconv.Itoa(int(priv))}
	var ids []uuid.UUID
	for range 2 {
		c, err := bob.CreateIssueCommentWithResponse(ctx, "acme", "widgets", other, ref)
		want(t, "comment", c, err, 201)
		ids = append(ids, c.JSON201.Id)
	}
	mine := "acme/widgets#" + strconv.Itoa(int(other))
	count := func() (n int) {
		for _, r := range h.referrers(bob, "widgets", priv) {
			if r == mine {
				n++
			}
		}
		return n
	}
	if n := count(); n != 1 {
		t.Errorf("%d entries for two comments", n)
	}
	d, err := bob.DeleteIssueCommentWithResponse(ctx, "acme", "widgets", other, ids[0])
	want(t, "delete one", d, err, 204)
	if n := count(); n != 1 {
		t.Errorf("%d entries after deleting one", n)
	}
	e, err := bob.UpdateIssueCommentWithResponse(ctx, "acme", "widgets", other, ids[1], client.IssueCommentBody{Body: "Never mind"})
	want(t, "edit the other", e, err, 200)
	if n := count(); n != 0 {
		t.Errorf("%d entries after editing the other", n)
	}
	// Itself is no reference.
	u, err := bob.UpdateIssueWithResponse(ctx, "acme", "widgets", other, client.UpdateIssue{Body: ptr("#" + strconv.Itoa(int(other)))})
	want(t, "names itself", u, err, 200)
	if n := h.referrers(bob, "widgets", other); len(n) != 0 {
		t.Errorf("refers to itself: %v", n)
	}
}

// TestClosingKeywords: merging into the default branch closes what the
// description and the commits say, as far as the merger could themselves.
func TestClosingKeywords(t *testing.T) {
	h := refsHarness{newHarness(t), t}
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	git, W := h.srv.Git, fixture.RepoWidgets
	byBody := h.issue(alice, "widgets", "By the description", "")
	byCommit := h.issue(alice, "widgets", "By a commit", "")
	named := h.issue(alice, "widgets", "Only named", "")
	mine := h.issue(bob, "handbook", "Bob's, elsewhere", "")
	theirs := h.issue(alice, "handbook", "Alice's, elsewhere", "")
	n := func(i int64) string { return strconv.Itoa(int(i)) }
	git.Push(W, "feature/x", "More\n\nFixes #"+n(byCommit)+", closes acme/handbook#"+n(theirs), map[string]string{"pkg/w/more.go": "package w\n"})

	body := "Closes #" + n(byBody) + ", see #" + n(named) + ". Fixes acme/handbook#" + n(mine) + " and fixes acme/handbook#" + n(theirs)
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main", Body: &body})
	want(t, "open", cr, err, 201)
	pull := cr.JSON201.Number
	g, err := bob.GetPullWithResponse(ctx, "acme", "widgets", pull)
	want(t, "get", g, err, 200)
	var closes []string
	for _, l := range *g.JSON200.Closes {
		closes = append(closes, l.Repository+"#"+n(l.Number))
	}
	if w := []string{"acme/handbook#" + n(mine), "acme/handbook#" + n(theirs), "acme/widgets#" + n(byBody)}; !slices.Equal(closes, w) {
		t.Errorf("closes %v, want %v", closes, w)
	}
	i, err := alice.GetIssueWithResponse(ctx, "acme", "widgets", byBody, nil)
	want(t, "the issue", i, err, 200)
	if l := *i.JSON200.ClosingPulls; len(l) != 1 || l[0].Number != pull {
		t.Errorf("closing_pulls %+v", l)
	}

	m, err := bob.MergePullWithResponse(ctx, "acme", "widgets", pull, nil, client.MergePull{})
	want(t, "merge", m, err, 200)
	for _, c := range []struct {
		repo string
		n    int64
		want string
	}{{"widgets", byBody, "closed"}, {"widgets", byCommit, "closed"}, {"widgets", named, "open"}, {"handbook", mine, "closed"},
		{"handbook", theirs, "open"}} { // bob reads handbook, and can't triage it
		if got := h.state(alice, c.repo, c.n); got != c.want {
			t.Errorf("%s#%d is %s, want %s", c.repo, c.n, got, c.want)
		}
	}
	tl, err := alice.ListIssueTimelineWithResponse(ctx, "acme", "widgets", byBody, nil)
	want(t, "timeline", tl, err, 200)
	last := tl.JSON200.Items[len(tl.JSON200.Items)-1]
	if last.Kind != client.TimelineClosed || last.Actor.Login != "bob" || (*last.Data)["pull"] != float64(pull) {
		t.Errorf("last entry %+v", last)
	}
	// The other repo's timeline doesn't name this private one.
	tl, err = alice.ListIssueTimelineWithResponse(ctx, "acme", "handbook", mine, nil)
	want(t, "timeline", tl, err, 200)
	for _, it := range tl.JSON200.Items {
		if it.Kind == client.TimelineClosed && (*it.Data)["pull"] != nil {
			t.Errorf("handbook's timeline names the pull request: %+v", *it.Data)
		}
	}
	for repo, num := range map[string]int64{"widgets": byBody, "handbook": mine} {
		ev, err := alice.ListRepoEventsWithResponse(ctx, "acme", repo, &client.ListRepoEventsParams{Limit: ptr(100)})
		want(t, "events", ev, err, 200)
		found := false
		for _, e := range ev.JSON200.Items {
			b, _ := json.Marshal(e.Payload)
			found = found || (e.Type == "issue.closed" && e.Actor.Login == "bob" && strings.Contains(string(b), `"number":`+n(num)))
		}
		if !found {
			t.Errorf("%s has no issue.closed for #%d", repo, num)
		}
	}
	audited := 0
	for _, a := range h.srv.Audit(t) {
		if a.Event == "issue.updated" && a.Operation == "mergePull" {
			audited++
		}
	}
	if audited != 3 {
		t.Errorf("%d issues audited, want 3", audited)
	}
}

// TestClosingNeedsDefaultBranch: a merge into another branch closes nothing.
func TestClosingNeedsDefaultBranch(t *testing.T) {
	h := refsHarness{newHarness(t), t}
	bob := h.as(fixture.TokenBob)
	br, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "next", From: "main"})
	want(t, "branch", br, err, 201)
	i := h.issue(bob, "widgets", "Later", "")
	body := "Fixes #" + strconv.Itoa(int(i))
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Into next", Head: "feature/x", Base: "next", Body: &body})
	want(t, "open", cr, err, 201)
	g, err := bob.GetPullWithResponse(ctx, "acme", "widgets", cr.JSON201.Number)
	want(t, "get", g, err, 200)
	if l := g.JSON200.Closes; l != nil && len(*l) != 0 {
		t.Errorf("closes %+v", *l)
	}
	m, err := bob.MergePullWithResponse(ctx, "acme", "widgets", cr.JSON201.Number, nil, client.MergePull{})
	want(t, "merge", m, err, 200)
	if got := h.state(bob, "widgets", i); got != "open" {
		t.Errorf("the issue is %s", got)
	}
}

// TestClosingByPush: commits pushed to the default branch close what they
// name, as whoever pushed; so does a pull request merged that way.
func TestClosingByPush(t *testing.T) {
	h := refsHarness{newHarness(t), t}
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	git, W := h.srv.Git, fixture.RepoWidgets
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = CASE WHEN id = $1 THEN 42 ELSE 43 END WHERE id IN ($1, $2)`, fixture.Bob, fixture.Dave); err != nil {
		t.Fatal(err)
	}
	drain := func() {
		t.Helper()
		if err := h.srv.Pushes(ctx); err != nil {
			t.Fatal(err)
		}
	}
	drain()
	a, b := h.issue(alice, "widgets", "A", ""), h.issue(alice, "widgets", "B", "")
	fix := func(i int64) string { return "Work\n\nResolves: #" + strconv.Itoa(int(i)) }

	git.PushAs(W, "feature/x", fix(a), map[string]string{"a": "1"}, 42)
	drain()
	if got := h.state(alice, "widgets", a); got != "open" {
		t.Errorf("a push to another branch: %s", got)
	}
	git.PushAs(W, "main", fix(b), map[string]string{"b": "1"}, 43) // dave has no role on widgets
	drain()
	if got := h.state(alice, "widgets", b); got != "open" {
		t.Errorf("pushed by someone who can't close it: %s", got)
	}
	git.PushAs(W, "main", fix(b), map[string]string{"b": "2"}, 42)
	drain()
	if got := h.state(alice, "widgets", b); got != "closed" {
		t.Errorf("pushed by bob: %s", got)
	}

	// A pull request whose head reaches the default branch in a push.
	c := h.issue(alice, "widgets", "C", "")
	body := "Fixes #" + strconv.Itoa(int(c))
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main", Body: &body})
	want(t, "open", cr, err, 201)
	git.MoveAs(W, "main", git.Tip(W, "feature/x"), 42)
	drain()
	if got := h.state(alice, "widgets", c); got != "closed" {
		t.Errorf("merged by a push: %s", got)
	}
}

// TestClosingByQueue: the merge queue closes as whoever queued.
func TestClosingByQueue(t *testing.T) {
	h := refsHarness{newHarness(t), t}
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "queue",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}},
		Rules:      []client.RulesetRule{{Type: client.RuleMergeQueue, Parameters: &client.PullRequestRuleParameters{}}}})
	want(t, "the ruleset", rs, err, 201)
	a, b := h.issue(alice, "widgets", "A", ""), h.issue(alice, "widgets", "B", "")
	h.srv.Git.Push(fixture.RepoWidgets, "feature/x", "More\n\nFixes #"+strconv.Itoa(int(b)), map[string]string{"b": "1"})
	body := "Fixes #" + strconv.Itoa(int(a))
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main", Body: &body})
	want(t, "open", cr, err, 201)
	eq, err := bob.EnqueuePullWithResponse(ctx, "acme", "widgets", cr.JSON201.Number, nil)
	want(t, "enqueue", eq, err, 200)
	for range 3 {
		if err := h.srv.MergeQueues(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, i := range []int64{a, b} {
		if got := h.state(alice, "widgets", i); got != "closed" {
			t.Errorf("#%d is %s", i, got)
		}
	}
}
