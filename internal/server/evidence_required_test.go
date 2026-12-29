package server_test

import (
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/secrets"
)

// Evidence, A4 (docs/design/evidence.md decision 15): the required_evidence
// ruleset rule, in the merge box and the merge.

func evidenceRule(es ...client.RequiredEvidence) client.RulesetRule {
	return client.RulesetRule{Type: client.RuleRequiredEvidence, Parameters: &client.PullRequestRuleParameters{RequiredEvidence: &es}}
}

func evidenceRuleset(name string, es ...client.RequiredEvidence) client.CreateRuleset {
	return client.CreateRuleset{Name: name, Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}},
		Rules: []client.RulesetRule{evidenceRule(es...)}}
}

// evidenceNeeded is what the evidence blockers of repo's pull request n
// say, as c reads them: each piece's name and reason, by ruleset.
func evidenceNeeded(t *testing.T, c *client.ClientWithResponses, repo string, n int64) (map[string]string, []client.MergeBlocker) {
	t.Helper()
	g, err := c.GetPullWithResponse(ctx, "acme", repo, n)
	want(t, "the pull request", g, err, 200)
	out := map[string]string{}
	var bs []client.MergeBlocker
	if g.JSON200.MergeBlockers == nil {
		return out, nil
	}
	for _, b := range *g.JSON200.MergeBlockers {
		if b.Kind != client.BlockerEvidence {
			continue
		}
		bs = append(bs, b)
		for _, m := range val(b.Evidence) {
			out[b.Ruleset+"/"+m.Name] = string(m.Reason)
		}
	}
	return out, bs
}

func sameNeeds(t *testing.T, what string, got map[string]string, want map[string]string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %v, want %v", what, got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s: %v, want %v", what, got, want)
		}
	}
}

func putPullArtifact(t *testing.T, c *client.ClientWithResponses, repo string, n int64, name string, body client.PutIssueArtifact, status int) {
	t.Helper()
	r, err := c.PutPullArtifactWithResponse(ctx, "acme", repo, n, name, nil, body)
	want(t, "put "+name, r, err, status)
}

