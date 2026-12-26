package server_test

import (
	"slices"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

func branchRuleset(name string, refs []string, repos []string, rules ...client.RulesetRuleType) client.CreateRuleset {
	c := client.CreateRuleset{Name: name, Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: refs}}}
	if repos != nil {
		c.Conditions.RepositoryName = &client.PatternCondition{Include: repos}
	}
	for _, r := range rules {
		c.Rules = append(c.Rules, client.RulesetRule{Type: r})
	}
	return c
}

func TestRulesetLayers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)

	// Who may manage each layer.
	er := branchRuleset("no-deleting-releases", []string{"release-*"}, []string{"~ALL"}, client.Deletion)
	r, err := bob.CreateEnterpriseRulesetWithResponse(ctx, "acme", er)
	want(t, "a user creates an enterprise ruleset", r, err, 403)
	r, err = alice.CreateEnterpriseRulesetWithResponse(ctx, "acme", er)
	want(t, "the enterprise owner does", r, err, 201)
	if r.JSON201.Level != client.RulesetLevelEnterprise || r.JSON201.Source != "acme" {
		t.Fatalf("ruleset %+v", r.JSON201)
	}
	if a := h.srv.Last(t); a.Event != "ruleset.created" || a.Resource != "ruleset:"+r.JSON201.Id.String() {
		t.Fatalf("audit %+v", a)
	}
	or, err := h.as(fixture.TokenDave).CreateOrgRulesetWithResponse(ctx, "acme",
		branchRuleset("x", []string{"~ALL"}, []string{"~ALL"}, client.Update))
	want(t, "a member creates an org ruleset", or, err, 403)
	rr, err := bob.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", branchRuleset("x", []string{"~ALL"}, nil, client.Update))
	want(t, "a writer creates a repo ruleset", rr, err, 403)
	bl, err := bob.ListRepoRulesetsWithResponse(ctx, "acme", "widgets", nil)
	want(t, "a writer lists the repo's rulesets", bl, err, 403)
	ag, err := h.as(fixture.TokenAgentBob).CreateRepoRulesetWithResponse(ctx, "acme", "widgets",
		branchRuleset("x", []string{"~ALL"}, nil, client.Update))
	want(t, "an agent creates a ruleset", ag, err, 403)

	// Validation.
	bad, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets",
		branchRuleset("x", []string{"~ALL"}, []string{"widgets"}, client.Update))
	want(t, "a repo ruleset with a repository condition", bad, err, 400)
	bad2, err := alice.CreateOrgRulesetWithResponse(ctx, "acme", branchRuleset("x", []string{"~ALL"}, nil, client.Update))
	want(t, "an org ruleset with no repository condition", bad2, err, 400)
	bad3, err := alice.CreateOrgRulesetWithResponse(ctx, "acme", branchRuleset("x", []string{"~HEAD"}, []string{"~ALL"}, client.Update))
	want(t, "an unknown special pattern", bad3, err, 400)
	ba := branchRuleset("x", []string{"~ALL"}, []string{"~ALL"}, client.Update)
	ba.BypassActors = &[]client.BypassActor{{Kind: client.BypassActorKindTeam, Name: "nope"}}
	bad4, err := alice.CreateOrgRulesetWithResponse(ctx, "acme", ba)
	want(t, "an unknown team", bad4, err, 400)

	// The enterprise's rule applies in the org's repo.
	d, err := bob.DeleteBranchWithResponse(ctx, "acme", "widgets", "release-1", nil)
	want(t, "bob deletes release-1", d, err, 403)
	if code(t, d.Body) != "ruleset_violation" {
		t.Fatalf("code %s", d.Body)
	}
	d, err = bob.DeleteBranchWithResponse(ctx, "acme", "widgets", "dev", nil)
	want(t, "bob deletes dev", d, err, 204)

	// Another layer adds to it: the most restrictive wins.
	o, err := alice.CreateOrgRulesetWithResponse(ctx, "acme", branchRuleset("widgets-feature", []string{"feature/**"},
		[]string{"Widg*"}, client.Creation))
	want(t, "an org ruleset", o, err, 201)
	c, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "feature/y", From: "main"})
	want(t, "bob creates feature/y", c, err, 403)
	c, err = alice.CreateBranchWithResponse(ctx, "acme", "site", client.CreateBranch{Name: "feature/y", From: "main"})
	want(t, "in a repo the org ruleset doesn't match", c, err, 201)

	// A bypass actor is exempt from that ruleset alone.
	actors := []client.BypassActor{{Kind: client.BypassActorKindRole, Name: "write"}}
	u, err := alice.UpdateOrgRulesetWithResponse(ctx, "acme", o.JSON201.Id, client.UpdateRuleset{BypassActors: &actors})
	want(t, "writers bypass", u, err, 200)
	c, err = bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "feature/y", From: "main"})
	want(t, "bob, bypassing, creates feature/y", c, err, 201)
	d, err = bob.DeleteBranchWithResponse(ctx, "acme", "widgets", "release-1", nil)
	want(t, "bob, bypassing the org's, deletes release-1", d, err, 403)

	// What applies to a ref, from every layer.
	rf, err := bob.GetRulesForRefWithResponse(ctx, "acme", "widgets", &client.GetRulesForRefParams{Ref: "release-2"})
	want(t, "rules for release-2", rf, err, 200)
	if rf.JSON200.Ref != "refs/heads/release-2" || len(rf.JSON200.Rules) != 1 ||
		rf.JSON200.Rules[0].Level != client.AppliedRuleLevelEnterprise || rf.JSON200.Rules[0].Type != "deletion" {
		t.Fatalf("rules %+v", rf.JSON200)
	}
	rf, err = bob.GetRulesForRefWithResponse(ctx, "acme", "widgets", &client.GetRulesForRefParams{Ref: "refs/heads/feature/a/b"})
	want(t, "rules for feature/a/b", rf, err, 200)
	if len(rf.JSON200.Rules) != 1 || !rf.JSON200.Rules[0].Bypassed {
		t.Fatalf("rules %+v", rf.JSON200)
	}

	// Disabled, it does nothing; deleted, it's gone.
	off := client.RulesetEnforcementDisabled
	ue, err := alice.UpdateEnterpriseRulesetWithResponse(ctx, "acme", r.JSON201.Id, client.UpdateRuleset{Enforcement: &off})
	want(t, "disable", ue, err, 200)
	d, err = bob.DeleteBranchWithResponse(ctx, "acme", "widgets", "release-1", nil)
	want(t, "bob deletes release-1, disabled", d, err, 204)
	del, err := alice.DeleteOrgRulesetWithResponse(ctx, "acme", o.JSON201.Id)
	want(t, "delete the org ruleset", del, err, 204)
	g, err := alice.GetOrgRulesetWithResponse(ctx, "acme", o.JSON201.Id)
	want(t, "get it", g, err, 404)
	// A ruleset is found only at its own layer.
	g2, err := alice.GetOrgRulesetWithResponse(ctx, "acme", r.JSON201.Id)
	want(t, "the enterprise's ruleset as the org's", g2, err, 404)
	l, err := alice.ListEnterpriseRulesetsWithResponse(ctx, "acme", nil)
	want(t, "list the enterprise's", l, err, 200)
	if len(l.JSON200.Items) != 1 {
		t.Fatalf("rulesets %+v", l.JSON200.Items)
	}
}

