package server_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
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
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
	"github.com/hyperspike/hagane/internal/store"
)

// TestScalerTokenRotation: a scaler's bot token rotates itself by the
// scope's runners permission. The old token overlaps for an hour, or until
// the new one revokes it (audited); a rotation never picked up can be done
// again, and once the new token is used the old one can't rotate.
func TestScalerTokenRotation(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	clock := fixture.Now
	now := func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	advance := func(d time.Duration) { mu.Lock(); clock = clock.Add(d); mu.Unlock() }
	s := servertest.NewWith(t, server.NewFakeGit(fixture.Now, fixture.Branches, fixture.RepoWidgets, fixture.RepoSite,
		fixture.RepoHandbook), now)
	ts := httptest.NewServer(checkPerms(t, s.DB, newConformance(t).wrap(server.New(s.Server))))
	t.Cleanup(ts.Close)
	h := &harness{t: t, srv: s, ts: ts}
	alice := h.as(fixture.TokenAlice)

	// The scaler: an org bot that owns the org, with a token for runners.
	bt, err := alice.CreateBotWithResponse(ctx, "acme", client.CreateBot{Login: "scaler"})
	want(t, "a bot", bt, err, 201)
	sm, err := alice.SetOrgMemberWithResponse(ctx, "acme", "scaler", client.SetOrgMember{Role: ptr("owner")})
	want(t, "it owns the org", sm, err, 200)
	tr, err := alice.CreateBotTokenWithResponse(ctx, "acme", "scaler", client.CreateWorkloadToken{Name: ptr("scaler"),
		Scopes: &[]string{"org:runners"}, ExpiresIn: ptr(7 * 24 * 3600)})
	want(t, "its token", tr, err, 201)
	t0 := tr.JSON201.Token

	demand := func(token string) int {
		t.Helper()
		d, err := h.as(token).GetOrgRunnerDemandWithResponse(ctx, "acme", nil)
		if err != nil {
			t.Fatal(err)
		}
		return d.StatusCode()
	}
	rotate := func(token string) *client.RotateOrgScalerTokenResponse {
		t.Helper()
		r, err := h.as(token).RotateOrgScalerTokenWithResponse(ctx, "acme", client.RotateScalerToken{})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	// Who may: the runners permission, and only a bot's token.
	want(t, "bob rotates", rotate(fixture.TokenBob), nil, 403)
	want(t, "an agent rotates", rotate(fixture.TokenAgentBob), nil, 403)
	if r := rotate(fixture.TokenAlice); r.StatusCode() != 409 || !strings.Contains(string(r.Body), "not_rotatable") {
		t.Fatalf("alice's own token rotates: %d %s", r.StatusCode(), r.Body)
	}

	// The first rotation: the same lifetime, permissions and name; the old
	// token overlaps for an hour.
	r1 := rotate(t0)
	want(t, "rotate", r1, nil, 201)
	n1 := r1.JSON201
	if n1.Name != "scaler" || !n1.ExpiresAt.Equal(fixture.Now.Add(7*24*time.Hour)) ||
		!n1.PreviousExpiresAt.Equal(fixture.Now.Add(time.Hour)) || n1.Permissions == nil || !slices.Equal(*n1.Permissions, []string{"org.runners.write"}) ||
		n1.PreviousId != tr.JSON201.Id || n1.ReplacedId != nil || n1.Token == t0 {
		t.Fatalf("rotated %+v", n1)
	}
	if demand(t0) != 200 {
		t.Fatal("the old token stopped during its overlap")
	}

	// The scaler crashed before storing it: rotating from the old token
	// again replaces the unused one.
	r2 := rotate(t0)
	want(t, "rotate again from the old token", r2, nil, 201)
	n2 := r2.JSON201
	if n2.ReplacedId == nil || *n2.ReplacedId != n1.Id || n2.PreviousId != tr.JSON201.Id ||
		!n2.ExpiresAt.Equal(fixture.Now.Add(7*24*time.Hour)) {
		t.Fatalf("second rotation %+v", n2)
	}
	if c := demand(n1.Token); c != 401 {
		t.Fatalf("the replaced token: %d", c)
	}
	// Used, its successor makes the old token unable to rotate.
	if demand(n2.Token) != 200 {
		t.Fatal("the new token")
	}
	if r := rotate(t0); r.StatusCode() != 409 || !strings.Contains(string(r.Body), "superseded") {
		t.Fatalf("rotating a superseded token: %d %s", r.StatusCode(), r.Body)
	}

	// The scaler stored it: it revokes the old one, which is audited.
	rv, err := h.as(n2.Token).RevokeOrgScalerPreviousTokenWithResponse(ctx, "acme")
	want(t, "revoke the previous token", rv, err, 204)
	if c := demand(t0); c != 401 {
		t.Fatalf("the revoked token: %d", c)
	}
	rv, err = h.as(n2.Token).RevokeOrgScalerPreviousTokenWithResponse(ctx, "acme")
	want(t, "revoke it again", rv, err, 404)
	var rotated, revoked bool
	for _, e := range h.srv.Audit(t) {
		rotated = rotated || e.Event == "runner.scaler.token.rotated" && e.Detail["token_id"] == n2.Id.String() &&
			e.Detail["replaced_token_id"] == n1.Id.String()
		revoked = revoked || e.Event == "runner.scaler.token.revoked" && e.Detail["token_id"] == tr.JSON201.Id.String() &&
			e.Actor == "scaler"
	}
	if !rotated || !revoked {
		t.Fatalf("audited: rotated %v, revoked %v", rotated, revoked)
	}

	// Left alone, the old token stops when its hour is up.
	r3 := rotate(n2.Token)
	want(t, "rotate the new token", r3, nil, 201)
	advance(time.Hour + time.Minute)
	if c := demand(n2.Token); c != 401 {
		t.Fatalf("the old token after its overlap: %d", c)
	}
	n3 := r3.JSON201
	if d, err := h.as(n3.Token).GetOrgRunnerDemandWithResponse(ctx, "acme", nil); err != nil || d.StatusCode() != 200 {
		t.Fatalf("the newest token: %v %d %s (%+v)", err, d.StatusCode(), d.Body, n3)
	}

	// expires_in is cut to the token policies and a bot's 30 days.
	r4, err := h.as(n3.Token).RotateOrgScalerTokenWithResponse(ctx, "acme", client.RotateScalerToken{ExpiresIn: ptr(90 * 24 * 3600)})
	want(t, "rotate for 90 days", r4, err, 201)
	if !r4.JSON201.ExpiresAt.Equal(now().Add(30 * 24 * time.Hour)) {
		t.Fatalf("90 days became %v", r4.JSON201.ExpiresAt.Sub(now()))
	}
	tp, err := h.ui(fixture.SessionAlice).SetOrgTokenPolicyWithResponse(ctx, "acme", client.SetTokenPolicy{MaxLifetimeDays: ptr(10), BotsAndAgents: ptr(true)})
	if err != nil || tp.StatusCode() != 200 {
		t.Fatalf("token policy %v %s", err, tp.Body)
	}
	// The 30-day token breaks the policy now; rotate from one made within.
	tr, err = h.ui(fixture.SessionAlice).CreateBotTokenWithResponse(ctx, "acme", "scaler", client.CreateWorkloadToken{Name: ptr("scaler"),
		Scopes: &[]string{"org:runners"}, ExpiresIn: ptr(9 * 24 * 3600)})
	want(t, "a token within the policy", tr, err, 201)
	r5, err := h.as(tr.JSON201.Token).RotateOrgScalerTokenWithResponse(ctx, "acme", client.RotateScalerToken{ExpiresIn: ptr(20 * 24 * 3600)})
	want(t, "rotate for 20 days under a 10-day policy", r5, err, 201)
	if !r5.JSON201.ExpiresAt.Equal(now().Add(10 * 24 * time.Hour)) {
		t.Fatalf("20 days under the policy became %v", r5.JSON201.ExpiresAt.Sub(now()))
	}

	// At a repo, by its runners permission: a repo:runners token. The
	// org:runners one doesn't reach the repo.
	rr, err := h.as(r5.JSON201.Token).RotateRepoScalerTokenWithResponse(ctx, "acme", "widgets", client.RotateScalerToken{})
	want(t, "an org:runners token at a repo", rr, err, 404)
	rt, err := h.ui(fixture.SessionAlice).CreateBotTokenWithResponse(ctx, "acme", "scaler", client.CreateWorkloadToken{
		Name: ptr("repo-scaler"), Scopes: &[]string{"repo:runners"}, Repositories: &[]string{"widgets"}, ExpiresIn: ptr(24 * 3600)})
	want(t, "a repo:runners token", rt, err, 201)
	rr, err = h.as(rt.JSON201.Token).RotateRepoScalerTokenWithResponse(ctx, "acme", "widgets", client.RotateScalerToken{})
	want(t, "rotate at a repo", rr, err, 201)
	rp, err := h.as(rr.JSON201.Token).RevokeRepoScalerPreviousTokenWithResponse(ctx, "acme", "widgets")
	want(t, "revoke the previous at a repo", rp, err, 204)
}

// TestRunnerDemandSplit: registered scale sets whose labels overlap split the demand,
// each job counted once, for the most specific: a repo's before an org's,
// then the fewest labels, then the lowest name. A just-in-time runner still
// takes only jobs its labels fit.
func TestRunnerDemandSplit(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	svc := actions.NewService(&store.Store{Pool: h.srv.DB.App}, actions.Options{URL: h.ts.URL, Now: func() time.Time { return fixture.Now }})

	// gpu+linux first, so it is the oldest; then linux and x64 in widgets,
	// and linux in site.
	enqueue := func(repo string, labels ...string) {
		t.Helper()
		if _, _, err := svc.Enqueue(ctx, actions.Run{Repo: uuid.MustParse(repo), Workflow: ".github/workflows/ci.yml", Name: "ci",
			Event: "push", Ref: "refs/heads/main", Sha: strings.Repeat("a", 40), Source: strings.Repeat("a", 40), Trust: "trusted",
			Jobs: []actions.Job{{Key: strings.Join(labels, "-"), Name: strings.Join(labels, "-"), Class: "standard", RunsOn: labels,
				Payload: []byte("name: x\non: push\njobs: {}\n")}}}); err != nil {
			t.Fatal(err)
		}
	}
	enqueue(fixture.RepoWidgets, "gpu", "linux")
	enqueue(fixture.RepoWidgets, "linux")
	enqueue(fixture.RepoWidgets, "x64")
	enqueue(fixture.RepoSite, "linux")

	// Four scale sets: a, b and d the org's, c widgets'. d has a's labels.
	type set struct {
		name, repo string
		labels     []string
	}
	sets := []set{
		{"ns/a", "", []string{"linux", "x64"}},
		{"ns/b", "", []string{"linux", "gpu", "x64"}},
		{"ns/c", "widgets", []string{"linux", "x64", "big"}},
		{"ns/d", "", []string{"x64", "linux:docker://node:24"}},
	}
	// Each registers, as its own scaler would; none names the others.
	for _, x := range sets {
		body := client.RegisterRunnerScaleSet{Name: x.name, Labels: x.labels}
		if x.repo != "" {
			r, err := alice.RegisterRepoRunnerScaleSetWithResponse(ctx, "acme", x.repo, body)
			want(t, "register "+x.name, r, err, 201)
		} else {
			r, err := alice.RegisterOrgRunnerScaleSetWithResponse(ctx, "acme", body)
			want(t, "register "+x.name, r, err, 201)
		}
	}
	demand := func(i int) client.RunnerDemand {
		t.Helper()
		self := sets[i]
		var d client.RunnerDemand
		if self.repo != "" {
			r, err := alice.GetRepoRunnerDemandWithResponse(ctx, "acme", self.repo,
				&client.GetRepoRunnerDemandParams{ScaleSet: &self.name})
			want(t, "repo demand "+self.name, r, err, 200)
			d = *r.JSON200
		} else {
			r, err := alice.GetOrgRunnerDemandWithResponse(ctx, "acme",
				&client.GetOrgRunnerDemandParams{Label: &self.labels, ScaleSet: &self.name})
			want(t, "org demand "+self.name, r, err, 200)
			d = *r.JSON200
		}
		if d.ScaleSet == nil || d.ScaleSet.Name != self.name || !d.ScaleSet.Live {
			t.Fatalf("%s: the demand's scale set %+v", self.name, d.ScaleSet)
		}
		return d
	}
	// a: linux and x64 in widgets go to c, site's linux is a's (a tie
	// with d, by name). b: only gpu+linux. c: widgets' linux and x64. d:
	// nothing of its own.
	wants := []struct{ queued, ceded int64 }{{1, 2}, {1, 3}, {2, 0}, {0, 3}}
	total := int64(0)
	for i, w := range wants {
		d := demand(i)
		if d.Queued != w.queued || d.Ceded != w.ceded {
			t.Errorf("%s: queued %d ceded %d, want %d and %d (%+v)", sets[i].name, d.Queued, d.Ceded, w.queued, w.ceded, d.Sets)
		}
		total += d.Queued
	}
	if total != 4 {
		t.Fatalf("the four jobs were counted %d times", total)
	}
	// Without a scale set, every job a's labels fit.
	r, err := alice.GetOrgRunnerDemandWithResponse(ctx, "acme", &client.GetOrgRunnerDemandParams{Label: &sets[0].labels})
	want(t, "demand without a scale set", r, err, 200)
	if r.JSON200.Queued != 3 || r.JSON200.Ceded != 0 || r.JSON200.ScaleSet != nil {
		t.Fatalf("without a scale set %+v", r.JSON200)
	}
	// A scale set must be registered, and asked about by its own labels
	// and class.
	r, err = alice.GetOrgRunnerDemandWithResponse(ctx, "acme", &client.GetOrgRunnerDemandParams{ScaleSet: ptr("ns/z")})
	if err != nil || r.StatusCode() != 409 || code(t, r.Body) != "not_registered" {
		t.Fatalf("an unregistered scale set: %v %d %s", err, r.StatusCode(), r.Body)
	}
	r, err = alice.GetOrgRunnerDemandWithResponse(ctx, "acme", &client.GetOrgRunnerDemandParams{ScaleSet: ptr("ns/a"),
		Label: &[]string{"linux"}})
	want(t, "other labels than the scale set's", r, err, 400)
	r, err = alice.GetOrgRunnerDemandWithResponse(ctx, "acme", &client.GetOrgRunnerDemandParams{ScaleSet: ptr("ns/a"),
		Class: ptr(client.RunnerClassParam(client.RunnerAgent))})
	want(t, "another class than the scale set's", r, err, 400)

	// d's just-in-time runner still takes only what its labels fit: not
	// the older gpu job, but widgets' linux one.
	jr, err := alice.CreateOrgJitRunnerWithResponse(ctx, "acme", client.CreateJitRunner{Name: "d-1", Labels: sets[3].labels})
	want(t, "d's runner", jr, err, 201)
	mux := http.NewServeMux()
	mux.Handle(actions.Prefix+"/", svc.Handler())
	rs := httptest.NewServer(mux)
	t.Cleanup(rs.Close)
	rc := runnerv1connect.NewRunnerServiceClient(rs.Client(), rs.URL+actions.Prefix)
	fr := connect.NewRequest(&runnerv1.FetchTaskRequest{})
	fr.Header().Set("x-runner-uuid", jr.JSON201.Uuid.String())
	fr.Header().Set("x-runner-token", jr.JSON201.Token)
	ft, err := rc.FetchTask(ctx, fr)
	if err != nil || ft.Msg.Task == nil || ft.Msg.Task.Context.GetFields()["job"].GetStringValue() != "linux" {
		t.Fatalf("d's runner took %v %+v", err, ft)
	}
}
