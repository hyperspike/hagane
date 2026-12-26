package server_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestAutoMerge: enabled, it waits for the required checks and merges as
// its enabler once a status unblocks it; disabling, closing and a revoked
// token end it.
func TestAutoMerge(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenAgentBob)
	git := h.srv.Git
	W := fixture.RepoWidgets
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "ci",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}},
		Rules: []client.RulesetRule{{Type: client.RequiredStatusChecks, Parameters: &client.PullRequestRuleParameters{
			RequiredStatusChecks: &[]client.RequiredStatusCheck{{Context: "ci"}}}}}})
	want(t, "the ruleset", rs, err, 201)
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main"})
	want(t, "open", cr, err, 201)
	squash := client.MergeMethodSquash
	en, err := dave.EnablePullAutoMergeWithResponse(ctx, "acme", "widgets", 1, client.EnableAutoMerge{})
	want(t, "dave can't see it", en, err, 404)
	en, err = agent.EnablePullAutoMergeWithResponse(ctx, "acme", "widgets", 1, client.EnableAutoMerge{})
	want(t, "an agent", en, err, 403)
	en, err = alice.EnablePullAutoMergeWithResponse(ctx, "acme", "widgets", 1, client.EnableAutoMerge{Method: &squash, CommitTitle: ptr("Add w, squashed")})
	want(t, "alice enables it", en, err, 200)
	if a := en.JSON200.AutoMerge; a == nil || a.EnabledBy.Login != "alice" || a.Method != squash || en.JSON200.ViewerCan.Merge ||
		en.JSON200.ViewerCan.AutoMerge == nil || !*en.JSON200.ViewerCan.AutoMerge {
		t.Fatalf("enabled %+v, can %+v", en.JSON200.AutoMerge, en.JSON200.ViewerCan)
	}
	try := func(want int) {
		t.Helper()
		n, err := h.srv.AutoMerges(ctx)
		if err != nil || n != want {
			t.Fatalf("auto-merges: %d merged, %v; want %d", n, err, want)
		}
	}
	try(0) // ci hasn't reported
	g, err := bob.GetPullWithResponse(ctx, "acme", "widgets", 1)
	want(t, "get", g, err, 200)
	if g.JSON200.Merged || g.JSON200.AutoMerge == nil || g.JSON200.AutoMerge.LastError == nil ||
		!strings.Contains(*g.JSON200.AutoMerge.LastError, "ci hasn't reported") {
		t.Fatalf("after a blocked try: merged %v, %+v", g.JSON200.Merged, g.JSON200.AutoMerge)
	}
	try(0) // backing off: not due
	st, err := bob.CreateCommitStatusWithResponse(ctx, "acme", "widgets", g.JSON200.Head.Sha, client.CreateCommitStatus{State: client.StatusSuccess,
		Context: ptr("ci")})
	want(t, "ci passes", st, err, 201)
	try(1) // the status nudged it
	g, err = bob.GetPullWithResponse(ctx, "acme", "widgets", 1)
	want(t, "get", g, err, 200)
	if !g.JSON200.Merged || g.JSON200.MergedBy == nil || g.JSON200.MergedBy.Login != "alice" || g.JSON200.MergeMethod == nil ||
		*g.JSON200.MergeMethod != squash || g.JSON200.AutoMerge != nil {
		t.Fatalf("after the merge: %v by %+v, %v, auto %+v", g.JSON200.Merged, g.JSON200.MergedBy, g.JSON200.MergeMethod, g.JSON200.AutoMerge)
	}
	audited := false
	for _, a := range h.srv.Audit(t) {
		audited = audited || (a.Event == "pull.merged" && a.Operation == "mergePull" && a.Actor == "alice")
	}
	if !audited {
		t.Fatalf("no pull.merged audit record by alice, auto: %+v", h.srv.Audit(t))
	}
	tip := git.Tip(W, "main")
	if c, err := alice.GetCommitWithResponse(ctx, "acme", "widgets", tip, nil); err != nil || c.JSON200 == nil ||
		c.JSON200.Commit.Subject != "Add w, squashed" {
		t.Fatalf("the merge commit: %v %+v", err, c)
	}

	// Disabled: a timeline entry, and nothing is tried.
	br, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "feature/y", From: "main"})
	want(t, "branch", br, err, 201)
	git.Push(W, "feature/y", "Y", map[string]string{"y.txt": "y\n"})
	cr, err = bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add y", Head: "feature/y", Base: "main"})
	want(t, "open #2", cr, err, 201)
	n := cr.JSON201.Number
	en, err = bob.EnablePullAutoMergeWithResponse(ctx, "acme", "widgets", n, client.EnableAutoMerge{})
	want(t, "bob enables it", en, err, 200)
	dis, err := bob.DisablePullAutoMergeWithResponse(ctx, "acme", "widgets", n)
	want(t, "bob disables it", dis, err, 200)
	if dis.JSON200.AutoMerge != nil {
		t.Fatal("still enabled")
	}
	dis, err = bob.DisablePullAutoMergeWithResponse(ctx, "acme", "widgets", n)
	want(t, "again", dis, err, 200)
	kinds := func() map[string]int {
		t.Helper()
		tl, err := alice.ListIssueTimelineWithResponse(ctx, "acme", "widgets", n, nil)
		want(t, "timeline", tl, err, 200)
		out := map[string]int{}
		for _, it := range tl.JSON200.Items {
			out[string(it.Kind)]++
			if it.Kind == client.TimelineAutoMergeDisabled && it.Data != nil {
				out["reason:"+(*it.Data)["reason"].(string)]++
			}
		}
		return out
	}
	if k := kinds(); k["auto_merge_enabled"] != 1 || k["auto_merge_disabled"] != 1 || k["reason:disabled"] != 1 {
		t.Fatalf("timeline %v", k)
	}
	// Bob's token ends: so does the auto-merge he enabled with it.
	en, err = bob.EnablePullAutoMergeWithResponse(ctx, "acme", "widgets", n, client.EnableAutoMerge{})
	want(t, "bob enables it again", en, err, 200)
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE credentials SET revoked_at = now() WHERE principal_id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	try(0)
	if k := kinds(); k["reason:credential_ended"] != 1 {
		t.Fatalf("timeline %v", k)
	}
}