// TestRequiredEvidence: the rule's parameters are checked and read back; a
// pull request merges only once each piece's latest version names its head,
// was written by one of its writers (a person, a team, an agent, the
// Actions bot for a job of the repo's own run, never a fork's), and, where
// it must be, is signed. A version waiting for its signature waits, and its
// signing tries the auto-merge again.
func TestRequiredEvidence(t *testing.T) {
	t.Parallel()
	seal := &flakySealer{KeyFile: secrets.RandomKey()}
	h := newSignedHarness(t, seal)
	// The key doesn't open until the agent's review is to be signed: once
	// opened, it is kept for a minute.
	seal.broken.Store(true)
	_, erinTok := addErin(t, h)
	alice, bob, agent, erin := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob), h.as(erinTok)
	tm, err := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "qa"})
	want(t, "team", tm, err, 201)
	sr, err := alice.SetTeamRepositoryWithResponse(ctx, "acme", "qa", "widgets", client.SetTeamRepository{Role: "write"})
	want(t, "qa writes widgets", sr, err, 200)
	am, err := alice.AddTeamMemberWithResponse(ctx, "acme", "qa", "erin", client.SetTeamMember{})
	want(t, "erin on qa", am, err, 204)

	// Checked: writers exist, each name once and one evidence can have,
	// parameters only on its own rule.
	for what, b := range map[string]client.CreateRuleset{
		"nobody": evidenceRuleset("x", client.RequiredEvidence{Name: "Plan", Writers: []client.EvidenceWriter{{Kind: client.EvidenceWriterUser, Name: "nobody"}}}),
		"bob isn't an agent": evidenceRuleset("x", client.RequiredEvidence{Name: "Plan",
			Writers: []client.EvidenceWriter{{Kind: client.EvidenceWriterAgent, Name: "bob"}}}),
		"no team": evidenceRuleset("x", client.RequiredEvidence{Name: "Plan", Writers: []client.EvidenceWriter{{Kind: client.EvidenceWriterTeam, Name: "nope"}}}),
		"twice": evidenceRuleset("x",
			client.RequiredEvidence{Name: "Plan", Writers: []client.EvidenceWriter{{Kind: client.EvidenceWriterUser, Name: "bob"}}},
			client.RequiredEvidence{Name: "PLAN", Writers: []client.EvidenceWriter{{Kind: client.EvidenceWriterUser, Name: "bob"}}}),
		"all digits": evidenceRuleset("x", client.RequiredEvidence{Name: "123", Writers: []client.EvidenceWriter{{Kind: client.EvidenceWriterUser, Name: "bob"}}}),
		"no parameters": {Name: "x", Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"main"}}},
			Rules: []client.RulesetRule{{Type: client.RuleRequiredEvidence}}},
		"on another rule": {Name: "x", Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"main"}}},
			Rules: []client.RulesetRule{{Type: client.RuleLicenceCompliance, Parameters: &client.PullRequestRuleParameters{
				RequiredEvidence: &[]client.RequiredEvidence{{Name: "Plan", Writers: []client.EvidenceWriter{{Kind: client.EvidenceWriterUser, Name: "bob"}}}}}}}},
	} {
		r, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", b)
		want(t, what, r, err, 400)
	}
	signed := true
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", evidenceRuleset("evidence",
		client.RequiredEvidence{Name: "Agent review", Signed: &signed, Writers: []client.EvidenceWriter{{Kind: client.EvidenceWriterAgent, Name: "agent-bob"}}},
		client.RequiredEvidence{Name: "Test plan", Writers: []client.EvidenceWriter{{Kind: client.EvidenceWriterUser, Name: "bob"},
			{Kind: client.EvidenceWriterTeam, Name: "qa"}}}))
	want(t, "the ruleset", rs, err, 201)
	if p := rs.JSON201.Rules[0].Parameters; p == nil || len(val(p.RequiredEvidence)) != 2 || val(p.RequiredEvidence)[0].Name != "Agent review" ||
		!val(val(p.RequiredEvidence)[0].Signed) || len(val(p.RequiredEvidence)[1].Writers) != 2 {
		t.Fatalf("read back: %+v", rs.JSON201.Rules)
	}

	h.srv.Git.Push(fixture.RepoWidgets, "feature/x", "a change", map[string]string{"x.txt": "x\n"})
	if err := h.srv.Pushes(ctx); err != nil {
		t.Fatal(err)
	}
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "x", Head: "feature/x", Base: "main"})
	want(t, "open", cr, err, 201)
	n := cr.JSON201.Number
	need, bs := evidenceNeeded(t, bob, "widgets", n)
	sameNeeds(t, "nothing yet", need, map[string]string{"evidence/Agent review": "missing", "evidence/Test plan": "missing"})
	if len(bs) != 1 || !strings.Contains(bs[0].Message, "Agent review (missing); Test plan (missing)") || bs[0].Evaluate || bs[0].Bypassed {
		t.Fatalf("the blocker: %+v", bs)
	}
	m, err := alice.MergePullWithResponse(ctx, "acme", "widgets", n, nil, client.MergePull{})
	want(t, "merging without it", m, err, 409)

	// Bob's Test plan meets it; alice's newer version doesn't, though bob's
	// older one is still there: the latest is what counts.
	putPullArtifact(t, bob, "widgets", n, "Test plan", client.PutIssueArtifact{Body: ptr("tested")}, 201)
	need, _ = evidenceNeeded(t, bob, "widgets", n)
	sameNeeds(t, "bob's plan", need, map[string]string{"evidence/Agent review": "missing"})
	putPullArtifact(t, alice, "widgets", n, "Test plan", client.PutIssueArtifact{Body: ptr("retested")}, 200)
	need, _ = evidenceNeeded(t, bob, "widgets", n)
	sameNeeds(t, "alice's version", need, map[string]string{"evidence/Agent review": "missing", "evidence/Test plan": "writer"})
	// Erin, through the qa team.
	putPullArtifact(t, erin, "widgets", n, "Test plan", client.PutIssueArtifact{Body: ptr("erin's")}, 200)
	need, _ = evidenceNeeded(t, bob, "widgets", n)
	sameNeeds(t, "erin's version", need, map[string]string{"evidence/Agent review": "missing"})

	// A new head: it is outdated until it's written again.
	h.srv.Git.Push(fixture.RepoWidgets, "feature/x", "more", map[string]string{"y.txt": "y\n"})
	if err := h.srv.Pushes(ctx); err != nil {
		t.Fatal(err)
	}
	need, _ = evidenceNeeded(t, bob, "widgets", n)
	sameNeeds(t, "a new head", need, map[string]string{"evidence/Agent review": "missing", "evidence/Test plan": "outdated"})
	putPullArtifact(t, bob, "widgets", n, "Test plan", client.PutIssueArtifact{Body: ptr("tested again")}, 200)

	// A job's version, as the Actions bot: it counts for a run of the repo's,
	// not a fork's.
	jobs, _ := jobTokens(t, h, "on: push\njobs:\n  diff:\n    runs-on: linux\n    permissions: {contents: read, pull-requests: write}\n    steps: [{run: echo}]\n", 1)
	var bot string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT p.login FROM enterprises e JOIN principals p ON p.id = e.actions_bot WHERE e.id = $1`,
		fixture.EnterpriseAcme).Scan(&bot); err != nil {
		t.Fatal(err)
	}
	ci, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", evidenceRuleset("ci",
		client.RequiredEvidence{Name: "Visual diff", Writers: []client.EvidenceWriter{{Kind: client.EvidenceWriterBot, Name: bot}}}))
	want(t, "the ci ruleset", ci, err, 201)
	putPullArtifact(t, h.as(jobs["diff"]), "widgets", n, "Visual diff", client.PutIssueArtifact{Body: ptr("no change")}, 201)
	need, _ = evidenceNeeded(t, bob, "widgets", n)
	sameNeeds(t, "the job's", need, map[string]string{"evidence/Agent review": "missing"})
	h.super(`UPDATE workflow_runs SET trust = 'fork' WHERE repo_id = $1`, fixture.RepoWidgets)
	need, _ = evidenceNeeded(t, bob, "widgets", n)
	sameNeeds(t, "a fork's job", need, map[string]string{"evidence/Agent review": "missing", "ci/Visual diff": "writer"})
	h.super(`UPDATE workflow_runs SET trust = 'trusted' WHERE repo_id = $1`, fixture.RepoWidgets)

	// The agent's review, which must be signed: its signing fails, so it
	// waits, and so does the auto-merge.
	en, err := alice.EnablePullAutoMergeWithResponse(ctx, "acme", "widgets", n, client.EnableAutoMerge{})
	want(t, "auto-merge", en, err, 200)
	putPullArtifact(t, agent, "widgets", n, "Agent review", client.PutIssueArtifact{Body: ptr("# Findings\n\nNone.\n")}, 201)
	need, bs = evidenceNeeded(t, bob, "widgets", n)
	sameNeeds(t, "waiting for its signature", need, map[string]string{"evidence/Agent review": "pending"})
	if !strings.Contains(bs[0].Message, "Agent review (waiting for its signature)") || val(val(bs[0].Evidence)[0].Number) != 3 ||
		!val(bs[0].Evidence)[0].Signed {
		t.Fatalf("pending: %+v", bs)
	}
	try := func(want int) {
		t.Helper()
		got, err := h.srv.AutoMerges(ctx)
		if err != nil || got != want {
			t.Fatalf("auto-merges: %d merged, %v; want %d", got, err, want)
		}
	}
	try(0)
	if g, err := bob.GetPullWithResponse(ctx, "acme", "widgets", n); err != nil || g.JSON200.AutoMerge == nil ||
		!strings.Contains(val(g.JSON200.AutoMerge.LastError), "waiting for its signature") {
		t.Fatalf("the auto-merge's try: %v %+v", err, g.JSON200.AutoMerge)
	}
	try(0) // backing off: not due
	// Signed: the signing nudges the auto-merge, which merges.
	seal.broken.Store(false)
	h.super(`UPDATE evidence_versions SET sign_next_at = $1 WHERE sign_next_at IS NOT NULL`, fixture.Now.Add(-time.Second))
	if err := h.srv.Server.Attestations(ctx); err != nil {
		t.Fatal(err)
	}
	need, _ = evidenceNeeded(t, bob, "widgets", n)
	sameNeeds(t, "signed", need, map[string]string{})
	try(1)
	g, err := bob.GetPullWithResponse(ctx, "acme", "widgets", n)
	want(t, "merged", g, err, 200)
	if !g.JSON200.Merged {
		t.Fatal("not merged")
	}
}

// TestRequiredEvidenceOutsiders: on a public repo, someone with no standing
// in it (erin, of the enterprise, not of the org) writes evidence, which
// doesn't count however the rule names her, until a team makes her one of
// the org. A signature that doesn't verify doesn't count either. In
// evaluate mode the rule only reports, and bypass actors pass it.
func TestRequiredEvidenceOutsiders(t *testing.T) {
	t.Parallel()
	h := newSignedHarness(t, secrets.RandomKey())
	_, erinTok := addErin(t, h)
	alice, erin := h.as(fixture.TokenAlice), h.as(erinTok)
	signed := true
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "site", evidenceRuleset("evidence",
		client.RequiredEvidence{Name: "Test plan", Signed: &signed, Writers: []client.EvidenceWriter{{Kind: client.EvidenceWriterUser, Name: "erin"}}},
		client.RequiredEvidence{Name: "Notes", Writers: []client.EvidenceWriter{{Kind: client.EvidenceWriterUser, Name: "alice"}}}))
	want(t, "the ruleset", rs, err, 201)
	h.srv.Git.Push(fixture.RepoSite, "feature/x", "a change", map[string]string{"x.txt": "x\n"})
	cr, err := alice.CreatePullWithResponse(ctx, "acme", "site", client.CreatePull{Title: "x", Head: "feature/x", Base: "main"})
	want(t, "open", cr, err, 201)
	n := cr.JSON201.Number

	putPullArtifact(t, erin, "site", n, "Test plan", client.PutIssueArtifact{Body: ptr("from outside"), Sign: &signed}, 201)
	putPullArtifact(t, alice, "site", n, "Notes", client.PutIssueArtifact{Body: ptr("notes")}, 201)
	need, _ := evidenceNeeded(t, alice, "site", n)
	sameNeeds(t, "an outsider's", need, map[string]string{"evidence/Test plan": "writer"})

	tm, err := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "contributors"})
	want(t, "team", tm, err, 201)
	am, err := alice.AddTeamMemberWithResponse(ctx, "acme", "contributors", "erin", client.SetTeamMember{})
	want(t, "erin joins", am, err, 204)
	need, _ = evidenceNeeded(t, alice, "site", n)
	sameNeeds(t, "erin of the org", need, map[string]string{})

	// Unsigned, then signed but not verifying.
	putPullArtifact(t, erin, "site", n, "Test plan", client.PutIssueArtifact{Body: ptr("unsigned")}, 200)
	need, _ = evidenceNeeded(t, alice, "site", n)
	sameNeeds(t, "unsigned", need, map[string]string{"evidence/Test plan": "unsigned"})
	h.super(`UPDATE evidence_versions v SET signature = (SELECT w.signature FROM evidence_versions w WHERE w.artifact_id = v.artifact_id AND w.version = 1)
		FROM evidence e WHERE e.id = v.artifact_id AND e.name = 'Test plan' AND v.version = 2`)
	need, _ = evidenceNeeded(t, alice, "site", n)
	sameNeeds(t, "another version's signature", need, map[string]string{"evidence/Test plan": "unverified"})
	m, err := alice.MergePullWithResponse(ctx, "acme", "site", n, nil, client.MergePull{})
	want(t, "merging without it", m, err, 409)

	// Evaluated: reported, and the merge goes ahead.
	ev := client.RulesetEnforcementEvaluate
	up, err := alice.UpdateRepoRulesetWithResponse(ctx, "acme", "site", rs.JSON201.Id, client.UpdateRuleset{Enforcement: &ev})
	want(t, "evaluate", up, err, 200)
	_, bs := evidenceNeeded(t, alice, "site", n)
	if len(bs) != 1 || !bs[0].Evaluate {
		t.Fatalf("evaluated: %+v", bs)
	}
	m, err = alice.MergePullWithResponse(ctx, "acme", "site", n, nil, client.MergePull{})
	want(t, "merging, evaluated", m, err, 200)
}
