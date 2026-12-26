package server_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

const agentCI = `name: Build
on: push
jobs:
  build:
    runs-on: linux
    permissions: {contents: write, pull-requests: write, id-token: write}
    steps: [{run: echo}]
`

// guard is a ruleset guarding handbook's default branch: a pull_request
// rule with an approval and, if owners, code owner review.
func guard(name string, owners bool, bypass ...client.BypassActor) client.CreateRuleset {
	var by *[]client.BypassActor
	if len(bypass) > 0 {
		by = &bypass
	}
	return client.CreateRuleset{Name: name, BypassActors: by,
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}},
			RepositoryName: &client.PatternCondition{Include: []string{"handbook"}}},
		Rules: []client.RulesetRule{{Type: client.PullRequest, Parameters: &client.PullRequestRuleParameters{
			RequiredApprovingReviewCount: ptr(1), RequireCodeOwnerReview: ptr(owners)}}}}
}

// policyRepo makes acme/handbook acme's Actions policy repo, guarded (an
// enterprise ruleset with no bypass actors; CODEOWNERS owning the policy
// file), with policy as its policy file.
func policyRepo(t *testing.T, r *actionsRig, policy string) {
	t.Helper()
	alice := r.h.as(fixture.TokenAlice)
	rs, err := alice.CreateEnterpriseRulesetWithResponse(ctx, "acme", guard("reviewed", true))
	want(t, "guard the policy repo", rs, err, 201)
	r.h.srv.Git.Push(fixture.RepoHandbook, "main", "policy", map[string]string{
		".github/CODEOWNERS": "/.hagane/ @alice\n", ".hagane/actions-policy.yml": policy})
	r.drain(t)
	sp, err := alice.SetOrgActionsPolicyWithResponse(ctx, "acme", client.SetActionsPolicy{Repository: "handbook"})
	want(t, "set the policy repo", sp, err, 200)
	if !sp.JSON200.Active {
		t.Fatalf("the policy file doesn't count: %v", sp.JSON200.Problem)
	}
}

