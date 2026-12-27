package server_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/actions"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/actions/gen/runner/v1/runnerv1connect"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/store"
)

// TestRunners: registration tokens and runners at repo and org scope, by
// the scope's runners permission; a token registers a runner of its scope
// and class, and removing one stops it.
func TestRunners(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)

	b, err := bob.CreateRepoRunnerTokenWithResponse(ctx, "acme", "widgets", client.CreateRunnerToken{})
	want(t, "bob (write) makes a token", b, err, 403)
	ag, err := h.as(fixture.TokenAgentBob).CreateRepoRunnerTokenWithResponse(ctx, "acme", "widgets", client.CreateRunnerToken{})
	want(t, "an agent makes a token", ag, err, 403)
	short, err := alice.CreateRepoRunnerTokenWithResponse(ctx, "acme", "widgets", client.CreateRunnerToken{ExpiresIn: ptr(10)})
	want(t, "a 10s token", short, err, 400)
	rt, err := alice.CreateRepoRunnerTokenWithResponse(ctx, "acme", "widgets", client.CreateRunnerToken{})
	want(t, "a repo token", rt, err, 201)
	if !strings.HasPrefix(rt.JSON201.Token, actions.RegistrationPrefix) || rt.JSON201.Class != client.RunnerStandard ||
		!rt.JSON201.ExpiresAt.Equal(fixture.Now.Add(time.Hour)) {
		t.Fatalf("token %+v", rt.JSON201)
	}
	d, err := dave.CreateOrgRunnerTokenWithResponse(ctx, "acme", client.CreateRunnerToken{})
	want(t, "dave (member) makes an org token", d, err, 403)
	ot, err := alice.CreateOrgRunnerTokenWithResponse(ctx, "acme", client.CreateRunnerToken{Class: ptr(client.RunnerAgent)})
	want(t, "an org agent token", ot, err, 201)
	var events []string
	for _, e := range h.srv.Audit(t) {
		if e.Event == "runner.token.created" {
			events = append(events, e.Resource)
		}
	}
	if len(events) != 2 || strings.Contains(strings.Join(events, ","), rt.JSON201.Token) {
		t.Fatalf("audit %v", events)
	}

	mux := http.NewServeMux()
	mux.Handle(actions.Prefix+"/", actions.NewService(&store.Store{Pool: h.srv.DB.App}, actions.Options{URL: h.ts.URL, Now: func() time.Time { return fixture.Now }}).Handler())
	rs := httptest.NewServer(mux)
	t.Cleanup(rs.Close)
	rc := runnerv1connect.NewRunnerServiceClient(rs.Client(), rs.URL+actions.Prefix)
	register := func(tok, name string) *runnerv1.Runner {
		t.Helper()
		r, err := rc.Register(ctx, connect.NewRequest(&runnerv1.RegisterRequest{Name: name, Token: tok, Labels: []string{"linux:host"}}))
		if err != nil {
			t.Fatal(err)
		}
		return r.Msg.Runner
	}
	repoRunner := register(rt.JSON201.Token, "widgets-1")
	register(ot.JSON201.Token, "acme-agents")

	ls, err := alice.ListRepoRunnersWithResponse(ctx, "acme", "widgets", nil)
	want(t, "the repo's runners", ls, err, 200)
	if len(ls.JSON200.Items) != 1 || ls.JSON200.Items[0].Name != "widgets-1" || ls.JSON200.Items[0].Scope != client.RunnerScopeRepo ||
		ls.JSON200.Items[0].Status != client.RunnerIdle || ls.JSON200.Items[0].Labels[0] != "linux" {
		t.Fatalf("repo runners %+v", ls.JSON200.Items)
	}
	lo, err := alice.ListOrgRunnersWithResponse(ctx, "acme", nil)
	want(t, "the org's runners", lo, err, 200)
	if len(lo.JSON200.Items) != 1 || lo.JSON200.Items[0].Class != client.RunnerAgent || lo.JSON200.Items[0].Scope != client.RunnerScopeOrg {
		t.Fatalf("org runners %+v", lo.JSON200.Items)
	}
	bl, err := bob.ListRepoRunnersWithResponse(ctx, "acme", "widgets", nil)
	want(t, "bob lists", bl, err, 403)

	// The org's runner isn't the repo's to remove.
	wrong, err := alice.DeleteRepoRunnerWithResponse(ctx, "acme", "widgets", lo.JSON200.Items[0].Id, nil)
	want(t, "the org's runner through the repo", wrong, err, 404)
	del, err := alice.DeleteRepoRunnerWithResponse(ctx, "acme", "widgets", repoRunner.Id, nil)
	want(t, "remove", del, err, 204)
	req := connect.NewRequest(&runnerv1.FetchTaskRequest{})
	req.Header().Set("x-runner-uuid", repoRunner.Uuid)
	req.Header().Set("x-runner-token", repoRunner.Token)
	if _, err := rc.FetchTask(ctx, req); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("a removed runner fetched: %v", err)
	}
}

