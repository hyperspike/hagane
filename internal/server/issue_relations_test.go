package server_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/webhook"
)

// issue opens an issue as c and gives it.
func (h *harness) openIssue(c *client.ClientWithResponses, repo, title string) client.Issue {
	h.t.Helper()
	r, err := c.CreateIssueWithResponse(ctx, "acme", repo, client.CreateIssue{Title: title})
	want(h.t, "open "+title, r, err, 201)
	return *r.JSON201
}

func (h *harness) subIssues(c *client.ClientWithResponses, repo string, n int64) []string {
	h.t.Helper()
	r, err := c.ListSubIssuesWithResponse(ctx, "acme", repo, n)
	want(h.t, "sub-issues", r, err, 200)
	var out []string
	for _, i := range r.JSON200.Items {
		out = append(out, fmt.Sprintf("%s#%d", i.Repository, i.Number))
	}
	return out
}

func (h *harness) getIssue(c *client.ClientWithResponses, repo string, n int64) client.Issue {
	h.t.Helper()
	r, err := c.GetIssueWithResponse(ctx, "acme", repo, n, nil)
	want(h.t, "get", r, err, 200)
	return *r.JSON200
}

// TestSubIssues: a child in another repo of the owner shows on its parent
// with progress, to those who read it; the tree's rules are kept; closing
// the last open one offers to close the parent.
func TestSubIssues(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	p := h.openIssue(alice, "site", "Launch")
	c1 := h.openIssue(alice, "site", "Write the post")
	c2 := h.openIssue(alice, "widgets", "Ship the widget")

	add := func(c *client.ClientWithResponses, parent int64, b client.AddSubIssue, status int) *client.Issue {
		t.Helper()
		r, err := c.AddSubIssueWithResponse(ctx, "acme", "site", parent, b)
		want(t, "add sub-issue", r, err, status)
		return r.JSON201
	}
	got := add(alice, p.Number, client.AddSubIssue{Repository: ptr("acme/widgets"), Number: &c2.Number}, 201)
	if got.SubIssuesSummary.Total != 1 {
		t.Fatalf("summary %+v", got.SubIssuesSummary)
	}
	if a := h.srv.Last(t); a.Event != "issue.parent.updated" {
		t.Fatalf("audit %+v", a)
	}
	add(alice, p.Number, client.AddSubIssue{SubIssueId: &c1.Id}, 201)
	if s := h.subIssues(alice, "site", p.Number); strings.Join(s, " ") != fmt.Sprintf("acme/widgets#%d acme/site#%d", c2.Number, c1.Number) {
		t.Fatalf("order %v", s)
	}
	rp, err := alice.ReprioritizeSubIssueWithResponse(ctx, "acme", "site", p.Number, client.ReprioritizeSubIssue{SubIssueId: &c1.Id, BeforeId: &c2.Id})
	want(t, "move", rp, err, 200)
	if s := h.subIssues(alice, "site", p.Number); strings.Join(s, " ") != fmt.Sprintf("acme/site#%d acme/widgets#%d", c1.Number, c2.Number) {
		t.Fatalf("order after the move %v", s)
	}

	// dave reads site, not widgets: he sees one child, and counts one.
	if s := h.subIssues(dave, "site", p.Number); len(s) != 1 {
		t.Fatalf("dave sees %v", s)
	}
	if s := h.getIssue(dave, "site", p.Number).SubIssuesSummary; s.Total != 1 || s.Completed != 0 {
		t.Fatalf("dave's summary %+v", s)
	}
	if par := h.getIssue(dave, "site", c1.Number).Parent; par == nil || par.Number != p.Number {
		t.Fatalf("parent %+v", par)
	}
	// Triage on the child's repo is what it takes.
	d := h.openIssue(dave, "site", "Mine")
	add(dave, p.Number, client.AddSubIssue{Number: &d.Number}, 403)

	// The tree's rules.
	add(alice, c1.Number, client.AddSubIssue{Number: &p.Number}, 409)       // a cycle
	add(alice, c1.Number, client.AddSubIssue{Number: &c1.Number}, 400)      // itself
	add(alice, p.Number, client.AddSubIssue{Number: ptr(int64(9999))}, 404) // nothing
	add(alice, d.Number, client.AddSubIssue{SubIssueId: &c1.Id}, 409)       // has a parent
	add(alice, d.Number, client.AddSubIssue{SubIssueId: &c1.Id, ReplaceParent: ptr(true)}, 201)
	add(alice, p.Number, client.AddSubIssue{SubIssueId: &c1.Id, ReplaceParent: ptr(true)}, 201)
	pull := uuid.New()
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO issues (id, repo_id, number, kind, title, created_at, updated_at)
		VALUES ($1, $2, 9000, 'pull', 'A pull', now(), now())`, pull, fixture.RepoSite); err != nil {
		t.Fatal(err)
	}
	add(alice, p.Number, client.AddSubIssue{SubIssueId: &pull}, 400)
	// Another owner.
	beta := newOrg(t, h, "beta", fixture.EnterpriseAcme, fixture.Alice)
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO repos (id, enterprise_id, org_id, name, visibility, default_branch, object_format, created_at, updated_at)
		VALUES (gen_random_uuid(), $1, $2, 'other', 'public', 'main', 'sha1', now(), now())`, fixture.EnterpriseAcme, beta); err != nil {
		t.Fatal(err)
	}
	o, err := alice.CreateIssueWithResponse(ctx, "beta", "other", client.CreateIssue{Title: "Elsewhere"})
	want(t, "an issue of beta", o, err, 201)
	add(alice, p.Number, client.AddSubIssue{Repository: ptr("beta/other"), Number: &o.JSON201.Number}, 400)

	// Eight deep, the top counted, and no more.
	chain := []client.Issue{p, c1}
	for len(chain) < 9 {
		n := h.openIssue(alice, "site", fmt.Sprintf("Level %d", len(chain)))
		status := 201
		if len(chain) == 8 {
			status = 409
		}
		add(alice, chain[len(chain)-1].Number, client.AddSubIssue{Number: &n.Number}, status)
		chain = append(chain, n)
	}
	// A hundred children, and no more.
	wide := h.openIssue(alice, "site", "Wide")
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO issues (repo_id, number, title, parent_id, created_at, updated_at)
		SELECT $1, 10000 + g, 'Child', $2, now(), now() FROM generate_series(1, 100) g`, fixture.RepoSite, wide.Id); err != nil {
		t.Fatal(err)
	}
	add(alice, wide.Number, client.AddSubIssue{Number: &d.Number}, 409)

	// The timelines of both sides, in two repos.
	tl, err := alice.ListIssueTimelineWithResponse(ctx, "acme", "widgets", c2.Number, nil)
	want(t, "timeline", tl, err, 200)
	if k := tl.JSON200.Items[len(tl.JSON200.Items)-1]; k.Kind != client.TimelineParentAdded || at(*k.Data, "issue.number") != float64(p.Number) {
		t.Fatalf("timeline %s", tl.Body)
	}

	// Closing the last open sub-issue offers the parent, which stays open.
	rm, err := alice.RemoveSubIssueWithResponse(ctx, "acme", "site", p.Number, client.RemoveSubIssue{Repository: ptr("acme/widgets"), Number: &c2.Number})
	want(t, "remove", rm, err, 200)
	cl, err := alice.UpdateIssueWithResponse(ctx, "acme", "site", d.Number, client.UpdateIssue{State: ptr(client.Closed)})
	want(t, "close d, which has no children", cl, err, 200)
	// p's children are now c1 alone (c1's own children aside).
	cl, err = alice.UpdateIssueWithResponse(ctx, "acme", "site", c1.Number, client.UpdateIssue{State: ptr(client.Closed)})
	want(t, "close c1", cl, err, 200)
	if r := cl.JSON200.ParentReadyToClose; r == nil || r.Number != p.Number || r.Repo != "site" {
		t.Fatalf("offer %+v", r)
	}
	if s := h.getIssue(alice, "site", p.Number); s.State != client.Open || s.SubIssuesSummary.Completed != 1 || s.SubIssuesSummary.PercentCompleted != 100 {
		t.Fatalf("parent %+v", s)
	}
	pr, err := alice.GetIssueParentWithResponse(ctx, "acme", "widgets", c2.Number)
	want(t, "no parent", pr, err, 404)
}

// TestIssueLinks: what blocks what, and what relates, both ways; a cycle
// is refused; search finds them.
func TestIssueLinks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	a, b, c := h.openIssue(alice, "site", "Schema"), h.openIssue(alice, "site", "API"), h.openIssue(alice, "widgets", "Client")

	r, err := alice.AddIssueBlockedByWithResponse(ctx, "acme", "site", b.Number, client.LinkIssue{IssueId: &a.Id})
	want(t, "a blocks b", r, err, 201)
	if s := r.JSON201.IssueDependenciesSummary; s.BlockedBy != 1 || s.TotalBlockedBy != 1 {
		t.Fatalf("summary %+v", s)
	}
	if ev := h.srv.Last(t); ev.Event != "issue.links.updated" {
		t.Fatalf("audit %+v", ev)
	}
	again, err := alice.AddIssueBlockedByWithResponse(ctx, "acme", "site", a.Number, client.LinkIssue{IssueId: &b.Id})
	want(t, "b blocks a too", again, err, 409)
	self, err := alice.AddIssueBlockedByWithResponse(ctx, "acme", "site", a.Number, client.LinkIssue{IssueId: &a.Id})
	want(t, "a blocks itself", self, err, 400)
	nope, err := dave.AddIssueBlockedByWithResponse(ctx, "acme", "site", a.Number, client.LinkIssue{IssueId: &b.Id})
	want(t, "dave can't triage", nope, err, 403)
	bl, err := dave.ListIssueBlockingWithResponse(ctx, "acme", "site", a.Number)
	want(t, "what a blocks", bl, err, 200)
	if len(bl.JSON200.Items) != 1 || bl.JSON200.Items[0].Number != b.Number {
		t.Fatalf("blocking %s", bl.Body)
	}

	// At the limit, adding one that's there already changes nothing.
	if _, err := h.srv.DB.Super.Exec(ctx, `WITH n AS (INSERT INTO issues (repo_id, number, title, created_at, updated_at)
		SELECT $1, 20000 + g, 'Filler', now(), now() FROM generate_series(1, 49) g RETURNING id)
		INSERT INTO issue_links (source_id, target_id, kind, created_at) SELECT $2, n.id, 'blocks', now() FROM n`, fixture.RepoSite, a.Id); err != nil {
		t.Fatal(err)
	}
	full, err := alice.AddIssueBlockedByWithResponse(ctx, "acme", "site", b.Number, client.LinkIssue{IssueId: &a.Id})
	want(t, "again, at the limit", full, err, 201)
	more := h.openIssue(alice, "site", "One more")
	over, err := alice.AddIssueBlockedByWithResponse(ctx, "acme", "site", more.Number, client.LinkIssue{IssueId: &a.Id})
	want(t, "past the limit", over, err, 409)
	if _, err := h.srv.DB.Super.Exec(ctx, `DELETE FROM issue_links WHERE source_id = $1 AND target_id <> $2`, a.Id, b.Id); err != nil {
		t.Fatal(err)
	}

	// Related, from either side, stored once.
	rel, err := alice.AddRelatedIssueWithResponse(ctx, "acme", "widgets", c.Number, client.LinkIssue{Repository: ptr("acme/site"), Number: &a.Number})
	want(t, "relate", rel, err, 201)
	rel, err = alice.AddRelatedIssueWithResponse(ctx, "acme", "site", a.Number, client.LinkIssue{Repository: ptr("acme/widgets"), Number: &c.Number})
	want(t, "relate again", rel, err, 201)
	lr, err := alice.ListRelatedIssuesWithResponse(ctx, "acme", "site", a.Number)
	want(t, "related", lr, err, 200)
	if len(lr.JSON200.Items) != 1 || lr.JSON200.Items[0].Repository != "acme/widgets" {
		t.Fatalf("related %s", lr.Body)
	}
	// dave doesn't read widgets: none.
	lr, err = dave.ListRelatedIssuesWithResponse(ctx, "acme", "site", a.Number)
	want(t, "dave's related", lr, err, 200)
	if len(lr.JSON200.Items) != 0 {
		t.Fatalf("dave sees %s", lr.Body)
	}

	// Search.
	for q, n := range map[string]int{"is:blocked repo:acme/site": 1, "is:blocking": 1, "has:sub-issues": 0,
		fmt.Sprintf("parent-issue:acme/site#%d", a.Number): 0} {
		if got := h.total(alice, q); got != n {
			t.Errorf("%q finds %d, want %d", q, got, n)
		}
	}
	sub, err := alice.AddSubIssueWithResponse(ctx, "acme", "site", a.Number, client.AddSubIssue{Number: &b.Number})
	want(t, "b under a", sub, err, 201)
	if got := h.total(alice, fmt.Sprintf("parent-issue:acme/site#%d", a.Number)); got != 1 || h.total(alice, "has:sub-issues") != 1 {
		t.Errorf("parent-issue: finds %d", got)
	}

	// Closed, a blocks nothing; the link stays.
	cl, err := alice.UpdateIssueWithResponse(ctx, "acme", "site", a.Number, client.UpdateIssue{State: ptr(client.Closed)})
	want(t, "close a", cl, err, 200)
	if s := h.getIssue(alice, "site", b.Number).IssueDependenciesSummary; s.BlockedBy != 0 || s.TotalBlockedBy != 1 || h.total(alice, "is:blocked") != 0 {
		t.Fatalf("after closing %+v", s)
	}
	rm, err := alice.RemoveIssueBlockedByWithResponse(ctx, "acme", "site", b.Number, a.Id)
	want(t, "unblock", rm, err, 200)
	rm, err = alice.RemoveIssueBlockedByWithResponse(ctx, "acme", "site", b.Number, a.Id)
	want(t, "unblock again", rm, err, 404)
	rr, err := alice.RemoveRelatedIssueWithResponse(ctx, "acme", "widgets", c.Number, a.Id)
	want(t, "unrelate from the other side", rr, err, 200)
	tl, err := alice.ListIssueTimelineWithResponse(ctx, "acme", "site", a.Number, nil)
	want(t, "timeline", tl, err, 200)
	var kinds []string
	for _, i := range tl.JSON200.Items {
		kinds = append(kinds, string(i.Kind))
	}
	if s := strings.Join(kinds, " "); s != "blocking_added related_added sub_issue_added closed blocking_removed related_removed" {
		t.Fatalf("a's timeline %s", s)
	}
}

// TestIssueRelationsMoved: a repo moving to another owner drops what
// crosses the new boundary, saying so on both sides.
func TestIssueRelationsMoved(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	newOrg(t, h, "beta", fixture.EnterpriseAcme, fixture.Dave)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	p, c, w := h.openIssue(alice, "site", "Parent"), h.openIssue(alice, "widgets", "Child"), h.openIssue(alice, "widgets", "Blocker")
	s, err := alice.AddSubIssueWithResponse(ctx, "acme", "site", p.Number, client.AddSubIssue{Repository: ptr("acme/widgets"), Number: &c.Number})
	want(t, "sub-issue", s, err, 201)
	b, err := alice.AddIssueBlockedByWithResponse(ctx, "acme", "site", p.Number, client.LinkIssue{IssueId: &w.Id})
	want(t, "blocked", b, err, 201)
	inside, err := alice.AddIssueBlockedByWithResponse(ctx, "acme", "widgets", c.Number, client.LinkIssue{IssueId: &w.Id})
	want(t, "within widgets", inside, err, 201)

	tr, err := alice.TransferRepositoryWithResponse(ctx, "acme", "widgets", nil, client.CreateTransfer{NewOwner: "beta"})
	want(t, "offer", tr, err, 202)
	ac, err := dave.AcceptRepositoryTransferWithResponse(ctx, "beta", tr.JSON202.Id, client.AcceptTransfer{})
	want(t, "accept", ac, err, 200)

	var n int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM issues WHERE parent_id IS NOT NULL`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d children left (%v)", n, err)
	}
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM issue_links`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d links left, want the one within widgets (%v)", n, err)
	}
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM issue_events WHERE data->>'reason' = 'transferred'`).Scan(&n); err != nil || n != 4 {
		t.Fatalf("%d timeline entries (%v)", n, err)
	}
	// dave reads beta/widgets and the public site: he sees why.
	tl, err := dave.ListIssueTimelineWithResponse(ctx, "beta", "widgets", c.Number, nil)
	want(t, "timeline", tl, err, 200)
	if k := tl.JSON200.Items[len(tl.JSON200.Items)-1]; k.Kind != client.TimelineParentRemoved || at(*k.Data, "reason") != "transferred" {
		t.Fatalf("timeline %s", tl.Body)
	}
}

