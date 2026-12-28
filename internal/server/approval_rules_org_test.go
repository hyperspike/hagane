package server_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// securityTeam makes acme's security team, writing widgets, with erin on
// it.
func securityTeam(t *testing.T, h *harness) *client.ClientWithResponses {
	t.Helper()
	_, tok := addErin(t, h)
	alice := h.as(fixture.TokenAlice)
	tm, err := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "security"})
	want(t, "team", tm, err, 201)
	sr, err := alice.SetTeamRepositoryWithResponse(ctx, "acme", "security", "widgets", client.SetTeamRepository{Role: "write"})
	want(t, "security writes widgets", sr, err, 200)
	am, err := alice.AddTeamMemberWithResponse(ctx, "acme", "security", "erin", client.SetTeamMember{})
	want(t, "erin on security", am, err, 204)
	return h.as(tok)
}

// TestOrgApprovalRules: an org's rule applies to the repos it targets,
// which list it as inherited and can't change it; its people must be of
// the org; it blocks and is satisfied as a repo's rule is; and a repo
// raises the bar with a rule of its own.
func TestOrgApprovalRules(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	erin := securityTeam(t, h)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)

	mk := func(c *client.ClientWithResponses, b client.CreateApprovalRule, status int) *client.ApprovalRule {
		t.Helper()
		r, err := c.CreateOrgApprovalRuleWithResponse(ctx, "acme", b)
		want(t, "org rule "+b.Name, r, err, status)
		return r.JSON201
	}
	widgets := &client.PatternCondition{Include: []string{"widg*"}}
	mk(bob, client.CreateApprovalRule{Name: "Security", Teams: &[]string{"security"}}, 403)
	mk(alice, client.CreateApprovalRule{Name: "Security", Users: &[]string{"erin"}}, 400) // erin isn't of the org
	mk(alice, client.CreateApprovalRule{Name: "Security", RepositoryName: &client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}}, 400)
	sec := mk(alice, client.CreateApprovalRule{Name: "Security", Teams: &[]string{"security"}, RepositoryName: widgets}, 201)
	if sec.Level != client.ApprovalRuleOrg || val(sec.Source) != "acme" || sec.RepositoryName.Include[0] != "widg*" {
		t.Fatalf("created %+v", sec)
	}
	if a := h.srv.Last(t); a.Event != "org.approvalrule.created" || !strings.HasPrefix(a.Resource, "org:") {
		t.Fatalf("audit %+v", a)
	}
	mk(alice, client.CreateApprovalRule{Name: "security"}, 409)
	mk(alice, client.CreateApprovalRule{Name: "Site only", Users: &[]string{"dave"}, RepositoryName: &client.PatternCondition{Include: []string{"site"}}}, 201)

	// widgets inherits Security and not Site only; its own rule lists first.
	own, err := alice.CreateRepoApprovalRuleWithResponse(ctx, "acme", "widgets", client.CreateApprovalRule{Name: "Leads",
		Users: &[]string{"alice"}, RequiredApprovals: ptr(0)})
	want(t, "own rule", own, err, 201)
	l, err := bob.ListRepoApprovalRulesWithResponse(ctx, "acme", "widgets")
	want(t, "list", l, err, 200)
	if it := l.JSON200.Items; len(it) != 2 || it[0].Name != "Leads" || it[0].Level != client.ApprovalRuleRepo ||
		it[1].Name != "Security" || it[1].Level != client.ApprovalRuleOrg {
		t.Fatalf("repo list %+v", it)
	}
	g, err := bob.GetRepoApprovalRuleWithResponse(ctx, "acme", "widgets", sec.Id)
	want(t, "get inherited", g, err, 200)
	up, err := alice.UpdateRepoApprovalRuleWithResponse(ctx, "acme", "widgets", sec.Id, client.UpdateApprovalRule{RequiredApprovals: ptr(0)})
	want(t, "the repo can't lower it", up, err, 409)
	d, err := alice.DeleteRepoApprovalRuleWithResponse(ctx, "acme", "widgets", sec.Id)
	want(t, "nor delete it", d, err, 409)
	rr, err := alice.CreateRepoApprovalRuleWithResponse(ctx, "acme", "widgets", client.CreateApprovalRule{Name: "x",
		RepositoryName: widgets})
	want(t, "a repo rule with a repo condition", rr, err, 400)
	ls, err := alice.ListRepoApprovalRulesWithResponse(ctx, "acme", "site")
	want(t, "site's", ls, err, 200)
	if it := ls.JSON200.Items; len(it) != 1 || it[0].Name != "Site only" {
		t.Fatalf("site's list %+v", it)
	}
	ol, err := alice.ListOrgApprovalRulesWithResponse(ctx, "acme")
	want(t, "org list", ol, err, 200)
	if len(ol.JSON200.Items) != 2 {
		t.Fatalf("org list %+v", ol.JSON200.Items)
	}

	// On a pull request: the org's rule blocks, and asks its team.
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main"})
	want(t, "open", cr, err, 201)
	n := cr.JSON201.Number
	if rt := cr.JSON201.RequestedTeams; len(rt) != 1 || rt[0].Slug != "security" {
		t.Fatalf("team requests %+v", rt)
	}
	if rv := cr.JSON201.RequestedReviewers; len(rv) != 1 || rv[0].Login != "alice" {
		t.Fatalf("review requests %+v", rv) // Leads, optional, still asks
	}
	gp, err := bob.GetPullWithResponse(ctx, "acme", "widgets", n)
	want(t, "get", gp, err, 200)
	if bl := gp.JSON200.MergeBlockers; bl == nil || len(*bl) != 1 || (*bl)[0].RulesetId != sec.Id ||
		!strings.Contains((*bl)[0].Message, "Security (org)") || gp.JSON200.ViewerCan.Merge {
		t.Fatalf("blockers %+v", gp.JSON200.MergeBlockers)
	}
	ap, err := erin.CreatePullReviewWithResponse(ctx, "acme", "widgets", n, client.CreatePullReview{Event: client.ReviewEventApprove})
	want(t, "erin approves", ap, err, 201)
	st, err := bob.GetPullApprovalRulesWithResponse(ctx, "acme", "widgets", n)
	want(t, "states", st, err, 200)
	if it := st.JSON200.Items; len(it) != 2 || it[1].Level != client.ApprovalRuleOrg || !it[1].Satisfied {
		t.Fatalf("states %+v", it)
	}

	// The repo raises the bar with a rule of its own: two of security.
	more, err := alice.CreateRepoApprovalRuleWithResponse(ctx, "acme", "widgets", client.CreateApprovalRule{Name: "Security, twice",
		Teams: &[]string{"security"}, RequiredApprovals: ptr(2)})
	want(t, "raise", more, err, 201)
	gp, err = bob.GetPullWithResponse(ctx, "acme", "widgets", n)
	want(t, "get", gp, err, 200)
	if gp.JSON200.ViewerCan.Merge {
		t.Fatalf("merges past the raised bar: %+v", gp.JSON200.MergeBlockers)
	}

	// Changing and deleting it is the org's.
	ou, err := alice.UpdateOrgApprovalRuleWithResponse(ctx, "acme", sec.Id, client.UpdateApprovalRule{
		RepositoryName: &client.PatternCondition{Include: []string{"site"}}})
	want(t, "retarget", ou, err, 200)
	if a := h.srv.Last(t); a.Event != "org.approvalrule.updated" || a.Detail["before"] == nil {
		t.Fatalf("audit %+v", a)
	}
	l, err = bob.ListRepoApprovalRulesWithResponse(ctx, "acme", "widgets")
	want(t, "list", l, err, 200)
	if slices.ContainsFunc(l.JSON200.Items, func(r client.ApprovalRule) bool { return r.Id == sec.Id }) {
		t.Fatalf("widgets still inherits it: %+v", l.JSON200.Items)
	}
	od, err := alice.DeleteOrgApprovalRuleWithResponse(ctx, "acme", sec.Id)
	want(t, "delete", od, err, 204)
	og, err := alice.GetOrgApprovalRuleWithResponse(ctx, "acme", sec.Id)
	want(t, "gone", og, err, 404)
}