// TestRunnerAutoscaling: a scaler sees an org's demand by label set, makes
// one-job runners just in time with their labels pinned, and removes only
// idle ones; a just-in-time runner that starts late is refused.
func TestRunnerAutoscaling(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)

	var mu sync.Mutex
	clock := fixture.Now
	now := func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	svc := actions.NewService(&store.Store{Pool: h.srv.DB.App}, actions.Options{URL: h.ts.URL, Now: now})
	mux := http.NewServeMux()
	mux.Handle(actions.Prefix+"/", svc.Handler())
	rs := httptest.NewServer(mux)
	t.Cleanup(rs.Close)
	rc := runnerv1connect.NewRunnerServiceClient(rs.Client(), rs.URL+actions.Prefix)
	fetch := func(uuid, token string) (*connect.Response[runnerv1.FetchTaskResponse], error) {
		r := connect.NewRequest(&runnerv1.FetchTaskRequest{})
		r.Header().Set("x-runner-uuid", uuid)
		r.Header().Set("x-runner-token", token)
		return rc.FetchTask(ctx, r)
	}

	// Who may: the org's runners permission, never an agent.
	body := client.CreateJitRunner{Name: "scale-1", Labels: []string{"linux:docker://node:24", "big"}}
	b, err := bob.CreateOrgJitRunnerWithResponse(ctx, "acme", body)
	want(t, "bob makes a jit runner", b, err, 403)
	ag, err := h.as(fixture.TokenAgentBob).CreateOrgJitRunnerWithResponse(ctx, "acme", body)
	want(t, "an agent makes a jit runner", ag, err, 403)
	bad, err := alice.CreateOrgJitRunnerWithResponse(ctx, "acme", client.CreateJitRunner{Name: "x", Labels: []string{":"}})
	want(t, "a runner without a label", bad, err, 400)
	bd, err := bob.GetOrgRunnerDemandWithResponse(ctx, "acme", nil)
	want(t, "bob reads demand", bd, err, 403)

	// Two jobs queued in widgets: one for linux+big, one for gpu.
	widgets := uuid.MustParse(fixture.RepoWidgets)
	for _, labels := range [][]string{{"big", "linux"}, {"gpu"}} {
		if _, _, err := svc.Enqueue(ctx, actions.Run{Repo: widgets, Workflow: ".github/workflows/ci.yml", Name: "ci", Event: "push",
			Ref: "refs/heads/main", Sha: strings.Repeat("a", 40), Source: strings.Repeat("a", 40), Trust: "trusted",
			Jobs: []actions.Job{{Key: labels[0], Name: labels[0], Class: "standard", RunsOn: labels, Payload: []byte("name: x\non: push\njobs: {}\n")}}}); err != nil {
			t.Fatal(err)
		}
	}
	demand := func(labels ...string) client.RunnerDemand {
		t.Helper()
		p := &client.GetOrgRunnerDemandParams{}
		if len(labels) > 0 {
			p.Label = &labels
		}
		d, err := alice.GetOrgRunnerDemandWithResponse(ctx, "acme", p)
		want(t, "demand", d, err, 200)
		return *d.JSON200
	}
	all := demand()
	if all.Queued != 2 || len(all.Sets) != 2 || all.Running != 0 {
		t.Fatalf("all demand %+v", all)
	}
	// A runner with linux:docker://..., big and more could take the first.
	lb := demand("linux:docker://node:24", "big", "extra")
	if lb.Queued != 1 || len(lb.Sets) != 1 || strings.Join(lb.Sets[0].RunsOn, ",") != "big,linux" ||
		!lb.OldestQueuedAt.Equal(fixture.Now) || lb.Runners.Idle+lb.Runners.Offline != 0 {
		t.Fatalf("linux,big demand %+v", lb)
	}
	if d := demand("linux"); d.Queued != 0 {
		t.Fatalf("linux alone could take %d", d.Queued)
	}

	// A just-in-time runner: no registration token, its config this once.
	jr, err := alice.CreateOrgJitRunnerWithResponse(ctx, "acme", body)
	want(t, "a jit runner", jr, err, 201)
	j := jr.JSON201
	if j.Runner.Jit == nil || !*j.Runner.Jit || !j.Runner.Ephemeral || j.Url == "" || !j.StartBy.Equal(fixture.Now.Add(10*time.Minute)) ||
		strings.Join(j.Runner.Labels, ",") != "linux,big" {
		t.Fatalf("jit runner %+v", j)
	}
	raw, err := base64.StdEncoding.DecodeString(j.EncodedJitConfig)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		UUID, Token, Address string
		Labels               []string
		Ephemeral            bool
	}
	if err := json.Unmarshal(raw, &cfg); err != nil || cfg.UUID != j.Uuid.String() || cfg.Token != j.Token ||
		cfg.Address != j.Url || !cfg.Ephemeral || cfg.Labels[0] != "linux:docker://node:24" {
		t.Fatalf("jit config %s: %v", raw, err)
	}
	if d := demand("linux", "big"); d.Runners.Offline != 1 || d.Runners.Unstarted != 1 {
		t.Fatalf("an unstarted runner %+v", d.Runners)
	}
	audited := false
	for _, e := range h.srv.Audit(t) {
		audited = audited || e.Event == "runner.jit.created" && e.Resource == "runner:"+strconv.FormatInt(j.Runner.Id, 10)
	}
	if !audited {
		t.Fatal("the jit runner wasn't audited")
	}

	// It declares other labels: they stay pinned, and it takes the job.
	dr := connect.NewRequest(&runnerv1.DeclareRequest{Version: "v13", Labels: []string{"gpu"}})
	dr.Header().Set("x-runner-uuid", j.Uuid.String())
	dr.Header().Set("x-runner-token", j.Token)
	if _, err := rc.Declare(ctx, dr); err != nil {
		t.Fatal(err)
	}
	ft, err := fetch(j.Uuid.String(), j.Token)
	if err != nil || ft.Msg.Task == nil || ft.Msg.Task.Context.GetFields()["job"].GetStringValue() != "big" {
		t.Fatalf("the jit runner's task: %v %+v", err, ft)
	}
	d := demand("linux", "big")
	if d.Queued != 0 || d.Running != 1 || d.Runners.Active != 1 || d.Runners.Unstarted != 0 {
		t.Fatalf("after the take %+v", d)
	}

	// Scaling down: a busy runner isn't removed, an idle one is.
	busy, err := alice.DeleteOrgRunnerWithResponse(ctx, "acme", j.Runner.Id, &client.DeleteOrgRunnerParams{IfIdle: ptr(true)})
	want(t, "remove a busy runner if idle", busy, err, 409)
	idle, err := alice.CreateOrgJitRunnerWithResponse(ctx, "acme", client.CreateJitRunner{Name: "scale-2", Labels: []string{"linux"}, StartWithin: ptr(60)})
	want(t, "a second jit runner", idle, err, 201)
	rm, err := alice.DeleteOrgRunnerWithResponse(ctx, "acme", idle.JSON201.Runner.Id, &client.DeleteOrgRunnerParams{IfIdle: ptr(true)})
	want(t, "remove an idle runner", rm, err, 204)
	again, err := alice.DeleteOrgRunnerWithResponse(ctx, "acme", idle.JSON201.Runner.Id, &client.DeleteOrgRunnerParams{IfIdle: ptr(true)})
	want(t, "remove it again", again, err, 404)

	// One that starts after its start_by is refused.
	late, err := alice.CreateOrgJitRunnerWithResponse(ctx, "acme", client.CreateJitRunner{Name: "scale-3", Labels: []string{"linux"}, StartWithin: ptr(60)})
	want(t, "a third jit runner", late, err, 201)
	mu.Lock()
	clock = clock.Add(2 * time.Minute)
	mu.Unlock()
	if _, err := fetch(late.JSON201.Uuid.String(), late.JSON201.Token); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("a late jit runner fetched: %v", err)
	}
	// The one that started in time still reports.
	if _, err := fetch(j.Uuid.String(), j.Token); err != nil {
		t.Fatalf("the started runner after its start_by: %v", err)
	}
}
