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
	wrong, err := alice.DeleteRepoRunnerWithResponse(ctx, "acme", "widgets", lo.JSON200.Items[0].Id)
	want(t, "the org's runner through the repo", wrong, err, 404)
	del, err := alice.DeleteRepoRunnerWithResponse(ctx, "acme", "widgets", repoRunner.Id)
	want(t, "remove", del, err, 204)
	req := connect.NewRequest(&runnerv1.FetchTaskRequest{})
	req.Header().Set("x-runner-uuid", repoRunner.Uuid)
	req.Header().Set("x-runner-token", repoRunner.Token)
	if _, err := rc.FetchTask(ctx, req); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("a removed runner fetched: %v", err)
	}
}