// TestApprovalRulePushers: who pushed is recorded from the ref stream, the
// branch's last push counting for the head a pull request opens with;
// except_last_pusher bars the head's pusher's approval, except_pushers
// everyone's who pushed.
func TestApprovalRulePushers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	erin := securityTeam(t, h)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	git := h.srv.Git
	for id, gid := range map[string]int{fixture.Alice: 51, fixture.Bob: 52} {
		if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = $2 WHERE id = $1`, id, gid); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 53 WHERE login = 'erin'`); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"alice": 51, "bob": 52, "erin": 53}
	drain := func() {
		t.Helper()
		if err := h.srv.Pushes(ctx); err != nil {
			t.Fatal(err)
		}
	}
	drain() // the stream starts from now

	r, err := alice.CreateRepoApprovalRuleWithResponse(ctx, "acme", "widgets", client.CreateApprovalRule{Name: "Reviewers",
		Users: &[]string{"alice"}, Teams: &[]string{"security"}, PusherApprovals: ptr(client.PushersExceptLast)})
	want(t, "rule", r, err, 201)
	if r.JSON201.PusherApprovals != client.PushersExceptLast {
		t.Fatalf("rule %+v", r.JSON201)
	}
	// alice pushes the branch before bob opens the pull request.
	git.PushAs(fixture.RepoWidgets, "feature/x", "Alice's", map[string]string{"pkg/w/a.go": "package w\n"}, 51)
	drain()
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main"})
	want(t, "open", cr, err, 201)
	n := cr.JSON201.Number
	state := func() client.PullApprovalRule {
		t.Helper()
		s, err := bob.GetPullApprovalRulesWithResponse(ctx, "acme", "widgets", n)
		want(t, "rules", s, err, 200)
		if len(s.JSON200.Items) != 1 {
			t.Fatalf("rules %+v", s.JSON200.Items)
		}
		return s.JSON200.Items[0]
	}
	logins := func(rs []client.PrincipalRef) string {
		var out []string
		for _, r := range rs {
			out = append(out, r.Login)
		}
		return strings.Join(out, ",")
	}
	ap, err := alice.CreatePullReviewWithResponse(ctx, "acme", "widgets", n, client.CreatePullReview{Event: client.ReviewEventApprove})
	want(t, "alice approves", ap, err, 201)
	if s := state(); s.Approvals != 0 || logins(s.PushersExcluded) != "alice" {
		t.Fatalf("alice pushed the head: %+v", s)
	}
	// erin pushes: now alice's counts and erin's wouldn't.
	git.PushAs(fixture.RepoWidgets, "feature/x", "Erin's", map[string]string{"pkg/w/e.go": "package w\n"}, 53)
	drain()
	if s := state(); s.Approvals != 1 || logins(s.ApprovedBy) != "alice" || logins(s.PushersExcluded) != "erin" {
		t.Fatalf("erin pushed the head: %+v", s)
	}
	ap, err = erin.CreatePullReviewWithResponse(ctx, "acme", "widgets", n, client.CreatePullReview{Event: client.ReviewEventApprove})
	want(t, "erin approves", ap, err, 201)
	if s := state(); s.Approvals != 1 {
		t.Fatalf("erin's approval counts: %+v", s)
	}
	// Nobody who pushed: neither counts.
	up, err := alice.UpdateRepoApprovalRuleWithResponse(ctx, "acme", "widgets", r.JSON201.Id, client.UpdateApprovalRule{
		PusherApprovals: ptr(client.PushersExceptAll)})
	want(t, "except pushers", up, err, 200)
	if s := state(); s.Approvals != 0 || s.Satisfied || logins(s.PushersExcluded) != "alice,erin" {
		t.Fatalf("except pushers: %+v", s)
	}
	g, err := bob.GetPullWithResponse(ctx, "acme", "widgets", n)
	want(t, "get", g, err, 200)
	if bl := g.JSON200.MergeBlockers; bl == nil || len(*bl) != 1 || !strings.Contains((*bl)[0].Message, "anyone who pushed") {
		t.Fatalf("blockers %+v", g.JSON200.MergeBlockers)
	}
	// Back to counting everyone.
	up, err = alice.UpdateRepoApprovalRuleWithResponse(ctx, "acme", "widgets", r.JSON201.Id, client.UpdateApprovalRule{
		PusherApprovals: ptr(client.PushersCount)})
	want(t, "count", up, err, 200)
	if s := state(); s.Approvals != 2 || len(s.PushersExcluded) != 0 {
		t.Fatalf("count: %+v", s)
	}
	bad, err := alice.UpdateRepoApprovalRuleWithResponse(ctx, "acme", "widgets", r.JSON201.Id, client.UpdateApprovalRule{
		PusherApprovals: ptr(client.PusherApprovals("nobody"))})
	if err == nil && bad.StatusCode() != 400 {
		t.Fatalf("a bad pusher_approvals: %d", bad.StatusCode())
	}
}

