package server_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

const (
	eve      = "e7e00000-0000-4000-8000-000000000009"
	tokenEve = "tok-eve"
)

// withEve adds eve: a person of acme who isn't a member of its org.
func withEve(t *testing.T, h *harness) *client.ClientWithResponses {
	t.Helper()
	for _, sql := range []string{
		`INSERT INTO principals (id, enterprise_id, login, kind) VALUES ('` + eve + `', '` + fixture.EnterpriseAcme + `', 'eve', 'user')`,
		`INSERT INTO enterprise_members (enterprise_id, principal_id, role_id)
			SELECT '` + fixture.EnterpriseAcme + `', '` + eve + `', r.id FROM roles r WHERE r.enterprise_id IS NULL AND r.level = 'enterprise' AND r.name = 'member'`,
	} {
		if _, err := h.srv.DB.Super.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO credentials (principal_id, kind, secret_hash) VALUES ($1, 'token', $2)`,
		eve, fixture.Hash(tokenEve)); err != nil {
		t.Fatal(err)
	}
	return h.as(tokenEve)
}

func commentTarget(repo string, n int64, id uuid.UUID) client.AbuseTarget {
	return client.AbuseTarget{Kind: client.AbuseTargetComment, Repo: &repo, Number: &n, CommentId: &id}
}

// TestAbuseReports: anyone reports what they see; it's routed to the
// repo's maintainers or the enterprise's admins; each queue decides once,
// and deciding hides, locks, blocks from the org or suspends; reporting is
// rate-limited.
func TestAbuseReports(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ev := withEve(t, h)
	alice, bob, dave, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenAgentBob)

	iss, err := alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "Roadmap"})
	want(t, "issue", iss, err, 201)
	cm, err := ev.CreateIssueCommentWithResponse(ctx, "acme", "site", 1, client.CreateIssueCommentJSONRequestBody{Body: "you are all idiots"})
	want(t, "eve comments", cm, err, 201)
	cid := cm.JSON201.Id

	report := func(c *client.ClientWithResponses, b client.CreateAbuseReport, code int) *client.CreateAbuseReportResponse {
		t.Helper()
		r, err := c.CreateAbuseReportWithResponse(ctx, b)
		want(t, "report", r, err, code)
		return r
	}
	abuse := client.CreateAbuseReport{Target: commentTarget("acme/site", 1, cid), Category: client.AbuseAbuse, Details: ptr("Name-calling")}
	report(agent, abuse, 403)
	report(dave, client.CreateAbuseReport{Target: commentTarget("acme/site", 1, cid), Category: client.AbuseOther}, 400)
	report(h.as(fixture.TokenCarol), abuse, 404) // another enterprise
	report(dave, client.CreateAbuseReport{Target: client.AbuseTarget{Kind: client.AbuseTargetRepo, Repo: ptr("acme/widgets")},
		Category: client.AbuseSpam}, 404) // a repo dave can't see
	r1 := report(dave, abuse, 201).JSON201
	if r1.Route != client.RouteMaintainers || r1.State != client.AbuseReportOpen || r1.Target.Label != "acme/site#1 (a comment)" ||
		r1.Reporter != nil || r1.Excerpt != nil {
		t.Fatalf("reported %+v", r1)
	}
	if a := h.srv.Last(t); a.Event != "abuse.report.created" || a.Actor != "dave" || a.Detail["category"] != "abuse" || a.Detail["details"] != nil {
		t.Fatalf("audit %+v", a)
	}
	report(dave, abuse, 409) // one open report per target
	spam := report(bob, client.CreateAbuseReport{Target: commentTarget("acme/site", 1, cid), Category: client.AbuseSpam}, 201).JSON201
	if spam.Route != client.RouteAdmins {
		t.Fatalf("spam routed %s", spam.Route)
	}
	report(ev, client.CreateAbuseReport{Target: client.AbuseTarget{Kind: client.AbuseTargetUser, Login: ptr("eve")}, Category: client.AbuseTos}, 409)

	// The reporter sees their own; the maintainers theirs; the admins all.
	mine, err := dave.ListMyAbuseReportsWithResponse(ctx, nil)
	want(t, "mine", mine, err, 200)
	if len(mine.JSON200.Items) != 1 || mine.JSON200.Items[0].Id != r1.Id {
		t.Fatalf("mine %s", mine.Body)
	}
	q, err := alice.ListRepoAbuseReportsWithResponse(ctx, "acme", "site", nil)
	want(t, "the maintainers'", q, err, 200)
	if it := q.JSON200.Items; len(it) != 1 || it[0].Id != r1.Id || *it[0].Reporter != "dave" || *it[0].Subject != "eve" ||
		*it[0].Excerpt != "you are all idiots" {
		t.Fatalf("maintainers' %s", q.Body)
	}
	dq, err := dave.ListRepoAbuseReportsWithResponse(ctx, "acme", "site", nil)
	want(t, "dave's not a maintainer", dq, err, 403)
	eq, err := alice.ListEnterpriseAbuseReportsWithResponse(ctx, "acme", nil)
	want(t, "the admins'", eq, err, 200)
	if len(eq.JSON200.Items) != 2 {
		t.Fatalf("admins' %s", eq.Body)
	}
	bq, err := bob.ListEnterpriseAbuseReportsWithResponse(ctx, "acme", nil)
	want(t, "bob's not an admin", bq, err, 403)

	// A maintainer hides the comment; once.
	hide := client.ActionHide
	d, err := alice.DecideRepoAbuseReportWithResponse(ctx, "acme", "site", r1.Id, client.DecideAbuseReport{State: client.DecideResolved,
		Action: &hide, Note: ptr("Hidden")})
	want(t, "hide", d, err, 200)
	if d.JSON200.State != client.AbuseReportResolved || d.JSON200.Action != client.ActionHide || *d.JSON200.DecidedBy != "alice" {
		t.Fatalf("decided %s", d.Body)
	}
	if a := h.srv.Last(t); a.Event != "abuse.report.decided" || a.Detail["action"] != "hide" || a.Detail["subject"] != "eve" {
		t.Fatalf("audit %+v", a)
	}
	d, err = alice.DecideRepoAbuseReportWithResponse(ctx, "acme", "site", r1.Id, client.DecideAbuseReport{State: client.DecideDismissed})
	want(t, "decide again", d, err, 409)
	cs, err := dave.ListIssueCommentsWithResponse(ctx, "acme", "site", 1, nil)
	want(t, "comments", cs, err, 200)
	if h := cs.JSON200.Items[0].Hidden; h == nil || h.Reason != client.HiddenAbuse || h.By != "alice" {
		t.Fatalf("comments %s", cs.Body)
	}
	// Triagers hide and show directly; dave doesn't.
	hc, err := dave.HideIssueCommentWithResponse(ctx, "acme", "site", 1, cid, client.HideComment{Reason: client.HiddenSpam})
	want(t, "dave hides", hc, err, 403)
	uc, err := alice.UnhideIssueCommentWithResponse(ctx, "acme", "site", 1, cid)
	want(t, "alice shows", uc, err, 204)
	cs, err = dave.ListIssueCommentsWithResponse(ctx, "acme", "site", 1, nil)
	want(t, "comments shown", cs, err, 200)
	if cs.JSON200.Items[0].Hidden != nil {
		t.Fatalf("comments %s", cs.Body)
	}

	// The admins' spam report: not the maintainers' to decide; an admin
	// blocks eve from the org, and her writes there are refused.
	block := client.ActionBlock
	d, err = alice.DecideRepoAbuseReportWithResponse(ctx, "acme", "site", spam.Id, client.DecideAbuseReport{State: client.DecideResolved, Action: &block})
	want(t, "the maintainers decide the admins'", d, err, 404)
	de, err := alice.DecideEnterpriseAbuseReportWithResponse(ctx, "acme", spam.Id, client.DecideAbuseReport{State: client.DecideDismissed, Action: &block})
	want(t, "dismiss with an action", de, err, 400)
	de, err = alice.DecideEnterpriseAbuseReportWithResponse(ctx, "acme", spam.Id, client.DecideAbuseReport{State: client.DecideResolved, Action: &block})
	want(t, "block", de, err, 200)
	cm2, err := ev.CreateIssueCommentWithResponse(ctx, "acme", "site", 1, client.CreateIssueCommentJSONRequestBody{Body: "still here"})
	want(t, "eve comments, blocked", cm2, err, 403)
	if code(t, cm2.Body) != "blocked" {
		t.Fatalf("refused %s", cm2.Body)
	}
	if g, err := ev.GetIssueWithResponse(ctx, "acme", "site", 1, nil); err != nil || g.StatusCode() != 200 {
		t.Fatalf("eve reads, blocked: %v %d", err, g.StatusCode())
	}
	bl, err := alice.ListOrgBlocksWithResponse(ctx, "acme")
	want(t, "blocks", bl, err, 200)
	if len(bl.JSON200.Items) != 1 || bl.JSON200.Items[0].Login != "eve" || bl.JSON200.Items[0].BlockedBy != "alice" {
		t.Fatalf("blocks %s", bl.Body)
	}
	bk, err := alice.BlockOrgPersonWithResponse(ctx, "acme", "dave", client.BlockOrgPerson{})
	want(t, "block a member", bk, err, 409)
	bk, err = bob.BlockOrgPersonWithResponse(ctx, "acme", "eve", client.BlockOrgPerson{})
	want(t, "bob blocks", bk, err, 403)
	ub, err := alice.UnblockOrgPersonWithResponse(ctx, "acme", "eve")
	want(t, "unblock", ub, err, 204)
	cm2, err = ev.CreateIssueCommentWithResponse(ctx, "acme", "site", 1, client.CreateIssueCommentJSONRequestBody{Body: "back"})
	want(t, "eve comments, unblocked", cm2, err, 201)

	// A thread report is the maintainers' to lock, or to escalate.
	thread := client.CreateAbuseReport{Target: client.AbuseTarget{Kind: client.AbuseTargetIssue, Repo: ptr("acme/site"), Number: ptr(int64(1))},
		Category: client.AbuseOffTopic}
	r3 := report(dave, thread, 201).JSON201
	es, err := alice.EscalateRepoAbuseReportWithResponse(ctx, "acme", "site", r3.Id)
	want(t, "escalate", es, err, 200)
	if es.JSON200.Route != client.RouteAdmins {
		t.Fatalf("escalated %s", es.Body)
	}
	lock := client.ActionLock
	de, err = alice.DecideEnterpriseAbuseReportWithResponse(ctx, "acme", r3.Id, client.DecideAbuseReport{State: client.DecideResolved, Action: &lock})
	want(t, "lock", de, err, 200)
	if g, err := dave.GetIssueWithResponse(ctx, "acme", "site", 1, nil); err != nil || !g.JSON200.Locked {
		t.Fatalf("locked: %v %s", err, g.Body)
	}

	// The admins suspend a person: the enterprise freeze.
	r4 := report(dave, client.CreateAbuseReport{Target: client.AbuseTarget{Kind: client.AbuseTargetUser, Login: ptr("eve")}, Category: client.AbuseTos}, 201).JSON201
	if r4.Route != client.RouteAdmins {
		t.Fatalf("a person's report routed %s", r4.Route)
	}
	suspend := client.ActionSuspend
	de, err = alice.DecideEnterpriseAbuseReportWithResponse(ctx, "acme", r4.Id, client.DecideAbuseReport{State: client.DecideResolved, Action: &suspend})
	want(t, "suspend", de, err, 200)
	if a := h.srv.Last(t); a.Event != "abuse.report.decided" || a.Detail["frozen"] != true {
		t.Fatalf("audit %+v", a)
	}
	if g, err := ev.GetIssueWithResponse(ctx, "acme", "site", 1, nil); err != nil || g.StatusCode() != 403 || code(t, g.Body) != "frozen" {
		t.Fatalf("eve, suspended: %v %d %s", err, g.StatusCode(), g.Body)
	}

	// At most 10 an hour: dave has made 3.
	for n := int64(2); n <= 9; n++ {
		is, err := alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: fmt.Sprintf("Issue %d", n)})
		want(t, "issue", is, err, 201)
	}
	for n := int64(2); n <= 8; n++ {
		report(dave, client.CreateAbuseReport{Target: client.AbuseTarget{Kind: client.AbuseTargetIssue, Repo: ptr("acme/site"), Number: &n},
			Category: client.AbuseSpam}, 201)
	}
	nine := int64(9)
	over, err := dave.CreateAbuseReportWithResponse(ctx, client.CreateAbuseReport{Target: client.AbuseTarget{Kind: client.AbuseTargetIssue,
		Repo: ptr("acme/site"), Number: &nine}, Category: client.AbuseSpam})
	want(t, "the 11th", over, err, 429)
	if ra := over.HTTPResponse.Header.Get("Retry-After"); ra == "" || ra == "0" {
		t.Fatalf("Retry-After %q", ra)
	}
	h.srv.Advance(time.Hour)
	report(dave, client.CreateAbuseReport{Target: client.AbuseTarget{Kind: client.AbuseTargetIssue, Repo: ptr("acme/site"), Number: &nine},
		Category: client.AbuseSpam}, 201)
}

// TestAbuseDecisionPasskey: suspending or blocking by deciding a report
// needs the decider's passkey (impersonation-and-abuse.md, the passkey
// gate); hiding a comment doesn't.
func TestAbuseDecisionPasskey(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ev := withEve(t, h)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	iss, err := alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "Roadmap"})
	want(t, "issue", iss, err, 201)
	cm, err := ev.CreateIssueCommentWithResponse(ctx, "acme", "site", 1, client.CreateIssueCommentJSONRequestBody{Body: "buy now"})
	want(t, "eve comments", cm, err, 201)
	r, err := dave.CreateAbuseReportWithResponse(ctx, client.CreateAbuseReport{Target: commentTarget("acme/site", 1, cm.JSON201.Id),
		Category: client.AbuseAbuse, Details: ptr("Rude")})
	want(t, "abuse", r, err, 201)
	abuse := r.JSON201.Id
	r, err = h.as(fixture.TokenBob).CreateAbuseReportWithResponse(ctx, client.CreateAbuseReport{Target: commentTarget("acme/site", 1, cm.JSON201.Id),
		Category: client.AbuseSpam})
	want(t, "spam", r, err, 201)
	spam := r.JSON201.Id

	h.session(fixture.Alice, "s-alice", time.Hour)
	key := newSoftKey(t)
	p := h.pk("s-alice")
	p.register(key, "key", nil)
	p.must("hide, no check", 200, "POST", "/repos/acme/site/abuse-reports/"+abuse.String()+"/decision",
		map[string]any{"state": "resolved", "action": "hide"})
	p.passkeyed("block", 200, key, "POST", "/enterprises/acme/abuse-reports/"+spam.String()+"/decision",
		map[string]any{"state": "resolved", "action": "block"})
	if a := h.srv.Last(t); a.Event != "abuse.report.decided" || a.Detail["passkey"] == nil {
		t.Fatalf("audit %+v", a)
	}
}
