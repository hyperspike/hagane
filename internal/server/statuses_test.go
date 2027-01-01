package server_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestStatusChecks: commit statuses, and a required_status_checks rule
// that blocks merging until they succeed on an up-to-date head.
func TestStatusChecks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	git := h.srv.Git
	W := fixture.RepoWidgets
	checks := func(cs ...string) *[]client.RequiredStatusCheck {
		out := []client.RequiredStatusCheck{}
		for _, c := range cs {
			out = append(out, client.RequiredStatusCheck{Context: c})
		}
		return &out
	}
	cond := client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}}
	for name, params := range map[string]*client.PullRequestRuleParameters{
		"no contexts":   nil,
		"empty":         {RequiredStatusChecks: checks()},
		"review params": {RequiredStatusChecks: checks("ci"), RequiredApprovingReviewCount: ptr(1)},
	} {
		bad, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "x", Conditions: cond,
			Rules: []client.RulesetRule{{Type: client.RequiredStatusChecks, Parameters: params}}})
		want(t, name, bad, err, 400)
	}
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "ci", Conditions: cond,
		Rules: []client.RulesetRule{{Type: client.RequiredStatusChecks, Parameters: &client.PullRequestRuleParameters{
			RequiredStatusChecks: checks("ci/build", "lint"), StrictRequiredStatusChecksPolicy: ptr(true)}}}})
	want(t, "the ruleset", rs, err, 201)
	if p := rs.JSON201.Rules[0].Parameters; p == nil || len(*p.RequiredStatusChecks) != 2 || !*p.StrictRequiredStatusChecksPolicy {
		t.Fatalf("rule %+v", rs.JSON201.Rules[0])
	}

	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main"})
	want(t, "open", cr, err, 201)
	blockers := func() ([]string, string, bool) {
		t.Helper()
		r, err := bob.GetPullWithResponse(ctx, "acme", "widgets", 1)
		want(t, "get", r, err, 200)
		var kinds, msgs []string
		if r.JSON200.MergeBlockers != nil {
			for _, b := range *r.JSON200.MergeBlockers {
				kinds, msgs = append(kinds, string(b.Kind)), append(msgs, b.Message)
			}
		}
		return kinds, strings.Join(msgs, " "), r.JSON200.ViewerCan.Merge
	}
	head := cr.JSON201.Head.Sha
	if k, m, can := blockers(); !slices.Equal(k, []string{"status_checks"}) || can || !strings.Contains(m, "lint hasn't reported") {
		t.Fatalf("blockers %v (%s), can merge %v", k, m, can)
	}
	set := func(as *client.ClientWithResponses, sha, context string, state client.StatusState, code int) {
		t.Helper()
		r, err := as.CreateCommitStatusWithResponse(ctx, "acme", "widgets", sha, client.CreateCommitStatus{State: state, Context: &context,
			TargetUrl: ptr("https://ci.example/1")})
		want(t, context+" "+string(state), r, err, code)
	}
	set(dave, head, "lint", client.StatusSuccess, 404) // can't see widgets
	set(bob, strings.Repeat("0", 40), "lint", client.StatusSuccess, 404)
	bu, err := bob.CreateCommitStatusWithResponse(ctx, "acme", "widgets", head, client.CreateCommitStatus{State: client.StatusSuccess,
		TargetUrl: ptr("javascript:alert(1)")})
	want(t, "a bad target_url", bu, err, 400)
	set(bob, head, "ci/build", client.StatusSuccess, 201)
	set(bob, head, "lint", client.StatusFailure, 201)
	if k, m, _ := blockers(); !slices.Equal(k, []string{"status_checks"}) || !strings.Contains(m, "lint is failure") || strings.Contains(m, "ci/build") {
		t.Fatalf("after a failure: %v (%s)", k, m)
	}
	cs, err := bob.GetCombinedStatusWithResponse(ctx, "acme", "widgets", head)
	want(t, "combined", cs, err, 200)
	if cs.JSON200.State != client.StatusFailure || len(cs.JSON200.Statuses) != 2 || cs.JSON200.Statuses[0].Context != "ci/build" ||
		cs.JSON200.Statuses[1].Creator == nil || cs.JSON200.Statuses[1].Creator.Login != "bob" {
		t.Fatalf("combined %+v", cs.JSON200)
	}
	set(bob, head, "lint", client.StatusSuccess, 201)
	if k, _, can := blockers(); len(k) != 0 || !can {
		t.Fatalf("all green: %v, can merge %v", k, can)
	}
	if cs, _ := bob.GetCombinedStatusWithResponse(ctx, "acme", "widgets", head); cs.JSON200.State != client.StatusSuccess {
		t.Fatalf("combined %s", cs.JSON200.State)
	}
	// main moves on: strict needs the head brought up to date, and the
	// checks run again on the new head.
	git.Push(W, "main", "Elsewhere", map[string]string{"NOTES.md": "notes\n"})
	if k, _, can := blockers(); !slices.Equal(k, []string{"behind"}) || can {
		t.Fatalf("behind: %v, can merge %v", k, can)
	}
	up, err := bob.UpdatePullBranchWithResponse(ctx, "acme", "widgets", 1, client.UpdatePullBranch{})
	want(t, "update the branch", up, err, 200)
	if k, _, _ := blockers(); !slices.Equal(k, []string{"status_checks"}) {
		t.Fatalf("new head: %v", k)
	}
	g, _ := bob.GetPullWithResponse(ctx, "acme", "widgets", 1)
	set(bob, g.JSON200.Head.Sha, "ci/build", client.StatusSuccess, 201)
	set(bob, g.JSON200.Head.Sha, "lint", client.StatusSuccess, 201)
	m, err := bob.MergePullWithResponse(ctx, "acme", "widgets", 1, nil, client.MergePull{})
	want(t, "merge", m, err, 200)

	ev, err := alice.ListRepoEventsWithResponse(ctx, "acme", "widgets", &client.ListRepoEventsParams{Limit: ptr(100)})
	want(t, "events", ev, err, 200)
	n := 0
	for _, e := range ev.JSON200.Items {
		if e.Type == "status.created" {
			n++
		}
	}
	if n != 5 {
		t.Fatalf("%d status.created events", n)
	}
	audited := 0
	for _, a := range h.srv.Audit(t) {
		if a.Event == "status.created" && a.Resource == "commit:"+g.JSON200.Head.Sha {
			audited++
		}
	}
	if audited != 2 {
		t.Fatalf("%d status.created audit records", audited)
	}
}