// TestApprovalRuleReviewRequests: opening a pull request asks the rules
// that apply, people and teams, never the author; a push that brings a
// rule in asks it, and a retarget too; a rule asks once.
func TestApprovalRuleReviewRequests(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	securityTeam(t, h)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	git := h.srv.Git
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 52 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"bob": 52}
	drain := func() {
		t.Helper()
		if err := h.srv.Pushes(ctx); err != nil {
			t.Fatal(err)
		}
	}
	drain()
	mk := func(b client.CreateApprovalRule) {
		t.Helper()
		r, err := alice.CreateRepoApprovalRuleWithResponse(ctx, "acme", "widgets", b)
		want(t, "rule "+b.Name, r, err, 201)
	}
	mk(client.CreateApprovalRule{Name: "Everything", Users: &[]string{"bob"}, Teams: &[]string{"security"}})
	mk(client.CreateApprovalRule{Name: "Changelog", Users: &[]string{"alice"}, Paths: &[]string{"CHANGELOG.md"}})
	mk(client.CreateApprovalRule{Name: "Releases", Users: &[]string{"erin"}, Branches: &[]string{"release-*"}})

	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main"})
	want(t, "open", cr, err, 201)
	n := cr.JSON201.Number
	requested := func() (string, string) {
		t.Helper()
		g, err := bob.GetPullWithResponse(ctx, "acme", "widgets", n)
		want(t, "get", g, err, 200)
		var people, teams []string
		for _, r := range g.JSON200.RequestedReviewers {
			people = append(people, r.Login)
		}
		for _, r := range g.JSON200.RequestedTeams {
			teams = append(teams, r.Slug)
		}
		slices.Sort(people)
		return strings.Join(people, ","), strings.Join(teams, ",")
	}
	if p, tm := requested(); p != "" || tm != "security" {
		t.Fatalf("opened: people %q teams %q", p, tm) // bob is the author; Changelog doesn't apply
	}

	// A push that changes the changelog brings Changelog in.
	git.PushAs(fixture.RepoWidgets, "feature/x", "Log", map[string]string{"CHANGELOG.md": "# w\n"}, 52)
	drain()
	if p, _ := requested(); p != "alice" {
		t.Fatalf("after the push: %q", p)
	}
	tl, err := bob.ListIssueTimelineWithResponse(ctx, "acme", "widgets", n, nil)
	want(t, "timeline", tl, err, 200)
	found := false
	for _, e := range tl.JSON200.Items {
		if e.Kind == "review_requested" && e.Data != nil && (*e.Data)["approval_rule"] == "Changelog" && (*e.Data)["reviewer"] == "alice" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no timeline entry: %+v", tl.JSON200.Items)
	}
	// Withdrawn, it isn't asked again by the next push.
	rm, err := alice.RemovePullReviewRequestWithResponse(ctx, "acme", "widgets", n, "alice")
	want(t, "withdraw", rm, err, 200)
	git.PushAs(fixture.RepoWidgets, "feature/x", "Log more", map[string]string{"CHANGELOG.md": "# w\n\nMore.\n"}, 52)
	drain()
	if p, _ := requested(); p != "" {
		t.Fatalf("asked again: %q", p)
	}

	// A new base brings Releases in.
	up, err := bob.UpdatePullWithResponse(ctx, "acme", "widgets", n, client.UpdatePull{Base: ptr("release-1")})
	want(t, "retarget", up, err, 200)
	if p, _ := requested(); p != "erin" {
		t.Fatalf("after the retarget: %q", p)
	}
}

