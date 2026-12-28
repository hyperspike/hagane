package server_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/actions/jobparser"
	"github.com/hyperspike/hagane/internal/fixture"
)

// 00450: an org's owners set the models its agent tasks may use; an agent
// narrows it; a usage report naming another model ends the task (failed,
// model) and revokes its token. An empty list allows every model.
func TestAgentModels(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	alice, bob, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET org_id = (SELECT id FROM orgs WHERE login = 'acme') WHERE id = $1`,
		fixture.AgentBob); err != nil {
		t.Fatal(err)
	}
	task := func() (int64, *client.ClientWithResponses) {
		t.Helper()
		r, err := bob.CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "agent-bob", Prompt: ptr("go")})
		want(t, "a task", r, err, 201)
		c, err := agent.ClaimRepoAgentTaskWithResponse(ctx, "acme", "widgets", r.JSON201.Number, client.ClaimAgentTask{})
		want(t, "claim", c, err, 200)
		return r.JSON201.Number, h.as(c.JSON200.Token)
	}
	report := func(tok *client.ClientWithResponses, n int64, model string) client.AgentTask {
		t.Helper()
		u, err := tok.ReportRepoAgentTaskUsageWithResponse(ctx, "acme", "widgets", n, client.AgentTaskUsageReport{Model: model, Cost: ptr(int64(10))})
		want(t, "usage of "+model, u, err, 200)
		return *u.JSON200
	}

	// None at first: every model, and nothing changes.
	g, err := alice.GetAgentModelsWithResponse(ctx, "acme")
	want(t, "the org's models", g, err, 200)
	if len(g.JSON200.Models) != 0 || g.JSON200.UpdatedAt != nil {
		t.Fatalf("at first: %s", g.Body)
	}
	n, tok := task()
	if x := report(tok, n, "mystery-model"); x.State != "running" {
		t.Fatalf("with no list: %s", x.State)
	}
	if _, err := bob.CancelRepoAgentTaskWithResponse(ctx, "acme", "widgets", n); err != nil {
		t.Fatal(err)
	}

	// Only owners set it, and only well-formed entries.
	if r, _ := bob.SetAgentModelsWithResponse(ctx, "acme", client.SetAgentModels{Models: []string{"anthropic/claude-*"}}); r.StatusCode() != 403 {
		t.Fatalf("bob sets the list: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := bob.GetAgentModelsWithResponse(ctx, "acme"); r.StatusCode() != 403 {
		t.Fatalf("bob reads the list: %d", r.StatusCode())
	}
	for _, bad := range []string{"claude-*", "mystery/gpt-4", "anthropic/claude sonnet"} {
		r, err := alice.SetAgentModelsWithResponse(ctx, "acme", client.SetAgentModels{Models: []string{bad}})
		want(t, bad, r, err, 400)
	}
	s, err := alice.SetAgentModelsWithResponse(ctx, "acme", client.SetAgentModels{Models: []string{" Anthropic/claude-* ", "aws/claude-sonnet-4-5*"}})
	want(t, "set the list", s, err, 200)
	if !slices.Equal(s.JSON200.Models, []string{"anthropic/claude-*", "bedrock/claude-sonnet-4-5*"}) || s.JSON200.UpdatedAt == nil {
		t.Fatalf("the list as set: %s", s.Body)
	}

	// An agent's list narrows it, and may not widen it.
	up, err := alice.UpdateAgentWithResponse(ctx, "acme", "agent-bob", client.UpdateAgent{Models: &[]string{"anthropic/*"}})
	want(t, "wider than the org's", up, err, 400)
	if !strings.Contains(string(up.Body), "anthropic/*") {
		t.Fatalf("the refusal names the entry: %s", up.Body)
	}
	up, err = alice.UpdateAgentWithResponse(ctx, "acme", "agent-bob", client.UpdateAgent{Models: &[]string{"anthropic/claude-sonnet-*", "bedrock/claude-sonnet-4-5*"}})
	want(t, "narrow it", up, err, 200)
	if up.JSON200.Models == nil || !slices.Equal(*up.JSON200.Models, []string{"anthropic/claude-sonnet-*", "bedrock/claude-sonnet-4-5*"}) {
		t.Fatalf("the agent's list: %v", up.JSON200.Models)
	}

	// Reports within it go on, in the providers' own spellings too.
	n, tok = task()
	for _, m := range []string{"anthropic/claude-sonnet-4-5", "us.anthropic.claude-sonnet-4-5-20250929-v1:0", "Anthropic/Claude-Sonnet-4"} {
		if x := report(tok, n, m); x.State != "running" {
			t.Fatalf("%s: %s", m, x.State)
		}
	}
	// One the org allows but the agent's list doesn't: the task ends.
	x := report(tok, n, "anthropic/claude-opus-4-1")
	if x.State != "failed" || x.Reason == nil || *x.Reason != "model" {
		t.Fatalf("outside the agent's list: %s %v", x.State, x.Reason)
	}
	if x.Cost == nil || *x.Cost != 40 {
		t.Fatalf("the refused report still counts: %v", x.Cost)
	}
	if u, _ := tok.ReportRepoAgentTaskUsageWithResponse(ctx, "acme", "widgets", n, client.AgentTaskUsageReport{Model: "anthropic/claude-sonnet-4-5"}); u.StatusCode() != 401 {
		t.Fatalf("the ended task's token: %d", u.StatusCode())
	}
	var audited int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event = 'agenttask.model'
		AND detail->>'normalised' = 'anthropic/claude-opus-4-1' AND detail->>'outcome' = 'ended'`).Scan(&audited); err != nil || audited != 1 {
		t.Fatalf("the refusal audited %d times: %v", audited, err)
	}

	// The org's list shrinks: the agent's entries outside it stop counting.
	s, err = alice.SetAgentModelsWithResponse(ctx, "acme", client.SetAgentModels{Models: []string{"bedrock/*"}})
	want(t, "only Bedrock", s, err, 200)
	n, tok = task()
	if x := report(tok, n, "bedrock/claude-sonnet-4-5-20250929"); x.State != "running" {
		t.Fatalf("Bedrock's, in both: %s", x.State)
	}
	if x := report(tok, n, "anthropic/claude-sonnet-4-5"); x.State != "failed" {
		t.Fatalf("the agent's anthropic entry, now outside the org's: %s", x.State)
	}

	// Both emptied: every model again.
	up, err = alice.UpdateAgentWithResponse(ctx, "acme", "agent-bob", client.UpdateAgent{Models: &[]string{}})
	want(t, "clear the agent's", up, err, 200)
	s, err = alice.SetAgentModelsWithResponse(ctx, "acme", client.SetAgentModels{Models: []string{}})
	want(t, "clear the org's", s, err, 200)
	if len(s.JSON200.Models) != 0 || (up.JSON200.Models != nil && len(*up.JSON200.Models) != 0) {
		t.Fatalf("cleared: %s %v", s.Body, up.JSON200.Models)
	}
	n, tok = task()
	if x := report(tok, n, "m"); x.State != "running" {
		t.Fatalf("with no list again: %s", x.State)
	}
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event = 'agenttask.models.updated'`).Scan(&audited); err != nil || audited != 3 {
		t.Fatalf("setting the list audited %d times: %v", audited, err)
	}
}

const agentTaskModelsWorkflow = `name: Agent
on: agent_task
env: {HAGANE_ALLOWED_MODELS: "*/*", OTHER: kept}
jobs:
  work:
    runs-on: linux
    permissions: {contents: write, id-token: write}
    steps: [{run: echo}]
