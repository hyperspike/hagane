package server_test

import (
	"encoding/json"
	"fmt"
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
	"github.com/hyperspike/hagane/internal/webhook"
)

// TestDeploymentsAPI: an outside tool makes deployments and reports on
// them, GitHub's way; a protected environment holds them for its
// reviewers, wait timer and protection rules (a bot, answering with its
// own token); webhooks hear of it all in GitHub's shape.
func TestDeploymentsAPI(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	main := h.srv.Git.Tip(fixture.RepoWidgets, "main")

	// A github-shaped hook hears of deployments.
	rcv := newReceiver(t)
	w := webhook.New(h.srv.DB.App, webhook.Options{HTTP: rcv.Client(), Secrets: h.srv.Secrets, URL: "https://forge.example/",
		Now: func() time.Time { return fixture.Now }})
	hk, err := alice.CreateRepoWebhookWithResponse(ctx, "acme", "widgets", client.CreateWebhook{Url: rcv.URL + "/github",
		Events: []string{"deployment.*", "deployment_status.*", "deployment_protection_rule.*"}, Secret: ptr("sixteen-chars-or-more"),
		Format: ptr(client.WebhookGitHub)})
	want(t, "a hook", hk, err, 201)
	delivered := func() map[string][]map[string]any {
		t.Helper()
		if _, err := w.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		out := map[string][]map[string]any{}
		for _, g := range rcv.take("/github") {
			var b map[string]any
			if err := json.Unmarshal(g.body, &b); err != nil {
				t.Fatal(err)
			}
			e := g.header.Get("X-GitHub-Event")
			out[e] = append(out[e], b)
		}
		return out
	}

	// Staging, made as it's named: an outside tool's deployment goes ahead.
	mk := func(who *client.ClientWithResponses, b client.CreateDeployment) *client.CreateRepoDeploymentResponse {
		t.Helper()
		r, err := who.CreateRepoDeploymentWithResponse(ctx, "acme", "widgets", b)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	stage := client.CreateDeployment{Ref: "main", Environment: ptr("staging"), Description: ptr("argo sync"),
		Payload: map[string]any{"app": "widgets"}, RequiredContexts: &[]string{}}
	r := mk(h.as(fixture.TokenDave), stage)
	want(t, "dave, who can't read it", r, nil, 404)
	r = mk(h.as(fixture.TokenBobReadOnly), stage)
	want(t, "bob's read-only token", r, nil, 403)
	r = mk(h.as(fixture.TokenAgentBob), stage)
	want(t, "an agent", r, nil, 403)
	r = mk(bob, client.CreateDeployment{Ref: "nope", Environment: ptr("staging")})
	want(t, "no such ref", r, nil, 400)
	r = mk(bob, client.CreateDeployment{Ref: "main", Payload: "[1]"})
	want(t, "a payload not an object", r, nil, 400)
	r = mk(bob, stage)
	want(t, "bob deploys to staging", r, nil, 201)
	d1 := *r.JSON201
	if d1.State != client.DeploymentApproved || d1.RunNumber != nil || d1.Ref != "refs/heads/main" || d1.Sha != main ||
		d1.Task != "deploy" || d1.Creator != "bob" || d1.Payload["app"] != "widgets" || d1.ProductionEnvironment {
		t.Fatalf("deployment %s", r.Body)
	}
	if a := h.srv.Last(t); a.Event != "deployment.created" {
		t.Fatalf("audit %+v", a)
	}
	if got := delivered(); len(got["deployment"]) != 1 || len(got["deployment_status"]) != 0 ||
		at(got["deployment"][0], "deployment.ref") != "main" || at(got["deployment"][0], "deployment.environment") != "staging" ||
		at(got["deployment"][0], "deployment.creator.login") != "bob" || at(got["deployment"][0], "deployment.payload.app") != "widgets" ||
		at(got["deployment"][0], "action") != "created" {
		t.Fatalf("hooks %v", got)
	}

	status := func(who *client.ClientWithResponses, id int64, b client.CreateDeploymentStatus) *client.CreateRepoDeploymentStatusResponse {
		t.Helper()
		r, err := who.CreateRepoDeploymentStatusWithResponse(ctx, "acme", "widgets", id, b)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	s := status(h.as(fixture.TokenBobReadOnly), d1.Id, client.CreateDeploymentStatus{State: client.PostDeploymentInProgress})
	want(t, "a status with a read-only token", s, nil, 403)
	s = status(bob, d1.Id, client.CreateDeploymentStatus{State: client.PostDeploymentInProgress, LogUrl: ptr("https://argo.example/app")})
	want(t, "in progress", s, nil, 201)
	if a := h.srv.Last(t); a.Event != "deployment.status.created" {
		t.Fatalf("audit %+v", a)
	}
	s = status(bob, d1.Id, client.CreateDeploymentStatus{State: client.PostDeploymentSuccess, EnvironmentUrl: ptr("https://staging.example")})
	want(t, "success", s, nil, 201)
	if s.JSON201.State != client.DeploymentStatusSuccess || s.JSON201.Creator != "bob" {
		t.Fatalf("status %s", s.Body)
	}
	g, err := bob.GetRepoDeploymentWithResponse(ctx, "acme", "widgets", d1.Id)
	want(t, "get it", g, err, 200)
	if g.JSON200.State != client.DeploymentSuccess || g.JSON200.Url == nil || *g.JSON200.Url != "https://staging.example" {
		t.Fatalf("deployment %s", g.Body)
	}
	// Deliveries go out side by side: by state.
	byState := map[any]map[string]any{}
	got := delivered()
	for _, b := range got["deployment_status"] {
		byState[at(b, "deployment_status.state")] = b
	}
	if len(got["deployment_status"]) != 2 || at(byState["success"], "deployment_status.environment_url") != "https://staging.example" ||
		at(byState["in_progress"], "deployment_status.log_url") != "https://argo.example/app" {
		t.Fatalf("hooks %v", got)
	}

	// A later success makes it inactive; a transient one wouldn't.
	r = mk(bob, client.CreateDeployment{Ref: main, Environment: ptr("Staging")})
	want(t, "deploy a commit", r, nil, 201)
	d2 := *r.JSON201
	if d2.Ref != main || d2.Environment != "staging" {
		t.Fatalf("deployment %s", r.Body)
	}
	s = status(bob, d2.Id, client.CreateDeploymentStatus{State: client.PostDeploymentSuccess})
	want(t, "the second's success", s, nil, 201)
	st, err := bob.ListRepoDeploymentStatusesWithResponse(ctx, "acme", "widgets", d1.Id, nil)
	want(t, "the first's statuses", st, err, 200)
	if n := len(st.JSON200.Items); n != 3 || st.JSON200.Items[0].State != client.DeploymentStatusInactive ||
		st.JSON200.Items[1].State != client.DeploymentStatusSuccess || st.JSON200.Items[2].State != client.DeploymentStatusInProgress {
		t.Fatalf("statuses %s", st.Body)
	}
	pg, err := bob.ListRepoDeploymentStatusesWithResponse(ctx, "acme", "widgets", d1.Id, &client.ListRepoDeploymentStatusesParams{Limit: ptr(2)})
	want(t, "a page of them", pg, err, 200)
	if len(pg.JSON200.Items) != 2 || pg.JSON200.NextCursor == nil {
		t.Fatalf("page %s", pg.Body)
	}
	pg, err = bob.ListRepoDeploymentStatusesWithResponse(ctx, "acme", "widgets", d1.Id, &client.ListRepoDeploymentStatusesParams{Cursor: pg.JSON200.NextCursor})
	want(t, "the next page", pg, err, 200)
	if len(pg.JSON200.Items) != 1 || pg.JSON200.Items[0].State != client.DeploymentStatusInProgress {
		t.Fatalf("page %s", pg.Body)
	}
	s = status(bob, d1.Id, client.CreateDeploymentStatus{State: client.PostDeploymentSuccess, Environment: ptr("production")})
	want(t, "a status moving it elsewhere", s, nil, 400)

	// A bot answers for production, which alice also reviews, after a
	// ten-minute wait, from main only.
	bt, err := alice.CreateBotWithResponse(ctx, "acme", client.CreateBot{Login: "gatekeeper"})
	want(t, "a bot", bt, err, 201)
	prod := client.PutEnvironment{Reviewers: &[]client.EnvironmentReviewer{{Kind: client.EnvironmentReviewerUser, Name: "alice"}},
		RefPatterns: &[]string{"main"}, WaitTimer: ptr(10), ProtectionRules: &[]client.EnvironmentProtectionRule{{Bot: "gatekeeper", TimeoutMinutes: ptr(5)}}}
	p, err := alice.PutRepoEnvironmentWithResponse(ctx, "acme", "widgets", "production", prod)
	want(t, "a rule whose bot can't read the repo", p, err, 400)
	sc, err := alice.SetCollaboratorWithResponse(ctx, "acme", "widgets", "gatekeeper", client.SetCollaborator{Role: "read"})
	if err != nil || sc.StatusCode()/100 != 2 {
		t.Fatalf("collaborator %v %s", err, sc.Body)
	}
	p, err = alice.PutRepoEnvironmentWithResponse(ctx, "acme", "widgets", "production",
		client.PutEnvironment{ProtectionRules: &[]client.EnvironmentProtectionRule{{Bot: "bob"}}})
	want(t, "a rule that's a person", p, err, 400)
	p, err = alice.PutRepoEnvironmentWithResponse(ctx, "acme", "widgets", "production", prod)
	want(t, "protect production", p, err, 201)
	if e := p.JSON201; !e.Protected || e.WaitTimer != 10 || len(e.ProtectionRules) != 1 || e.ProtectionRules[0].Bot != "gatekeeper" ||
		e.ProtectionRules[0].TimeoutMinutes == nil || *e.ProtectionRules[0].TimeoutMinutes != 5 {
		t.Fatalf("environment %s", p.Body)
	}
	tok, err := alice.CreateBotTokenWithResponse(ctx, "acme", "gatekeeper", client.CreateWorkloadToken{})
	want(t, "the bot's token", tok, err, 201)
	gate := h.as(tok.JSON201.Token)

	delivered() // staging's, heard already
	r = mk(bob, client.CreateDeployment{Ref: main, Environment: ptr("production")})
	want(t, "a commit to production, whose patterns name branches", r, nil, 422)
	r = mk(bob, client.CreateDeployment{Ref: "main", Task: ptr("deploy:migrations")})
	want(t, "bob deploys main to production", r, nil, 201)
	d3 := *r.JSON201
	if d3.State != client.DeploymentWaiting || d3.Environment != "production" || !d3.ProductionEnvironment || d3.Task != "deploy:migrations" ||
		d3.WaitUntil == nil || !d3.WaitUntil.Equal(fixture.Now.Add(10*time.Minute)) || len(d3.Checks) != 1 ||
		d3.Checks[0].Bot != "gatekeeper" || d3.Checks[0].State != client.DeploymentCheckPending || !d3.Checks[0].Deadline.Equal(fixture.Now.Add(5*time.Minute)) {
		t.Fatalf("deployment %s", r.Body)
	}
	got = delivered()
	if len(got["deployment_protection_rule"]) != 1 || len(got["deployment_status"]) != 1 ||
		at(got["deployment_status"][0], "deployment_status.state") != "waiting" {
		t.Fatalf("hooks %v", got)
	}
	ask := got["deployment_protection_rule"][0]
	if cb := fmt.Sprint(at(ask, "deployment_callback_url")); cb != fmt.Sprintf("https://forge.example/api/v1/repos/acme/widgets/deployments/%d/protection-rule", d3.Id) ||
		at(ask, "environment") != "production" || at(ask, "event") != "deployment" || at(ask, "action") != "requested" {
		t.Fatalf("rule's event %v", ask)
	}
	s = status(bob, d3.Id, client.CreateDeploymentStatus{State: client.PostDeploymentInProgress})
	want(t, "a status while it waits", s, nil, 409)

	answer := func(who *client.ClientWithResponses, id int64, b client.AnswerProtectionRule) *client.AnswerDeploymentProtectionRuleResponse {
		t.Helper()
		r, err := who.AnswerDeploymentProtectionRuleWithResponse(ctx, "acme", "widgets", id, b)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	rv, err := alice.ReviewRepoDeploymentWithResponse(ctx, "acme", "widgets", d3.Id, client.ReviewDeployment{State: client.ReviewApprove})
	want(t, "alice approves", rv, err, 200)
	if rv.JSON200.State != client.DeploymentWaiting {
		t.Fatalf("deployment %s", rv.Body)
	}
	rv, err = alice.ReviewRepoDeploymentWithResponse(ctx, "acme", "widgets", d3.Id, client.ReviewDeployment{State: client.ReviewApprove})
	want(t, "alice approves again", rv, err, 409)
	a := answer(bob, d3.Id, client.AnswerProtectionRule{State: client.ProtectionRuleApprove})
	want(t, "bob answers for the rule", a, nil, 403)
	a = answer(gate, d3.Id, client.AnswerProtectionRule{State: client.ProtectionRuleApprove, EnvironmentName: ptr("staging")})
	want(t, "the bot names another environment", a, nil, 400)
	a = answer(gate, d3.Id, client.AnswerProtectionRule{State: client.ProtectionRuleApprove, Comment: ptr("change window open"),
		EnvironmentName: ptr("production")})
	want(t, "the bot approves", a, nil, 200)
	if d := a.JSON200; d.State != client.DeploymentWaiting || d.Checks[0].State != client.DeploymentCheckApproved ||
		d.Checks[0].Comment != "change window open" {
		t.Fatalf("deployment %s", a.Body)
	}
	if a := h.srv.Last(t); a.Event != "deployment.rule.answered" || a.Actor != "gatekeeper" {
		t.Fatalf("audit %+v", a)
	}
	a = answer(gate, d3.Id, client.AnswerProtectionRule{State: client.ProtectionRuleReject})
	want(t, "the bot again", a, nil, 409)

	// Housekeeping lets it out once its ten minutes are up.
	settle := func(at time.Time) {
		t.Helper()
		if _, err := h.srv.DB.Super.Exec(ctx, `SELECT hagane_deployment_rules_expire($1), hagane_deployments_settle(NULL, $1)`, at); err != nil {
			t.Fatal(err)
		}
	}
	state := func(id int64) client.Deployment {
		t.Helper()
		g, err := bob.GetRepoDeploymentWithResponse(ctx, "acme", "widgets", id)
		want(t, "get it", g, err, 200)
		return *g.JSON200
	}
	settle(fixture.Now.Add(9 * time.Minute))
	if d := state(d3.Id); d.State != client.DeploymentWaiting {
		t.Fatalf("let out early: %+v", d)
	}
	settle(fixture.Now.Add(10 * time.Minute))
	if d := state(d3.Id); d.State != client.DeploymentApproved {
		t.Fatalf("not let out: %+v", d)
	}
	s = status(bob, d3.Id, client.CreateDeploymentStatus{State: client.PostDeploymentSuccess})
	want(t, "now it reports", s, nil, 201)

	// A rule that doesn't answer in time rejects; so does one that rejects.
	r = mk(bob, client.CreateDeployment{Ref: "main"})
	want(t, "another", r, nil, 201)
	d4 := r.JSON201.Id
	settle(fixture.Now.Add(6 * time.Minute))
	if d := state(d4); d.State != client.DeploymentRejected || d.Reason == nil || *d.Reason != client.DeploymentRejectedByRule ||
		d.Checks[0].State != client.DeploymentCheckTimedOut {
		t.Fatalf("not timed out: %+v", d)
	}
	a = answer(gate, d4, client.AnswerProtectionRule{State: client.ProtectionRuleApprove})
	want(t, "too late", a, nil, 409)
	r = mk(bob, client.CreateDeployment{Ref: "main"})
	want(t, "and another", r, nil, 201)
	d5 := r.JSON201.Id
	a = answer(gate, d5, client.AnswerProtectionRule{State: client.ProtectionRuleReject, Comment: ptr("freeze")})
	want(t, "the bot rejects", a, nil, 200)
	if d := a.JSON200; d.State != client.DeploymentRejected || *d.Reason != client.DeploymentRejectedByRule {
		t.Fatalf("deployment %s", a.Body)
	}
	s = status(bob, d5, client.CreateDeploymentStatus{State: client.PostDeploymentSuccess})
	want(t, "a status of a rejected one", s, nil, 409)

	// Dropping the reviewers and the rule lets a waiting one go, at once
	// with no timer.
	r = mk(bob, client.CreateDeployment{Ref: "main"})
	want(t, "one more", r, nil, 201)
	d6 := r.JSON201.Id
	p, err = alice.PutRepoEnvironmentWithResponse(ctx, "acme", "widgets", "production", client.PutEnvironment{RefPatterns: &[]string{"main"}})
	want(t, "unprotect production", p, err, 200)
	if d := state(d6); d.State != client.DeploymentApproved {
		t.Fatalf("still held: %+v", d)
	}

	ls, err := bob.ListRepoDeploymentsWithResponse(ctx, "acme", "widgets", &client.ListRepoDeploymentsParams{Environment: ptr("production")})
	want(t, "production's", ls, err, 200)
	if len(ls.JSON200.Items) != 4 || ls.JSON200.Items[0].Id != d6 {
		t.Fatalf("deployments %s", ls.Body)
	}
	if !strings.Contains(string(ls.Body), `"task":"deploy:migrations"`) {
		t.Fatalf("deployments %s", ls.Body)
	}
}

// TestDeploymentGatesForJobs: a job deploying to an environment with a
// wait timer and a protection rule waits for both, then a runner takes it;
// its deployment's statuses follow it, and an outside tool can't post one.
func TestDeploymentGatesForJobs(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	git := h.srv.Git
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"bob": 42}
	svc := newActionsService(h)

	bt, err := alice.CreateBotWithResponse(ctx, "acme", client.CreateBot{Login: "gatekeeper"})
	want(t, "a bot", bt, err, 201)
	sc, err := alice.SetCollaboratorWithResponse(ctx, "acme", "widgets", "gatekeeper", client.SetCollaborator{Role: "read"})
	if err != nil || sc.StatusCode()/100 != 2 {
		t.Fatalf("collaborator %v %s", err, sc.Body)
	}
	tok, err := alice.CreateBotTokenWithResponse(ctx, "acme", "gatekeeper", client.CreateWorkloadToken{})
	want(t, "the bot's token", tok, err, 201)
	gate := h.as(tok.JSON201.Token)
	p, err := alice.PutRepoEnvironmentWithResponse(ctx, "acme", "widgets", "production", client.PutEnvironment{WaitTimer: ptr(15),
		ProtectionRules: &[]client.EnvironmentProtectionRule{{Bot: "gatekeeper"}}})
	want(t, "protect production", p, err, 201)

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
	jobs, err := bob.ListRunJobsWithResponse(ctx, "acme", "widgets", 1)
	want(t, "jobs", jobs, err, 200)
	var dep int64
	for _, j := range jobs.JSON200.Items {
		if j.Key == "deploy" {
			dep = *j.DeploymentId
		}
	}
	d, err := bob.GetRepoDeploymentWithResponse(ctx, "acme", "widgets", dep)
	want(t, "the job's deployment", d, err, 200)
	if d.JSON200.State != client.DeploymentWaiting || d.JSON200.RunNumber == nil || *d.JSON200.RunNumber != 1 || len(d.JSON200.Checks) != 1 {
		t.Fatalf("deployment %s", d.Body)
	}
	s, err := bob.CreateRepoDeploymentStatusWithResponse(ctx, "acme", "widgets", dep, client.CreateDeploymentStatus{State: client.PostDeploymentSuccess})
	want(t, "an outside status on a job's deployment", s, err, 409)

	fetch := runnerFetch(t, h, svc)
	if task := fetch(); task == nil || task.Context.Fields["job"].GetStringValue() != "stage" {
		t.Fatalf("first task %+v", task)
	}
	a, err := gate.AnswerDeploymentProtectionRuleWithResponse(ctx, "acme", "widgets", dep, client.AnswerProtectionRule{State: client.ProtectionRuleApprove})
	want(t, "the bot approves", a, err, 200)
	if task := fetch(); task != nil {
		t.Fatalf("ran before its timer: %+v", task)
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `SELECT hagane_deployments_settle(NULL, $1)`, fixture.Now.Add(15*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if task := fetch(); task == nil || task.Context.Fields["job"].GetStringValue() != "deploy" {
		t.Fatalf("production's task %+v", task)
	}
	st, err := bob.ListRepoDeploymentStatusesWithResponse(ctx, "acme", "widgets", dep, nil)
	want(t, "its statuses", st, err, 200)
	var states []string
	for _, x := range st.JSON200.Items {
		states = append(states, string(x.State))
	}
	if strings.Join(states, ",") != "in_progress,queued,waiting" {
		t.Fatalf("statuses %v", states)
	}

	// A rule that rejects fails the job of the next run.
	git.PushAs(fixture.RepoWidgets, "main", "again", map[string]string{"README.md": "again"}, 42)
	drain()
	jobs, err = bob.ListRunJobsWithResponse(ctx, "acme", "widgets", 2)
	want(t, "jobs", jobs, err, 200)
	for _, j := range jobs.JSON200.Items {
		if j.Key == "deploy" {
			dep = *j.DeploymentId
		}
	}
	a, err = gate.AnswerDeploymentProtectionRuleWithResponse(ctx, "acme", "widgets", dep, client.AnswerProtectionRule{State: client.ProtectionRuleReject})
	want(t, "the bot rejects", a, err, 200)
	jobs, err = bob.ListRunJobsWithResponse(ctx, "acme", "widgets", 2)
	want(t, "jobs", jobs, err, 200)
	for _, j := range jobs.JSON200.Items {
		if j.Key == "deploy" && (j.Status != client.JobFailure || j.Error == nil || !strings.Contains(*j.Error, "gatekeeper rejected it")) {
			t.Fatalf("job %+v", j)
		}
	}
}

// newActionsService is an Actions service over h's database, at
// fixture.Now.
func newActionsService(h *harness) *actions.Service {
	return actions.NewService(&store.Store{Pool: h.srv.DB.App}, actions.Options{URL: h.ts.URL, Now: func() time.Time { return fixture.Now },
		Secrets: h.srv.Secrets})
}

// runnerFetch registers a runner for the repo and returns its fetch: the
// task it's given, or nil.
func runnerFetch(t *testing.T, h *harness, svc *actions.Service) func() *runnerv1.Task {
	t.Helper()
	rt, err := h.as(fixture.TokenAlice).CreateRepoRunnerTokenWithResponse(ctx, "acme", "widgets", client.CreateRunnerToken{})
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
	return func() *runnerv1.Task {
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
}
