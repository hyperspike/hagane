package server_test

import (
	"maps"
	"slices"
	"testing"

	"connectrpc.com/connect"

	"github.com/hyperspike/hagane/client"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/fixture"
)

// The secrets every task gets: its job token, under three names.
var tokenNames = []string{"FORGEJO_TOKEN", "GITEA_TOKEN", "GITHUB_TOKEN"}

// givenSecrets are task's secrets' names, its job token's and the agent
// task's token's left out.
func givenSecrets(task *runnerv1.Task) []string {
	var out []string
	for _, n := range slices.Sorted(maps.Keys(task.Secrets)) {
		if !slices.Contains(tokenNames, n) && n != "HAGANE_AGENT_TOKEN" {
			out = append(out, n)
		}
	}
	return out
}

const agentBuild = `name: Build
on: push
jobs:
  build:
    runs-on: linux
    steps: [{run: echo}]
`

const agentDeploy = `name: Deploy
on: push
jobs:
  deploy:
    runs-on: linux
    environment: review
    steps: [{run: echo}]
`

// TestAgentSecrets (docs/design/agent-secrets.md): an agent run gets no
// secrets or variables unless the org's policy file grants them; then
// exactly those, for the agents, workflows and environments named, with an
// environment's protection still holding; a trusted run's are unchanged.
func TestAgentSecrets(t *testing.T) {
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
	for n, v := range map[string]string{"ANTHROPIC_API_KEY": "fake-anthropic-key", "DEPLOY_KEY": "fake-deploy-key", "OTHER": "fake-other"} {
		ps, err := alice.PutRepoSecretWithResponse(ctx, "acme", "widgets", n, client.PutActionsSecret{Value: v})
		want(t, "a secret", ps, err, 201)
	}
	orgSecret, err := alice.PutOrgSecretWithResponse(ctx, "acme", "ORG_KEY", client.PutActionsSecret{Value: "fake-org-key"})
	want(t, "an org secret", orgSecret, err, 201)
	for n, v := range map[string]string{"REGION": "eu", "TEAM": "core"} {
		pv, err := alice.PutRepoVariableWithResponse(ctx, "acme", "widgets", n, client.PutActionsVariable{Value: v})
		want(t, "a variable", pv, err, 201)
	}
	// review: alice approves its deployments.
	pe, err := alice.PutRepoEnvironmentWithResponse(ctx, "acme", "widgets", "review", client.PutEnvironment{
		Reviewers: &[]client.EnvironmentReviewer{{Kind: client.EnvironmentReviewerUser, Name: "alice"}}})
	want(t, "the review environment", pe, err, 201)
	es, err := alice.PutRepoEnvironmentSecretWithResponse(ctx, "acme", "widgets", "review", "ENV_KEY", client.PutActionsSecret{Value: "fake-env-key"})
	want(t, "an environment secret", es, err, 201)
	git.PushAs(fixture.RepoWidgets, "main", "CI", map[string]string{".github/workflows/build.yml": agentBuild,
		".github/workflows/deploy.yml": agentDeploy}, 42)
	r.drain(t)
	ag := r.runner(t, "widgets", client.RunnerAgent)
	std := r.runner(t, "widgets", client.RunnerStandard)
	// Bob's push ran both, trusted: build's job takes every secret.
	for {
		task := std.fetch(t)
		if task == nil {
			break
		}
		if jobOf(task) == "build" && !slices.Equal(givenSecrets(task), []string{"ANTHROPIC_API_KEY", "DEPLOY_KEY", "ORG_KEY", "OTHER"}) {
			t.Fatalf("a trusted run's secrets: %v", givenSecrets(task))
		}
		std.finish(t, task)
	}
	// approve approves the newest run's review deployment.
	approve := func() {
		t.Helper()
		runs, err := alice.ListWorkflowRunsWithResponse(ctx, "acme", "widgets", &client.ListWorkflowRunsParams{Workflow: ptr(".github/workflows/deploy.yml")})
		want(t, "runs", runs, err, 200)
		jobs, err := alice.ListRunJobsWithResponse(ctx, "acme", "widgets", runs.JSON200.Items[0].Number)
		want(t, "jobs", jobs, err, 200)
		rv, err := alice.ReviewRepoDeploymentWithResponse(ctx, "acme", "widgets", *jobs.JSON200.Items[0].DeploymentId,
			client.ReviewDeployment{State: client.ReviewApprove})
		want(t, "approve", rv, err, 200)
	}
	// agentTasks pushes as the agent and hands out its runs' jobs, by job:
	// the review deployment's only once approved.
	agentTasks := func(branch string) map[string]*runnerv1.Task {
		t.Helper()
		git.PushAs(fixture.RepoWidgets, branch, branch, map[string]string{branch: "1"}, 43)
		r.drain(t)
		out := map[string]*runnerv1.Task{}
		for task := ag.fetch(t); task != nil; task = ag.fetch(t) {
			out[jobOf(task)] = task
			ag.finish(t, task)
		}
		if _, ok := out["deploy"]; ok {
			t.Fatal("an agent's deployment ran unapproved")
		}
		approve()
		if task := ag.fetch(t); task != nil {
			out[jobOf(task)] = task
			ag.finish(t, task)
		}
		if len(out) != 2 {
			t.Fatalf("the agent's jobs: %v", slices.Sorted(maps.Keys(out)))
		}
		return out
	}

	// No policy file: nothing, secrets or variables.
	for job, task := range agentTasks("agent/a") {
		if len(givenSecrets(task)) != 0 || len(task.Vars) != 0 {
			t.Fatalf("%s without a grant: %v %v", job, givenSecrets(task), task.Vars)
		}
	}

	policyRepo(t, r, `policies:
  - repositories: [widgets]
    agent_secrets:
      - name: ANTHROPIC_API_KEY
        agents: [agent-bob]
        workflows: [.github/workflows/build.yml]
      - name: ORG_KEY
        agents: [someone-else]
      - name: DEPLOY_KEY
        workflows: [.github/workflows/other.yml]
      - name: ENV_KEY
        environments: [review]
      - name: OTHER
        environments: [production]
    agent_variables:
      - name: REGION
`)
	g, err := alice.GetOrgActionsPolicyWithResponse(ctx, "acme")
	want(t, "the policy", g, err, 200)
	if gs := deref(g.JSON200.AgentInputs); len(gs) != 6 || gs[0].Name != "ANTHROPIC_API_KEY" ||
		!slices.Equal(gs[0].Agents, []string{"agent-bob"}) || gs[5].Kind != client.AgentInputVariable {
		t.Fatalf("the policy's grants: %s", g.Body)
	}

	tasks := agentTasks("agent/b")
	// build: its granted secret, for its agent and workflow; not the
	// org's (another agent's), DEPLOY_KEY (another workflow's), ENV_KEY
	// (no environment) or OTHER (never granted here).
	if b := tasks["build"]; !slices.Equal(givenSecrets(b), []string{"ANTHROPIC_API_KEY"}) || b.Secrets["ANTHROPIC_API_KEY"] != "fake-anthropic-key" ||
		len(b.Vars) != 1 || b.Vars["REGION"] != "eu" {
		t.Fatalf("build's: %v %v", givenSecrets(b), b.Vars)
	}
	// deploy: the review environment's own, once approved; not OTHER
	// (production's).
	if d := tasks["deploy"]; !slices.Equal(givenSecrets(d), []string{"ENV_KEY"}) || d.Secrets["ENV_KEY"] != "fake-env-key" {
		t.Fatalf("deploy's: %v", givenSecrets(d))
	}

	// A granted secret is masked in its log, as any run's.
	lg := connect.NewRequest(&runnerv1.UpdateLogRequest{TaskId: tasks["build"].Id, Index: 0, Rows: []*runnerv1.LogRow{
		{Content: "key fake-anthropic-key"}}})
	ag.auth(lg)
	if _, err := r.rc.UpdateLog(ctx, lg); err != nil {
		t.Fatal(err)
	}
	var line string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT secrets::text FROM job_tasks WHERE id = $1`, tasks["build"].Id).Scan(&line); err != nil ||
		line != "{ANTHROPIC_API_KEY}" {
		t.Fatalf("the task's secrets as kept: %q %v", line, err)
	}
	runs, err := alice.ListWorkflowRunsWithResponse(ctx, "acme", "widgets", &client.ListWorkflowRunsParams{Workflow: ptr(".github/workflows/build.yml")})
	want(t, "runs", runs, err, 200)
	jobs, err := alice.ListRunJobsWithResponse(ctx, "acme", "widgets", runs.JSON200.Items[0].Number)
	want(t, "jobs", jobs, err, 200)
	if !slices.Equal(deref(jobs.JSON200.Items[0].Secrets), []string{"ANTHROPIC_API_KEY"}) {
		t.Fatalf("the job's secrets: %s", jobs.Body)
	}
	lr, err := alice.GetJobLogsWithResponse(ctx, "acme", "widgets", jobs.JSON200.Items[0].Id, nil)
	want(t, "the log", lr, err, 200)
	if len(lr.JSON200.Lines) != 1 || lr.JSON200.Lines[0].Content != "key ***" {
		t.Fatalf("the log: %s", lr.Body)
	}
	var trust string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT detail->>'trust' FROM audit_log WHERE event = 'actions.secrets.delivered'
		AND detail->'secrets' = '["ANTHROPIC_API_KEY"]'`).Scan(&trust); err != nil || trust != "agent" {
		t.Fatalf("the delivery's audit: %q %v", trust, err)
	}

	// The database holds an agent run to what's set on it: none, nothing.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE workflow_runs SET agent_inputs = '[{"kind":"secret","name":"X"}]'
		WHERE trust <> 'agent'`); err == nil {
		t.Fatal("a trusted run took agent grants")
	}
}

// TestAgentTaskSecrets: an agent task's run (on: agent_task) gets the
// secret the policy file grants its agent and workflow, besides its task's
// token, and nothing else.
func TestAgentTaskSecrets(t *testing.T) {
	t.Parallel()
	r := newActionsRig(t)
	h, git := r.h, r.h.srv.Git
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"bob": 42}
	r.drain(t)
	for n, v := range map[string]string{"ANTHROPIC_API_KEY": "fake-anthropic-key", "DEPLOY_KEY": "fake-deploy-key"} {
		ps, err := alice.PutRepoSecretWithResponse(ctx, "acme", "widgets", n, client.PutActionsSecret{Value: v})
		want(t, "a secret", ps, err, 201)
	}
	review := "on:\n  agent_task:\n    agents: [agent-bob]\njobs:\n  review:\n    runs-on: linux\n    steps: [{run: echo}]\n"
	git.PushAs(fixture.RepoWidgets, "main", "reviewer", map[string]string{".github/workflows/hagane-reviewer.yml": review}, 42)
	r.drain(t)
	policyRepo(t, r, `policies:
  - repositories: [widgets]
    agent_secrets:
      - name: ANTHROPIC_API_KEY
        agents: [agent-bob]
        workflows: [.github/workflows/hagane-reviewer.yml]
`)
	ag := r.runner(t, "widgets", client.RunnerAgent)
	cr, err := bob.CreateRepoAgentTaskWithResponse(ctx, "acme", "widgets", client.CreateAgentTask{Agent: "agent-bob", Prompt: ptr("review")})
	want(t, "a task", cr, err, 201)
	r.drain(t)
	task := ag.next(t, "agent_task")
	if task == nil {
		t.Fatal("no agent task job")
	}
	if !slices.Equal(givenSecrets(task), []string{"ANTHROPIC_API_KEY"}) || task.Secrets["ANTHROPIC_API_KEY"] != "fake-anthropic-key" ||
		task.Secrets["HAGANE_AGENT_TOKEN"] == "" {
		t.Fatalf("the task's run's secrets: %v", slices.Sorted(maps.Keys(task.Secrets)))
	}
	ag.finish(t, task)
}