// TestDraftReviewRequests: a draft asks neither its code owners nor its
// approval rules, by opening, pushing or retargeting; marking it ready asks
// both, with pull.review_requested; a draft again keeps its requests, and
// ready again doesn't ask whoever withdrew. Asking by hand still works.
func TestDraftReviewRequests(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	securityTeam(t, h)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	git := h.srv.Git
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 52 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"bob": 52}
	drain := func() {
		t.Helper()
		if err := h.srv.Pushes(ctx); err != nil {
			t.Fatal(err)
		}
	}
	drain()
	for _, b := range []string{"main", "release-1"} {
		git.Push(fixture.RepoWidgets, b, "Owners", map[string]string{"CODEOWNERS": "pkg/ @alice\n"})
	}
	r, err := alice.CreateRepoApprovalRuleWithResponse(ctx, "acme", "widgets", client.CreateApprovalRule{Name: "Security",
		Teams: &[]string{"security"}})
	want(t, "rule", r, err, 201)
	r, err = alice.CreateRepoApprovalRuleWithResponse(ctx, "acme", "widgets", client.CreateApprovalRule{Name: "Releases",
		Users: &[]string{"erin"}, Branches: &[]string{"release-*"}})
	want(t, "release rule", r, err, 201)

	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main", Draft: ptr(true)})
	want(t, "open a draft", cr, err, 201)
	n := cr.JSON201.Number
	requested := func() (string, string) {
		t.Helper()
		g, err := bob.GetPullWithResponse(ctx, "acme", "widgets", n)
		want(t, "get", g, err, 200)
		var people, teams []string
		for _, r := range g.JSON200.RequestedReviewers {
			people = append(people, r.Login)
		}
		for _, r := range g.JSON200.RequestedTeams {
			teams = append(teams, r.Slug)
		}
		slices.Sort(people)
		return strings.Join(people, ","), strings.Join(teams, ",")
	}
	if p, tm := requested(); p != "" || tm != "" {
		t.Fatalf("a draft asked: %q %q", p, tm)
	}
	// Pushing and retargeting a draft ask nobody either.
	git.PushAs(fixture.RepoWidgets, "feature/x", "More", map[string]string{"pkg/w/more.go": "package w\n"}, 52)
	drain()
	up, err := bob.UpdatePullWithResponse(ctx, "acme", "widgets", n, client.UpdatePull{Base: ptr("release-1")})
	want(t, "retarget the draft", up, err, 200)
	if p, tm := requested(); p != "" || tm != "" {
		t.Fatalf("a draft's push or retarget asked: %q %q", p, tm)
	}
	// By hand, on a draft, still works.
	rq, err := bob.RequestPullReviewersWithResponse(ctx, "acme", "widgets", n, client.PullReviewerLogins{Reviewers: &[]string{"alice"}})
	want(t, "ask alice by hand", rq, err, 200)
	if p, _ := requested(); p != "alice" {
		t.Fatalf("by hand: %q", p)
	}
	rm, err := bob.RemovePullReviewRequestWithResponse(ctx, "acme", "widgets", n, "alice")
	want(t, "withdraw", rm, err, 200)

	events := func() int {
		t.Helper()
		var c int
		if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM events WHERE repo_id = $1 AND type = 'pull.review_requested'
			AND payload ? 'approval_rule' OR repo_id = $1 AND type = 'pull.review_requested' AND payload ? 'code_owner'`,
			fixture.RepoWidgets).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	// Ready: the code owner (alice, the base's CODEOWNERS), Security's team
	// and Releases' erin, the base being release-1 now.
	up, err = bob.UpdatePullWithResponse(ctx, "acme", "widgets", n, client.UpdatePull{Draft: ptr(false)})
	want(t, "ready", up, err, 200)
	if p, tm := requested(); p != "alice,erin" || tm != "security" {
		t.Fatalf("ready asked %q %q", p, tm)
	}
	if c := events(); c != 3 {
		t.Fatalf("%d pull.review_requested events, want 3", c)
	}
	// A draft again keeps them; alice withdraws; ready again asks nobody.
	up, err = bob.UpdatePullWithResponse(ctx, "acme", "widgets", n, client.UpdatePull{Draft: ptr(true)})
	want(t, "draft again", up, err, 200)
	if p, tm := requested(); p != "alice,erin" || tm != "security" {
		t.Fatalf("a draft again lost requests: %q %q", p, tm)
	}
	rm, err = bob.RemovePullReviewRequestWithResponse(ctx, "acme", "widgets", n, "alice")
	want(t, "alice withdrawn", rm, err, 200)
	up, err = bob.UpdatePullWithResponse(ctx, "acme", "widgets", n, client.UpdatePull{Draft: ptr(false)})
	want(t, "ready again", up, err, 200)
	if p, _ := requested(); p != "erin" {
		t.Fatalf("ready again asked alice: %q", p)
	}
	if c := events(); c != 3 {
		t.Fatalf("%d pull.review_requested events after ready again, want 3", c)
	}
}