// TestSubIssueWebhooks: a github hook gets sub_issues and
// issue_dependencies as GitHub sends them.
func TestSubIssueWebhooks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	rcv := newReceiver(t)
	w := webhook.New(h.srv.DB.App, webhook.Options{HTTP: rcv.Client(), Secrets: h.srv.Secrets, URL: "https://forge.example/",
		Now: func() time.Time { return fixture.Now.Add(time.Hour) }})
	r, err := alice.CreateRepoWebhookWithResponse(ctx, "acme", "site", client.CreateWebhook{Url: rcv.URL + "/gh", Events: []string{"issue.*"},
		Format: ptr(client.WebhookGitHub)})
	want(t, "hook", r, err, 201)
	if _, err := w.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	p, c := h.openIssue(alice, "site", "Parent"), h.openIssue(alice, "site", "Child")
	s, err := alice.AddSubIssueWithResponse(ctx, "acme", "site", p.Number, client.AddSubIssue{Number: &c.Number})
	want(t, "sub-issue", s, err, 201)
	bl, err := alice.AddIssueBlockedByWithResponse(ctx, "acme", "site", p.Number, client.LinkIssue{Number: &c.Number})
	want(t, "blocked", bl, err, 201)
	rel, err := alice.AddRelatedIssueWithResponse(ctx, "acme", "site", p.Number, client.LinkIssue{Number: &c.Number})
	want(t, "related", rel, err, 201)
	if _, err := w.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]any{}
	for _, m := range rcv.take("/gh") {
		var body map[string]any
		if err := json.Unmarshal(m.body, &body); err != nil {
			t.Fatal(err)
		}
		if ev := m.header.Get("X-GitHub-Event"); ev == "sub_issues" || ev == "issue_dependencies" {
			got[ev+"."+fmt.Sprint(body["action"])] = body
		}
	}
	for k, check := range map[string][2]string{
		"sub_issues.parent_issue_added":       {"parent_issue.number", fmt.Sprint(p.Number)},
		"sub_issues.sub_issue_added":          {"sub_issue.number", fmt.Sprint(c.Number)},
		"issue_dependencies.blocked_by_added": {"blocked_issue.number", fmt.Sprint(p.Number)},
		"issue_dependencies.blocking_added":   {"blocking_issue.number", fmt.Sprint(c.Number)},
	} {
		if b, ok := got[k]; !ok || fmt.Sprint(at(b, check[0])) != check[1] {
			t.Errorf("%s: %v", k, b)
		}
	}
	if len(got) != 4 {
		t.Errorf("got %d messages", len(got))
	}
}