// TestActionsWorkflowPolicy (S4 A8): a workflow_policy ruleset holds an
// agent's runs that touch its paths for approval; the org's policy file
// grants agent runs write permissions and OIDC tokens (with an agent
// subject).
func TestActionsWorkflowPolicy(t *testing.T) {
	t.Parallel()
	r := newActionsRig(t)
	h, git := r.h, r.h.srv.Git
	alice := h.as(fixture.TokenAlice)
	for id, gid := range map[string]int{fixture.Bob: 42, fixture.AgentBob: 43} {
		if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = $1 WHERE id = $2`, gid, id); err != nil {
			t.Fatal(err)
		}
	}
	git.UserIDs = map[string]int64{"bob": 42, "agent-bob": 43}
	r.drain(t)
	git.PushAs(fixture.RepoWidgets, "main", "CI", map[string]string{".github/workflows/build.yml": agentCI}, 42)
	r.drain(t)
	ag := r.runner(t, "widgets", client.RunnerAgent)
	ctxOf := func(task *runnerv1.Task, k string) string { return task.Context.Fields[k].GetStringValue() }
	lastRun := func() client.WorkflowRun {
		t.Helper()
		runs, err := alice.ListWorkflowRunsWithResponse(ctx, "acme", "widgets", nil)
		want(t, "runs", runs, err, 200)
		return runs.JSON200.Items[0]
	}

	// No policy: an agent run reads, with no OIDC.
	git.PushAs(fixture.RepoWidgets, "agent/a", "a", map[string]string{"a": "1"}, 43)
	r.drain(t)
	task := ag.fetch(t)
	if task == nil || ctxOf(task, "actions_id_token_request_url") != "" ||
		slices.ContainsFunc(r.taskPerms(t, task), func(p string) bool { return !strings.HasSuffix(p, ".read") }) {
		t.Fatalf("an agent's task without a policy: %v %v", task, r.taskPerms(t, task))
	}
	ag.finish(t, task)

	// Refused policies.
	cond := client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~ALL"}}}
	policy := func(p client.PullRequestRuleParameters) []client.RulesetRule {
		return []client.RulesetRule{{Type: client.RuleWorkflowPolicy, Parameters: &p}}
	}
	paths := client.AgentApprovalPaths
	for what, p := range map[string]client.PullRequestRuleParameters{
		"paths without paths":      {AgentApproval: &paths},
		"paths without paths mode": {AgentApprovalPaths: &[]string{"infra/**"}},
		"another rule's parameter": {AgentApproval: &paths, AgentApprovalPaths: &[]string{"x"}, RequiredApprovingReviewCount: ptr(1)},
	} {
		rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "p", Conditions: cond, Rules: policy(p)})
		want(t, what, rs, err, 400)
	}
	// The ruleset tightens (paths); the policy file loosens.
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "agents", Conditions: cond,
		Rules: policy(client.PullRequestRuleParameters{AgentApproval: &paths, AgentApprovalPaths: &[]string{"infra/**"}})})
	want(t, "the policy", rs, err, 201)
	got := rs.JSON201.Rules[0].Parameters
	if got == nil || got.AgentApproval == nil || *got.AgentApproval != paths {
		t.Fatalf("the policy as stored: %+v", got)
	}
	policyRepo(t, r, "policies:\n  - repositories: [widgets]\n    agent_oidc: true\n    agent_token_permissions: {contents: write}\n")

	// A new branch: its change isn't known, so it waits.
	git.PushAs(fixture.RepoWidgets, "agent/b", "b", map[string]string{"b": "1"}, 43)
	r.drain(t)
	if w := lastRun(); w.Status != client.RunWaiting || w.Trust != client.TrustAgent {
		t.Fatalf("a new branch's agent run: %s %s", w.Status, w.Trust)
	}
	dn, err := alice.DenyWorkflowRunWithResponse(ctx, "acme", "widgets", lastRun().Number)
	want(t, "deny", dn, err, 200)

	// Outside the paths: it runs, writing as granted, with an OIDC token
	// whose subject says it's an agent's.
	git.PushAs(fixture.RepoWidgets, "agent/b", "src", map[string]string{"src/x.go": "package x"}, 43)
	r.drain(t)
	if w := lastRun(); w.Status != client.RunQueued {
		t.Fatalf("an agent run outside the paths: %s", w.Status)
	}
	task = ag.fetch(t)
	if task == nil {
		t.Fatal("no task")
	}
	perms := r.taskPerms(t, task)
	if !slices.Contains(perms, "repo.branches.write") || slices.Contains(perms, "repo.pulls.create") {
		t.Errorf("granted contents only: %v", perms)
	}
	u := ctxOf(task, "actions_id_token_request_url")
	if u == "" {
		t.Fatal("no OIDC for a granted agent run")
	}
	req, _ := http.NewRequest("GET", u+"&audience=sts.amazonaws.com", nil)
	req.Header.Set("Authorization", "Bearer "+task.Secrets["GITHUB_TOKEN"])
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("the token: %v %v", resp, err)
	}
	var tok struct{ Value string }
	_ = json.NewDecoder(resp.Body).Decode(&tok)
	resp.Body.Close()
	parts := strings.Split(tok.Value, ".")
	claims, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var cl map[string]any
	_ = json.Unmarshal(claims, &cl)
	if cl["sub"] != "repo:acme/widgets:agent:ref:refs/heads/agent/b" {
		t.Errorf("an agent token's subject: %v", cl["sub"])
	}
	ag.finish(t, task)

	// Inside them: it waits; it's approved once, never always.
	git.PushAs(fixture.RepoWidgets, "agent/b", "infra", map[string]string{"infra/main.tf": "x"}, 43)
	r.drain(t)
	w := lastRun()
	if w.Status != client.RunWaiting {
		t.Fatalf("an agent run touching infra: %s", w.Status)
	}
	if task := ag.fetch(t); task != nil {
		t.Fatal("a waiting agent run's job was handed out")
	}
	ap, err := alice.ApproveWorkflowRunWithResponse(ctx, "acme", "widgets", w.Number, client.ApproveWorkflowRun{Always: ptr(true)})
	want(t, "approve an agent always", ap, err, 409)
	ap, err = alice.ApproveWorkflowRunWithResponse(ctx, "acme", "widgets", w.Number, client.ApproveWorkflowRun{})
	want(t, "approve once", ap, err, 200)
	if task = ag.fetch(t); task == nil {
		t.Fatal("no task once approved")
	}
	ag.finish(t, task)

	// The database holds an agent run to its grants.
	var granted, held int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FILTER (WHERE agent_oidc AND agent_grants = '{repo.branches.write}'),
		count(*) FILTER (WHERE policy_approval) FROM workflow_runs WHERE trust = 'agent'`).Scan(&granted, &held); err != nil ||
		granted != 3 || held != 2 {
		t.Fatalf("agent runs with the policy: %d granted, %d held, %v", granted, held, err)
	}
}

