package server_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/actions"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/actions/gen/runner/v1/runnerv1connect"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/store"
)

const deployWorkflow = `name: Deploy
on: push
jobs:
  stage:
    runs-on: linux
    environment: staging
    steps: [{run: echo}]
  deploy:
    runs-on: linux
    environment:
      name: production
      url: https://prod.example
    permissions: {id-token: write, contents: read}
    steps: [{run: echo}]
`

func TestEnvironments(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	git := h.srv.Git
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"bob": 42}
	svc := actions.NewService(&store.Store{Pool: h.srv.DB.App}, actions.Options{URL: h.ts.URL, Now: func() time.Time { return fixture.Now },
		Secrets: h.srv.Secrets})

	// Production: alice approves, from main only, not her own runs.
	user := func(n string) client.EnvironmentReviewer {
		return client.EnvironmentReviewer{Kind: client.EnvironmentReviewerUser, Name: n}
	}
	prod := client.PutEnvironment{Reviewers: &[]client.EnvironmentReviewer{user("alice")}, PreventSelfReview: ptr(true),
		RefPatterns: &[]string{"main"}}
	p, err := bob.PutRepoEnvironmentWithResponse(ctx, "acme", "widgets", "production", prod)
	want(t, "bob (write) protects production", p, err, 403)
	p, err = h.as(fixture.TokenAgentBob).PutRepoEnvironmentWithResponse(ctx, "acme", "widgets", "production", prod)
	want(t, "an agent does", p, err, 403)
	for what, b := range map[string]client.PutEnvironment{
		"a reviewer who can't read the repo": {Reviewers: &[]client.EnvironmentReviewer{user("dave")}},
		"no such team":                       {Reviewers: &[]client.EnvironmentReviewer{{Kind: client.EnvironmentReviewerTeam, Name: "nope"}}},
		"a bad pattern":                      {RefPatterns: &[]string{"~ALL"}},
	} {
		p, err := alice.PutRepoEnvironmentWithResponse(ctx, "acme", "widgets", "production", b)
		want(t, what, p, err, 400)
	}
	p, err = alice.PutRepoEnvironmentWithResponse(ctx, "acme", "widgets", "production", prod)
	want(t, "alice protects production", p, err, 201)
	if e := p.JSON201; !e.Protected || !e.PreventSelfReview || len(e.Reviewers) != 1 || e.Reviewers[0].Name != "alice" || e.RefPatterns[0] != "main" {
		t.Fatalf("environment %s", p.Body)
	}
	if a := h.srv.Last(t); a.Event != "environment.set" {
		t.Fatalf("audit %+v", a)
	}
	s, err := alice.PutRepoEnvironmentSecretWithResponse(ctx, "acme", "widgets", "production", "deploy_token", client.PutActionsSecret{Value: "prod-s3cr3t"})
	want(t, "a production secret", s, err, 201)
	s, err = alice.PutRepoEnvironmentSecretWithResponse(ctx, "acme", "widgets", "nowhere", "X", client.PutActionsSecret{Value: "x"})
	want(t, "a secret of no environment", s, err, 404)
	v, err := alice.PutRepoEnvironmentVariableWithResponse(ctx, "acme", "widgets", "production", "STAGE", client.PutActionsVariable{Value: "prod"})
	want(t, "a production variable", v, err, 201)
	r, err := alice.PutRepoSecretWithResponse(ctx, "acme", "widgets", "DEPLOY_TOKEN", client.PutActionsSecret{Value: "repo-value"})
	want(t, "the repo's secret by that name", r, err, 201)
	ls, err := alice.ListRepoEnvironmentSecretsWithResponse(ctx, "acme", "widgets", "production")
	want(t, "list production's secrets", ls, err, 200)
	if len(ls.JSON200.Items) != 1 || ls.JSON200.Items[0].Name != "DEPLOY_TOKEN" || strings.Contains(string(ls.Body), "s3cr3t") {
		t.Fatalf("secrets %s", ls.Body)
	}

	// Bob pushes a workflow deploying to both: staging is made as it's named.
	drain := func() {
		t.Helper()
		if err := h.srv.Pushes(ctx); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.TriggerActions(ctx, svc); err != nil {
			t.Fatal(err)
		}
	}
	drain()
	git.PushAs(fixture.RepoWidgets, "main", "deploy", map[string]string{".github/workflows/deploy.yml": deployWorkflow}, 42)
	drain()
	envs, err := bob.ListRepoEnvironmentsWithResponse(ctx, "acme", "widgets")
	want(t, "bob lists environments", envs, err, 200)
	if len(envs.JSON200.Items) != 2 || envs.JSON200.Items[0].Name != "production" || envs.JSON200.Items[1].Name != "staging" ||
		envs.JSON200.Items[1].Protected {
		t.Fatalf("environments %s", envs.Body)
	}
	jobState := func(run int64) map[string]client.WorkflowJob {
		t.Helper()
		jobs, err := bob.ListRunJobsWithResponse(ctx, "acme", "widgets", run)
		want(t, "jobs", jobs, err, 200)
		out := map[string]client.WorkflowJob{}
		for _, j := range jobs.JSON200.Items {
			out[j.Key] = j
		}
		return out
	}
	js := jobState(1)
	if js["deploy"].DeploymentState == nil || *js["deploy"].DeploymentState != client.DeploymentWaiting ||
		*js["stage"].DeploymentState != client.DeploymentApproved || *js["deploy"].Environment != "production" {
		t.Fatalf("jobs %+v", js)
	}

	// A runner takes staging's job, but production's waits.
	rt, err := alice.CreateRepoRunnerTokenWithResponse(ctx, "acme", "widgets", client.CreateRunnerToken{})
	want(t, "a runner token", rt, err, 201)
	mux := http.NewServeMux()
	mux.Handle(actions.Prefix+"/", svc.Handler())
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	rc := runnerv1connect.NewRunnerServiceClient(srv.Client(), srv.URL+actions.Prefix)
	reg, err := rc.Register(ctx, connect.NewRequest(&runnerv1.RegisterRequest{Name: "r", Token: rt.JSON201.Token, Labels: []string{"linux:host"}}))
	if err != nil {
		t.Fatal(err)
	}
	fetch := func() *runnerv1.Task {
		t.Helper()
		req := connect.NewRequest(&runnerv1.FetchTaskRequest{})
		req.Header().Set("x-runner-uuid", reg.Msg.Runner.Uuid)
		req.Header().Set("x-runner-token", reg.Msg.Runner.Token)
		res, err := rc.FetchTask(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return res.Msg.Task
	}
	task := fetch()
	if task == nil || task.Context.Fields["job"].GetStringValue() != "stage" || task.Secrets["DEPLOY_TOKEN"] != "repo-value" {
		t.Fatalf("first task %+v", task)
	}
	if task := fetch(); task != nil {
		t.Fatalf("production's job ran unapproved: %+v", task)
	}

	// Bob isn't a reviewer; nor is an agent; alice approves.
	dep := *js["deploy"].DeploymentId
	rv, err := bob.ReviewRepoDeploymentWithResponse(ctx, "acme", "widgets", dep, client.ReviewDeployment{State: client.ReviewApprove})
	want(t, "bob approves", rv, err, 403)
	rv, err = h.as(fixture.TokenAgentBob).ReviewRepoDeploymentWithResponse(ctx, "acme", "widgets", dep, client.ReviewDeployment{State: client.ReviewApprove})
	want(t, "an agent approves", rv, err, 403)
	rv, err = alice.ReviewRepoDeploymentWithResponse(ctx, "acme", "widgets", dep, client.ReviewDeployment{State: client.ReviewApprove, Comment: ptr("ship it")})
	want(t, "alice approves", rv, err, 200)
	if d := rv.JSON200; d.State != client.DeploymentApproved || len(d.Reviews) != 1 || d.Reviews[0].Reviewer != "alice" ||
		d.Url == nil || *d.Url != "https://prod.example" || d.Creator != "bob" {
		t.Fatalf("deployment %s", rv.Body)
	}
	if a := h.srv.Last(t); a.Event != "deployment.reviewed" {
		t.Fatalf("audit %+v", a)
	}
	rv, err = alice.ReviewRepoDeploymentWithResponse(ctx, "acme", "widgets", dep, client.ReviewDeployment{State: client.ReviewApprove})
	want(t, "again", rv, err, 409)
	task = fetch()
	if task == nil || task.Context.Fields["job"].GetStringValue() != "deploy" || task.Secrets["DEPLOY_TOKEN"] != "prod-s3cr3t" ||
		task.Vars["STAGE"] != "prod" {
		t.Fatalf("production's task %+v", task)
	}
	if js := jobState(1); *js["deploy"].DeploymentState != client.DeploymentRunning {
		t.Fatalf("jobs %+v", js)
	}
	// Its OIDC tokens name the environment: a cloud may trust only
	// approved deployments to production.
	var sub, env string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT sub, environment FROM hagane_actions_oidc(sha256(convert_to($1, 'UTF8')),
			(SELECT id FROM workflow_runs WHERE repo_id = $2 AND number = 1), 'sts.amazonaws.com', $3)`,
		task.Secrets["GITHUB_TOKEN"], fixture.RepoWidgets, fixture.Now).Scan(&sub, &env); err != nil {
		t.Fatal(err)
	}
	if sub != "repo:acme/widgets:environment:production" || env != "production" {
		t.Fatalf("OIDC subject %q, environment %q", sub, env)
	}

	// With bob a reviewer too, he still can't approve his own run; he
	// may reject it, which fails its job.
	prod.Reviewers = &[]client.EnvironmentReviewer{user("alice"), user("bob")}
	p, err = alice.PutRepoEnvironmentWithResponse(ctx, "acme", "widgets", "production", prod)
	want(t, "add bob", p, err, 200)
	git.PushAs(fixture.RepoWidgets, "main", "deploy again", map[string]string{"README.md": "again"}, 42)
	drain()
	js = jobState(2)
	dep2 := *js["deploy"].DeploymentId
	rv, err = bob.ReviewRepoDeploymentWithResponse(ctx, "acme", "widgets", dep2, client.ReviewDeployment{State: client.ReviewApprove})
	want(t, "bob approves his own", rv, err, 403)
	rv, err = bob.ReviewRepoDeploymentWithResponse(ctx, "acme", "widgets", dep2, client.ReviewDeployment{State: client.ReviewReject})
	want(t, "bob rejects his own", rv, err, 200)
	js = jobState(2)
	if js["deploy"].Status != client.JobFailure || *js["deploy"].DeploymentState != client.DeploymentRejected ||
		js["deploy"].Error == nil || !strings.Contains(*js["deploy"].Error, "rejected") {
		t.Fatalf("jobs %+v", js["deploy"])
	}

	// From a branch production doesn't take, the job fails at once.
	git.PushAs(fixture.RepoWidgets, "feature/x", "deploy a branch", map[string]string{".github/workflows/deploy.yml": deployWorkflow, "README.md": "branch"}, 42)
	drain()
	js = jobState(3)
	if js["deploy"].Status != client.JobFailure || js["deploy"].Error == nil || !strings.Contains(*js["deploy"].Error, "refs/heads/feature/x") {
		t.Fatalf("jobs %+v", js["deploy"])
	}
	ds, err := bob.ListRepoDeploymentsWithResponse(ctx, "acme", "widgets", &client.ListRepoDeploymentsParams{Environment: ptr("production")})
	want(t, "production's deployments", ds, err, 200)
	if len(ds.JSON200.Items) != 3 || ds.JSON200.Items[0].Reason == nil || *ds.JSON200.Items[0].Reason != client.DeploymentRejectedForRef ||
		*ds.JSON200.Items[1].Reason != client.DeploymentRejectedByReviewer {
		t.Fatalf("deployments %s", ds.Body)
	}
	pg, err := bob.ListRepoDeploymentsWithResponse(ctx, "acme", "widgets", &client.ListRepoDeploymentsParams{Limit: ptr(2)})
	want(t, "a page", pg, err, 200)
	if len(pg.JSON200.Items) != 2 || pg.JSON200.NextCursor == nil {
		t.Fatalf("page %s", pg.Body)
	}

	// Removing it keeps its deployments, by name.
	d, err := bob.DeleteRepoEnvironmentWithResponse(ctx, "acme", "widgets", "production")
	want(t, "bob removes production", d, err, 403)
	d, err = alice.DeleteRepoEnvironmentWithResponse(ctx, "acme", "widgets", "production")
	want(t, "alice removes production", d, err, 204)
	g, err := alice.GetRepoDeploymentWithResponse(ctx, "acme", "widgets", dep)
	want(t, "an old deployment", g, err, 200)
	if g.JSON200.Environment != "production" {
		t.Fatalf("deployment %s", g.Body)
	}
}

// TestRefGlob is the environments' ref patterns, as rules.Match.
func TestRefGlob(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, c := range []struct {
		pattern, ref string
		want         bool
	}{
		{"main", "refs/heads/main", true},
		{"main", "refs/heads/mainline", false},
		{"release/*", "refs/heads/release/1.2", true},
		{"release/*", "refs/heads/release/1/2", false},
		{"release/**", "refs/heads/release/1/2", true},
		{"refs/tags/v*", "refs/tags/v1.0.0", true},
		{"refs/tags/v*", "refs/heads/v1", false},
		{"v?.0", "refs/heads/v1.0", true},
		{"v?.0", "refs/heads/v1x0", false},
		{"~DEFAULT_BRANCH", "refs/heads/main", true},
		{"~DEFAULT_BRANCH", "refs/heads/dev", false},
		{"a+b", "refs/heads/a+b", true},
		{"a+b", "refs/heads/aab", false},
	} {
		var got bool
		if err := h.srv.DB.Super.QueryRow(ctx, `SELECT hagane_ref_glob($1, $2, 'main')`, c.pattern, c.ref).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("%s ~ %s: %v", c.pattern, c.ref, got)
		}
	}
}