func TestRulesetEvaluateAndAgents(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)

	ev := branchRuleset("trial", []string{"~ALL"}, nil, client.Creation)
	ev.Enforcement = ptr(client.RulesetEnforcementEvaluate)
	r, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", ev)
	want(t, "an evaluate-mode ruleset", r, err, 201)
	c, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "tried", From: "main"})
	want(t, "bob creates a branch, evaluated", c, err, 201)
	var evaluated bool
	for _, a := range h.srv.Audit(t) {
		if a.Event == "ruleset.evaluated" && a.Actor == "bob" && a.Resource == "repo:"+fixture.RepoWidgets {
			evaluated = true
		}
	}
	if !evaluated {
		t.Fatal("no ruleset.evaluated record")
	}

	// Agents never bypass, and the agents rule is for them alone.
	ar := branchRuleset("humans-only", []string{"~ALL"}, nil, client.Agents)
	ar.BypassActors = &[]client.BypassActor{{Kind: client.BypassActorKindUser, Name: "agent-bob"}}
	bad, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", ar)
	want(t, "an agent as a bypass actor", bad, err, 400)
	ar.BypassActors = &[]client.BypassActor{{Kind: client.BypassActorKindRole, Name: "write"}}
	r, err = alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", ar)
	want(t, "humans only", r, err, 201)
	c, err = h.as(fixture.TokenAgentBob).CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "agent", From: "main"})
	want(t, "the agent creates a branch", c, err, 403)
	c, err = bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "human", From: "main"})
	want(t, "bob creates a branch", c, err, 201)

	// A rename deletes one name and creates another: both are checked.
	lock := branchRuleset("keep-dev", []string{"dev"}, nil, client.Deletion)
	r, err = alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", lock)
	want(t, "keep dev", r, err, 201)
	rn, err := bob.RenameBranchWithResponse(ctx, "acme", "widgets", "dev", nil, client.RenameBranch{NewName: "development"})
	want(t, "rename dev", rn, err, 403)
}