// TestStatusSource (#28): a required status check in the shape of an
// Actions job's context counts only the statuses Actions wrote, unless
// its rule says any source will do; other contexts count any status.
func TestStatusSource(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	const job, mirror, outside = "CI / test (pull_request)", "GitHub / test (push)", "woodpecker/build"
	cond := client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}}
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "ci", Conditions: cond,
		Rules: []client.RulesetRule{{Type: client.RequiredStatusChecks, Parameters: &client.PullRequestRuleParameters{
			RequiredStatusChecks: &[]client.RequiredStatusCheck{{Context: job}, {Context: mirror, Source: ptr(client.CheckFromAny)},
				{Context: outside}}}}}})
	want(t, "the ruleset", rs, err, 201)
	got := map[string]client.RequiredStatusCheckSource{}
	for _, c := range *rs.JSON201.Rules[0].Parameters.RequiredStatusChecks {
		if c.Source != nil {
			got[c.Context] = *c.Source
		}
	}
	if got[job] != client.CheckFromActions || got[mirror] != client.CheckFromAny || got[outside] != client.CheckFromAny {
		t.Fatalf("sources %v", got)
	}
	bad, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "bad", Conditions: cond,
		Rules: []client.RulesetRule{{Type: client.RequiredStatusChecks, Parameters: &client.PullRequestRuleParameters{
			RequiredStatusChecks: &[]client.RequiredStatusCheck{{Context: job, Source: ptr(client.RequiredStatusCheckSource("anyone"))}}}}}})
	want(t, "an unknown source", bad, err, 400)

	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main"})
	want(t, "open", cr, err, 201)
	head := cr.JSON201.Head.Sha
	blockers := func() (string, bool) {
		t.Helper()
		r, err := bob.GetPullWithResponse(ctx, "acme", "widgets", 1)
		want(t, "get", r, err, 200)
		var msgs []string
		if r.JSON200.MergeBlockers != nil {
			for _, b := range *r.JSON200.MergeBlockers {
				msgs = append(msgs, b.Message)
			}
		}
		return strings.Join(msgs, " "), r.JSON200.ViewerCan.Merge
	}
	for _, c := range []string{job, mirror, outside} {
		r, err := bob.CreateCommitStatusWithResponse(ctx, "acme", "widgets", head, client.CreateCommitStatus{State: client.StatusSuccess, Context: ptr(c)})
		want(t, c, r, err, 201)
		if r.JSON201.Source != client.StatusFromAPI {
			t.Fatalf("%s's source %q", c, r.JSON201.Source)
		}
	}
	if m, can := blockers(); can || m != "Required checks: "+job+" hasn't reported from Actions." {
		t.Fatalf("on posted statuses: %q, can merge %v", m, can)
	}
	// Actions' failure, then its success, decide it, whatever is posted after.
	actions := func(state string) {
		t.Helper()
		if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO commit_statuses (repo_id, sha, context, state, created_at, source)
			VALUES ($1, $2, $3, $4, now(), 'actions')`, fixture.RepoWidgets, head, job, state); err != nil {
			t.Fatal(err)
		}
	}
	actions("failure")
	if m, can := blockers(); can || !strings.Contains(m, job+" is failure") {
		t.Fatalf("on Actions' failure: %q, can merge %v", m, can)
	}
	r, err := bob.CreateCommitStatusWithResponse(ctx, "acme", "widgets", head, client.CreateCommitStatus{State: client.StatusSuccess, Context: ptr(job)})
	want(t, "over Actions' failure", r, err, 201)
	if m, can := blockers(); can || !strings.Contains(m, job+" is failure") {
		t.Fatalf("posted over Actions' failure: %q, can merge %v", m, can)
	}
	actions("success")
	if m, can := blockers(); !can {
		t.Fatalf("on Actions' success: %q", m)
	}
	cs, err := bob.GetCombinedStatusWithResponse(ctx, "acme", "widgets", head)
	want(t, "combined", cs, err, 200)
	for _, s := range cs.JSON200.Statuses {
		if s.Context == job && s.Source != client.StatusFromActions {
			t.Fatalf("the job's latest %+v", s)
		}
	}
}