// TestActionsForkFirstTime (S4 A8): under fork_approval first_time, only a
// fork poster with no merged pull request waits for approval.
func TestActionsForkFirstTime(t *testing.T) {
	t.Parallel()
	r := newActionsRig(t)
	h, git := r.h, r.h.srv.Git
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	S := fixture.RepoSite
	sql := func(q string, args ...any) {
		t.Helper()
		if _, err := h.srv.DB.Super.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	sql(`UPDATE principals SET gitdb_id = 44 WHERE id = $1`, fixture.Dave)
	git.UserIDs = map[string]int64{"dave": 44}
	r.drain(t)
	git.Push(S, "main", "CI", map[string]string{".github/workflows/ci.yml": forkCI})
	r.drain(t)
	policyRepo(t, r, "policies:\n  - repositories: [site]\n    refs: [~DEFAULT_BRANCH]\n    fork_approval: first_time\n")

	sql(`INSERT INTO orgs (id, enterprise_id, login, name, gitdb_org)
		VALUES ('88888888-8888-4888-8888-888888888888', $1, 'daves', 'Dave''s', 'daves')`, fixture.EnterpriseAcme)
	sql(`INSERT INTO org_members (org_id, principal_id, role_id)
		SELECT '88888888-8888-4888-8888-888888888888', $1, r.id FROM roles r WHERE r.enterprise_id IS NULL AND r.level = 'org' AND r.name = 'owner'`,
		fixture.Dave)
	fk, err := dave.CreateForkWithResponse(ctx, "acme", "site", nil, client.CreateFork{Organization: ptr("daves")})
	want(t, "dave forks", fk, err, 202)
	F := fk.JSON202.Id.String()
	propose := func(branch string) client.WorkflowRun {
		t.Helper()
		br, err := dave.CreateBranchWithResponse(ctx, "daves", "site", client.CreateBranch{Name: branch, From: "main"})
		want(t, "a branch", br, err, 201)
		git.PushAs(F, branch, branch, map[string]string{branch + ".txt": "x"}, 44)
		r.drain(t)
		cr, err := dave.CreatePullWithResponse(ctx, "acme", "site", client.CreatePull{Title: branch, Head: branch, Base: "main",
			HeadRepo: ptr("daves/site")})
		want(t, "dave's pull request", cr, err, 201)
		r.drain(t)
		runs, err := alice.ListWorkflowRunsWithResponse(ctx, "acme", "site", &client.ListWorkflowRunsParams{Event: ptr("pull_request")})
		want(t, "runs", runs, err, 200)
		return runs.JSON200.Items[0]
	}
	if w := propose("one"); w.Status != client.RunWaiting || w.Trust != client.TrustUntrusted {
		t.Fatalf("a first-time poster's run: %s %s", w.Status, w.Trust)
	}
	// Once one of dave's pull requests has merged, their next runs as a
	// trusted fork's.
	sql(`UPDATE pulls SET merged_at = now(), merge_commit_sha = repeat('a', 40) WHERE issue_id =
		(SELECT id FROM issues WHERE repo_id = $1 AND number = 1)`, S)
	if w := propose("two"); w.Status != client.RunQueued || w.Trust != client.TrustFork {
		t.Fatalf("a returning poster's run: %s %s", w.Status, w.Trust)
	}
}

// TestActionsPolicyRepo (S4 A8): the org's policy file loosens only while
// an enterprise ruleset no one bypasses guards its repo, and only an org's
// ruleset writers name the repo.
func TestActionsPolicyRepo(t *testing.T) {
	t.Parallel()
	r := newActionsRig(t)
	h, git := r.h, r.h.srv.Git
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	state := func(what, problem string) {
		t.Helper()
		g, err := alice.GetOrgActionsPolicyWithResponse(ctx, "acme")
		want(t, what, g, err, 200)
		if g.JSON200.Active || g.JSON200.Problem == nil || !strings.Contains(*g.JSON200.Problem, problem) {
			t.Fatalf("%s: active %v, %v", what, g.JSON200.Active, g.JSON200.Problem)
		}
	}
	state("no policy repo", "no policy repo")
	sp, err := bob.SetOrgActionsPolicyWithResponse(ctx, "acme", client.SetActionsPolicy{Repository: "widgets"})
	if err != nil || sp.StatusCode() != 403 && sp.StatusCode() != 404 {
		t.Fatalf("bob sets the policy repo: %v %v", sp.StatusCode(), err)
	}
	sp, err = alice.SetOrgActionsPolicyWithResponse(ctx, "acme", client.SetActionsPolicy{Repository: "nope"})
	want(t, "a repo that isn't there", sp, err, 400)

	good := "policies:\n  - agent_oidc: true\n"
	git.Push(fixture.RepoHandbook, "main", "policy", map[string]string{".hagane/actions-policy.yml": good})
	r.drain(t)
	sp, err = alice.SetOrgActionsPolicyWithResponse(ctx, "acme", client.SetActionsPolicy{Repository: "handbook"})
	want(t, "an unprotected policy repo", sp, err, 200)
	state("unguarded", "isn't guarded")
	// What an org owner can set up isn't a guard: a repo's ruleset or an
	// org's. Nor is an enterprise ruleset someone bypasses, or one without
	// code owner review.
	repoGuard := guard("repo's", true)
	repoGuard.Conditions.RepositoryName = nil
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "handbook", repoGuard)
	want(t, "a repo's guard", rs, err, 201)
	state("a repo's ruleset", "isn't guarded")
	og, err := alice.CreateOrgRulesetWithResponse(ctx, "acme", guard("org's", true))
	want(t, "an org's guard", og, err, 201)
	state("an org's ruleset", "isn't guarded")
	eg, err := alice.CreateEnterpriseRulesetWithResponse(ctx, "acme", guard("bypassed", true,
		client.BypassActor{Kind: "role", Name: "admin"}))
	want(t, "a bypassed guard", eg, err, 201)
	state("bypass actors", "isn't guarded")
	eg, err = alice.CreateEnterpriseRulesetWithResponse(ctx, "acme", guard("approvals", false))
	want(t, "approvals only", eg, err, 201)
	state("no code owner review", "isn't guarded")
	eg, err = alice.CreateEnterpriseRulesetWithResponse(ctx, "acme", guard("owners", true))
	want(t, "the guard", eg, err, 201)
	state("no CODEOWNERS", "CODEOWNERS names no owner")
	git.Push(fixture.RepoHandbook, "main", "owners", map[string]string{".github/CODEOWNERS": "*.md @alice\n"})
	r.drain(t)
	state("CODEOWNERS not owning the file", "CODEOWNERS names no owner")
	git.Push(fixture.RepoHandbook, "main", "owners", map[string]string{".github/CODEOWNERS": "/.hagane/ @alice\n",
		".hagane/actions-policy.yml": "policies:\n  - agent_oidc: true\n    fork_approval: sometimes\n"})
	r.drain(t)
	state("a bad file", "fork_approval")
	git.Push(fixture.RepoHandbook, "main", "fixed", map[string]string{".hagane/actions-policy.yml": good})
	r.drain(t)
	g, err := alice.GetOrgActionsPolicyWithResponse(ctx, "acme")
	want(t, "fixed", g, err, 200)
	if !g.JSON200.Active || g.JSON200.Policies == nil || *g.JSON200.Policies != 1 || *g.JSON200.Repository != "handbook" {
		t.Fatalf("the protected policy repo: %+v", g.JSON200)
	}
	if !slices.ContainsFunc(h.srv.Audit(t), func(a server.AuditRecord) bool { return a.Event == "actions.policy.set" }) {
		t.Fatal("setting the policy repo wasn't audited")
	}
	// None again.
	sp, err = alice.SetOrgActionsPolicyWithResponse(ctx, "acme", client.SetActionsPolicy{})
	want(t, "none", sp, err, 200)
	state("none", "no policy repo")
}