`

// 00450: an agent task's job is told its allowlist, in its env and in the
// OIDC token Hagane issues it, whose subject doesn't change.
func TestAgentModelsInTheJob(t *testing.T) {
	t.Parallel()
	r := newActionsRig(t)
	h, git := r.h, r.h.srv.Git
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	for id, gid := range map[string]int{fixture.Bob: 42, fixture.AgentBob: 43} {
		if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = $1 WHERE id = $2`, gid, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET org_id = (SELECT id FROM orgs WHERE login = 'acme') WHERE id = $1`,
		fixture.AgentBob); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"bob": 42, "agent-bob": 43}
	r.drain(t)
	policyRepo(t, r, "policies:\n  - repositories: [widgets]\n    agent_oidc: true\n    agent_token_permissions: {contents: write}\n")
	git.PushAs(fixture.RepoWidgets, "main", "agent", map[string]string{".github/workflows/agent.yml": agentTaskModelsWorkflow}, 42)
	r.drain(t)
	ag := r.runner(t, "widgets", client.RunnerAgent)

	s, err := alice.SetAgentModelsWithResponse(ctx, "acme", client.SetAgentModels{Models: []string{"anthropic/claude-sonnet-4-5*", "openai/gpt-4.1"}})
	want(t, "set the list", s, err, 200)
	cr, err := bob.CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "agent-bob", Prompt: ptr("go")})
	want(t, "a task", cr, err, 201)
	r.drain(t)
	job := ag.next(t, "agent_task")
	if job == nil {
		t.Fatal("no agent task job")
	}

	// The environment: Hagane's value over the workflow's own.
	swf, err := jobparser.ReadSingle(job.WorkflowPayload)
	if err != nil {
		t.Fatal(err)
	}
	if swf.Env["HAGANE_ALLOWED_MODELS"] != "anthropic/claude-sonnet-4-5*,openai/gpt-4.1" || swf.Env["OTHER"] != "kept" {
		t.Fatalf("the job's env: %v", swf.Env)
	}
	if _, id := swf.Job(); id == nil || len(id.Steps) != 1 {
		t.Fatalf("the job itself: %s", job.WorkflowPayload)
	}

	// The OIDC token.
	u := job.Context.Fields["actions_id_token_request_url"].GetStringValue()
	if u == "" {
		t.Fatal("no OIDC for the task's job")
	}
	req, _ := http.NewRequest("GET", u+"&audience=agentgateway", nil)
	req.Header.Set("Authorization", "Bearer "+job.Secrets["GITHUB_TOKEN"])
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("the token: %v %v", resp, err)
	}
	var tok struct{ Value string }
	_ = json.NewDecoder(resp.Body).Decode(&tok)
	resp.Body.Close()
	parts := strings.Split(tok.Value, ".")
	if len(parts) != 3 {
		t.Fatalf("not a JWT: %q", tok.Value)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var cl struct {
		Sub    string   `json:"sub"`
		Agent  string   `json:"hagane_agent"`
		Task   string   `json:"hagane_task"`
		Models []string `json:"hagane_models"`
		Regex  string   `json:"hagane_model_regex"`
	}
	if err := json.Unmarshal(raw, &cl); err != nil {
		t.Fatal(err)
	}
	if cl.Sub != "repo:acme/widgets:agent:ref:refs/heads/main" || cl.Agent != "agent-bob" || cl.Task != "1" ||
		!slices.Equal(cl.Models, []string{"anthropic/claude-sonnet-4-5*", "openai/gpt-4.1"}) {
		t.Fatalf("the claims: %s", raw)
	}
	re := regexp.MustCompile(cl.Regex)
	for m, ok := range map[string]bool{"claude-sonnet-4-5": true, "us.anthropic.claude-sonnet-4-5-20250929-v1:0": true,
		"claude-sonnet-4-5@20250929": true, "gpt-4.1": true, "claude-opus-4-1": false} {
		if re.MatchString(m) != ok {
			t.Errorf("hagane_model_regex on %s: want %v", m, ok)
		}
	}
	// The discovery document lists the claims.
	dr, err := http.Get(r.url + "/api/actions/.well-known/openid-configuration")
	if err != nil {
		t.Fatal(err)
	}
	var disc struct {
		Claims []string `json:"claims_supported"`
	}
	_ = json.NewDecoder(dr.Body).Decode(&disc)
	dr.Body.Close()
	for _, c := range []string{"hagane_agent", "hagane_task", "hagane_models", "hagane_model_regex"} {
		if !slices.Contains(disc.Claims, c) {
			t.Errorf("discovery lacks %s: %v", c, disc.Claims)
		}
	}
	ag.finish(t, job)
}