// TestIssueRelationsDeleted: a deleted issue leaves its parent and its
// sub-issues free, and its links go, each other side saying so.
func TestIssueRelationsDeleted(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	top, p, c, b, other := h.openIssue(alice, "site", "Top"), h.openIssue(alice, "site", "Doomed"), h.openIssue(alice, "site", "Child"),
		h.openIssue(alice, "site", "Blocker"), h.openIssue(alice, "site", "Elsewhere")
	for _, x := range [][2]int64{{top.Number, p.Number}, {p.Number, c.Number}} {
		r, err := alice.AddSubIssueWithResponse(ctx, "acme", "site", x[0], client.AddSubIssue{Number: &x[1]})
		want(t, "sub-issue", r, err, 201)
	}
	bl, err := alice.AddIssueBlockedByWithResponse(ctx, "acme", "site", p.Number, client.LinkIssue{Number: &b.Number})
	want(t, "blocked", bl, err, 201)

	d, err := alice.DeleteIssueWithResponse(ctx, "acme", "site", p.Number)
	want(t, "delete", d, err, 204)
	if g := h.getIssue(alice, "site", c.Number); g.Parent != nil {
		t.Fatalf("the child keeps its parent %+v", g.Parent)
	}
	if s := h.getIssue(alice, "site", top.Number).SubIssuesSummary; s.Total != 0 {
		t.Fatalf("top counts %+v", s)
	}
	if s := h.getIssue(alice, "site", b.Number).IssueDependenciesSummary; s.TotalBlocking != 0 {
		t.Fatalf("the blocker %+v", s)
	}
	var n int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM issue_links`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d links left (%v)", n, err)
	}
	for _, x := range []struct {
		n    int64
		kind client.TimelineItemKind
	}{{c.Number, client.TimelineParentRemoved}, {top.Number, client.TimelineSubIssueRemoved}, {b.Number, client.TimelineBlockingRemoved}} {
		tl, err := alice.ListIssueTimelineWithResponse(ctx, "acme", "site", x.n, nil)
		want(t, "timeline", tl, err, 200)
		last := tl.JSON200.Items[len(tl.JSON200.Items)-1]
		if last.Kind != x.kind || at(*last.Data, "reason") != "deleted" || at(*last.Data, "issue") != nil {
			t.Errorf("#%d: %s", x.n, tl.Body)
		}
	}
	// The child is free to go elsewhere.
	r, err := alice.AddSubIssueWithResponse(ctx, "acme", "site", other.Number, client.AddSubIssue{Number: &c.Number})
	want(t, "the child moves", r, err, 201)
}

// TestSubIssuesClosedForAll: the parent is ready to close only when every
// sub-issue is, those the closer can't see too.
func TestSubIssuesClosedForAll(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	p, mine, hidden := h.openIssue(alice, "site", "Plan"), h.openIssue(dave, "site", "Dave's part"), h.openIssue(alice, "widgets", "Hidden part")
	for _, c := range []struct {
		repo string
		n    int64
	}{{"acme/site", mine.Number}, {"acme/widgets", hidden.Number}} {
		r, err := alice.AddSubIssueWithResponse(ctx, "acme", "site", p.Number, client.AddSubIssue{Repository: &c.repo, Number: &c.n})
		want(t, "sub-issue", r, err, 201)
	}
	cl, err := dave.UpdateIssueWithResponse(ctx, "acme", "site", mine.Number, client.UpdateIssue{State: ptr(client.Closed)})
	want(t, "dave closes his", cl, err, 200)
	if cl.JSON200.ParentReadyToClose != nil {
		t.Fatalf("offered while a sub-issue dave can't see is open: %+v", cl.JSON200.ParentReadyToClose)
	}
	var n int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM events WHERE type = 'issue.sub_issues_completed'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d completed events (%v)", n, err)
	}
	cl, err = alice.UpdateIssueWithResponse(ctx, "acme", "widgets", hidden.Number, client.UpdateIssue{State: ptr(client.Closed)})
	want(t, "alice closes the other", cl, err, 200)
	if r := cl.JSON200.ParentReadyToClose; r == nil || r.Number != p.Number {
		t.Fatalf("offer %+v", r)
	}
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM events WHERE type = 'issue.sub_issues_completed'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d completed events (%v)", n, err)
	}
}