// TestActionsTierApproval (S5, G6): under agent_approval tier, an agent's
// pull request runs CI at once when its review tier is low, and waits for
// approval when a review_tier rule's paths make it high.
func TestActionsTierApproval(t *testing.T) {
	t.Parallel()
	r := newActionsRig(t)
	h, git := r.h, r.h.srv.Git
	alice, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenAgentBob)
	for id, gid := range map[string]int{fixture.Bob: 42, fixture.AgentBob: 43} {
		if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = $1 WHERE id = $2`, gid, id); err != nil {
			t.Fatal(err)
		}
	}
	git.UserIDs = map[string]int64{"bob": 42, "agent-bob": 43}
	r.drain(t)
	git.PushAs(fixture.RepoWidgets, "main", "CI", map[string]string{".github/workflows/build.yml": strings.Replace(agentCI, "on: push", "on: pull_request", 1)}, 42)
	r.drain(t)
	tier := client.AgentApprovalTier
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "tiers",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}},
		Rules: []client.RulesetRule{
			{Type: client.RuleWorkflowPolicy, Parameters: &client.PullRequestRuleParameters{AgentApproval: &tier}},
			{Type: client.RuleReviewTier, Parameters: &client.PullRequestRuleParameters{
				TierPaths: &[]client.TierPaths{{Tier: client.TierPathsHigh, Paths: []string{"infra/**"}}}}}}})
	want(t, "the ruleset", rs, err, 201)
	run := func(branch, file string) client.WorkflowRunStatus {
		t.Helper()
		br, err := agent.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: branch, From: "main"})
		want(t, "branch "+branch, br, err, 201)
		git.PushAs(fixture.RepoWidgets, branch, branch, map[string]string{file: "x"}, 43)
		r.drain(t)
		cr, err := agent.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: branch, Head: branch, Base: "main"})
		want(t, "open "+branch, cr, err, 201)
		r.drain(t)
		runs, err := alice.ListWorkflowRunsWithResponse(ctx, "acme", "widgets", nil)
		want(t, "runs", runs, err, 200)
		w := runs.JSON200.Items[0]
		if w.Event != "pull_request" || w.Trust != client.TrustAgent {
			t.Fatalf("%s's run: %s %s", branch, w.Event, w.Trust)
		}
		return w.Status
	}
	if s := run("agent/low", "src/x.go"); s != client.RunQueued {
		t.Fatalf("a low-tier agent pull request's run: %s", s)
	}
	if s := run("agent/high", "infra/main.tf"); s != client.RunWaiting {
		t.Fatalf("a high-tier agent pull request's run: %s", s)
	}
}
