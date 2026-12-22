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
)

const agentCI = `name: Build
on: push
jobs:
  build:
    runs-on: linux
    permissions: {contents: write, pull-requests: write, id-token: write}
    steps: [{run: echo}]
`

// TestActionsWorkflowPolicy (S4 A8): a workflow_policy ruleset holds an
// agent's runs that touch its paths for approval, and grants agent runs
// write permissions and OIDC tokens (with an agent subject).
func TestActionsWorkflowPolicy(t *testing.T) {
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
		"an unknown permission": {AgentTokenPermissions: &map[string]client.PullRequestRuleParametersAgentTokenPermissions{
			"packages": client.AgentPermissionWrite}},
		"another rule's parameter": {AgentOidc: ptr(true), RequiredApprovingReviewCount: ptr(1)},
	} {
		rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "p", Conditions: cond, Rules: policy(p)})
		want(t, what, rs, err, 400)
	}
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "agents", Conditions: cond,
		Rules: policy(client.PullRequestRuleParameters{AgentApproval: &paths, AgentApprovalPaths: &[]string{"infra/**"}, AgentOidc: ptr(true),
			AgentTokenPermissions: &map[string]client.PullRequestRuleParametersAgentTokenPermissions{
				"contents": client.AgentPermissionWrite}})})
	want(t, "the policy", rs, err, 201)
	got := rs.JSON201.Rules[0].Parameters
	if got == nil || got.AgentApproval == nil || *got.AgentApproval != paths || got.ForkApproval == nil ||
		*got.ForkApproval != client.ForkApprovalAllUntrusted || (*got.AgentTokenPermissions)["contents"] != "write" {
		t.Fatalf("the policy as stored: %+v", got)
	}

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
	first := client.ForkApprovalFirstTime
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "site", client.CreateRuleset{Name: "forks",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}},
		Rules:      []client.RulesetRule{{Type: client.RuleWorkflowPolicy, Parameters: &client.PullRequestRuleParameters{ForkApproval: &first}}}})
	want(t, "the policy", rs, err, 201)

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
	// Once one of dave's pull requests has merged, his next runs as a
	// trusted fork's.
	sql(`UPDATE pulls SET merged_at = now(), merge_commit_sha = repeat('a', 40) WHERE issue_id =
		(SELECT id FROM issues WHERE repo_id = $1 AND number = 1)`, S)
	if w := propose("two"); w.Status != client.RunQueued || w.Trust != client.TrustFork {
		t.Fatalf("a returning poster's run: %s %s", w.Status, w.Trust)
	}
}