// TestPushRuleParams: push rules need their parameters, take only their
// own, appear once a ruleset, and read back as they were kept.
func TestPushRuleParams(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	with := func(rules ...client.RulesetRule) client.CreateRuleset {
		c := branchRuleset("push", []string{"~ALL"}, nil)
		c.Rules = rules
		return c
	}
	re, sw := client.PatternRegex, client.PatternStartsWith
	for name, c := range map[string]client.CreateRuleset{
		"max_file_size without its limit": with(client.RulesetRule{Type: client.RuleMaxFileSize}),
		"max_file_size over its range": with(client.RulesetRule{Type: client.RuleMaxFileSize,
			Parameters: &client.PullRequestRuleParameters{MaxFileSize: ptr(5000)}}),
		"another rule's field": with(client.RulesetRule{Type: client.RuleMaxFileSize,
			Parameters: &client.PullRequestRuleParameters{MaxFileSize: ptr(5), MaxFilePathLength: ptr(10)}}),
		"a bad regex": with(client.RulesetRule{Type: client.RuleCommitMessagePattern,
			Parameters: &client.PullRequestRuleParameters{Operator: &re, Pattern: ptr("(")}}),
		"a pattern without an operator": with(client.RulesetRule{Type: client.RuleCommitMessagePattern,
			Parameters: &client.PullRequestRuleParameters{Pattern: ptr("x")}}),
		"a bad extension": with(client.RulesetRule{Type: client.RuleFileExtensionRestriction,
			Parameters: &client.PullRequestRuleParameters{RestrictedFileExtensions: &[]string{"a/b"}}}),
		"twice": with(
			client.RulesetRule{Type: client.RuleCommitMessagePattern, Parameters: &client.PullRequestRuleParameters{Operator: &sw, Pattern: ptr("A")}},
			client.RulesetRule{Type: client.RuleCommitMessagePattern, Parameters: &client.PullRequestRuleParameters{Operator: &sw, Pattern: ptr("B")}}),
	} {
		r, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", c)
		if err != nil || r.StatusCode() < 400 || r.StatusCode() >= 500 {
			t.Errorf("%s: %v %d %s", name, err, r.StatusCode(), r.Body)
		}
	}
	r, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", with(
		client.RulesetRule{Type: client.RuleFileExtensionRestriction,
			Parameters: &client.PullRequestRuleParameters{RestrictedFileExtensions: &[]string{"EXE", ".exe", "tar.gz"}}},
		client.RulesetRule{Type: client.RuleCommitAuthorEmailPattern,
			Parameters: &client.PullRequestRuleParameters{Operator: &sw, Pattern: ptr("bot"), Negate: ptr(true), Name: ptr("no bots")}}))
	want(t, "push rules", r, err, 201)
	g, err := alice.GetRepoRulesetWithResponse(ctx, "acme", "widgets", r.JSON201.Id)
	want(t, "read back", g, err, 200)
	rs := g.JSON200.Rules
	if len(rs) != 2 || !slices.Equal(*rs[0].Parameters.RestrictedFileExtensions, []string{".exe", ".tar.gz"}) ||
		*rs[1].Parameters.Pattern != "bot" || !*rs[1].Parameters.Negate || *rs[1].Parameters.Name != "no bots" {
		t.Fatalf("read back as %+v", rs)
	}
}
