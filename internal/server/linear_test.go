package server_test

import (
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// TestLinearHistory: under required_linear_history, Hagane makes no merge
// commit on the branch: not merging by merge, not enabling auto-merge so,
// not updating a protected head by merge. Squash still merges.
func TestLinearHistory(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "linear",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH", "feature/*"}}},
		Rules:      []client.RulesetRule{{Type: client.RequiredLinearHistory}}})
	want(t, "the ruleset", rs, err, 201)
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main"})
	want(t, "open", cr, err, 201)

	merge, squash := client.MergeMethodMerge, client.MergeMethodSquash
	m, err := bob.MergePullWithResponse(ctx, "acme", "widgets", 1, nil, client.MergePull{Method: &merge})
	want(t, "by merge", m, err, 403)
	if code(t, m.Body) != "ruleset_violation" {
		t.Fatalf("code %s", m.Body)
	}
	en, err := bob.EnablePullAutoMergeWithResponse(ctx, "acme", "widgets", 1, client.EnableAutoMerge{Method: &merge})
	want(t, "auto-merge by merge", en, err, 403)
	up, err := bob.UpdatePullBranchWithResponse(ctx, "acme", "widgets", 1, client.UpdatePullBranch{})
	want(t, "update feature/x by merge", up, err, 403)

	// A merge commit made elsewhere can't become a protected branch.
	W := server.RepoKey{ID: fixture.RepoWidgets}
	mainTip, _, _ := h.srv.Git.Branch(ctx, W, "main")
	h.srv.Git.MoveAs(fixture.RepoWidgets, "scratch", mainTip, 42)
	xTip, _, _ := h.srv.Git.Branch(ctx, W, "feature/x")
	mc, err := h.srv.Git.Merge(ctx, W, server.Merge{Target: "scratch", ExpectedTarget: mainTip, Source: xTip, Method: "merge",
		Message: "Merge x\n", Author: api.Signature{Name: "b", Email: "b@x", Date: time.Now()}})
	if err != nil {
		t.Fatal(err)
	}
	cb, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "feature/m", From: mc})
	want(t, "a protected branch at a merge", cb, err, 403)
	cb, err = bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "dev/m", From: mc})
	want(t, "an unprotected one", cb, err, 201)
	rn, err := bob.RenameBranchWithResponse(ctx, "acme", "widgets", "dev/m", nil, client.RenameBranch{NewName: "feature/m"})
	want(t, "renamed into protection", rn, err, 403)
	cb, err = bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "feature/ok", From: "main"})
	want(t, "a protected branch at main", cb, err, 201)

	m, err = bob.MergePullWithResponse(ctx, "acme", "widgets", 1, nil, client.MergePull{Method: &squash})
	want(t, "by squash", m, err, 200)

	// Evaluate mode only reports.
	ev := client.RulesetEnforcementEvaluate
	r, err := alice.UpdateRepoRulesetWithResponse(ctx, "acme", "widgets", rs.JSON201.Id, client.UpdateRuleset{Enforcement: &ev})
	want(t, "evaluate", r, err, 200)
	h.srv.Git.MoveAs(fixture.RepoWidgets, "feature/y", *m.JSON200.MergeCommitSha, 42)
	h.srv.Git.PushAs(fixture.RepoWidgets, "feature/y", "Y", map[string]string{"pkg/w/y.go": "package w\n"}, 42)
	cr, err = bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Again", Head: "feature/y", Base: "main"})
	if cr.StatusCode() != 201 {
		t.Fatalf("open again: %s", cr.Body)
	}
	{
		m, err = bob.MergePullWithResponse(ctx, "acme", "widgets", cr.JSON201.Number, nil, client.MergePull{Method: &merge})
		want(t, "by merge, evaluated", m, err, 200)
		found := false
		for _, a := range h.srv.Audit(t) {
			found = found || (a.Event == "ruleset.evaluated" && a.Operation == "mergePull")
		}
		if !found {
			t.Fatal("no ruleset.evaluated record")
		}
	}
}
