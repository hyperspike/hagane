package server_test

import (
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/maintenance"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
	"github.com/hyperspike/hagane/internal/store"
)

// scaleSetHarness is a harness with a clock the test moves, two scalers
// (bots owning acme, as two clusters' operators would be) and a service to
// queue jobs and keep house with.
type scaleSetHarness struct {
	*harness
	svc     *actions.Service
	advance func(time.Duration)
	now     func() time.Time
	one     string // scaler's token
	two     string // scaler-two's
}

func newScaleSetHarness(t *testing.T) *scaleSetHarness {
	t.Helper()
	var mu sync.Mutex
	clock := fixture.Now
	now := func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	s := servertest.NewWith(t, server.NewFakeGit(fixture.Now, fixture.Branches, fixture.RepoWidgets, fixture.RepoSite,
		fixture.RepoHandbook), now)
	ts := httptest.NewServer(checkPerms(t, s.DB, newConformance(t).wrap(server.New(s.Server))))
	t.Cleanup(ts.Close)
	h := &scaleSetHarness{harness: &harness{t: t, srv: s, ts: ts}, now: now,
		advance: func(d time.Duration) { mu.Lock(); clock = clock.Add(d); mu.Unlock() }}
	h.svc = actions.NewService(&store.Store{Pool: s.DB.App}, actions.Options{URL: ts.URL, Now: now})
	alice := h.as(fixture.TokenAlice)
	bot := func(login string) string {
		bt, err := alice.CreateBotWithResponse(ctx, "acme", client.CreateBot{Login: login})
		want(t, "a bot", bt, err, 201)
		sm, err := alice.SetOrgMemberWithResponse(ctx, "acme", login, client.SetOrgMember{Role: ptr("owner")})
		want(t, "it owns the org", sm, err, 200)
		tr, err := alice.CreateBotTokenWithResponse(ctx, "acme", login, client.CreateWorkloadToken{Name: ptr(login),
			Scopes: &[]string{"org:runners"}, ExpiresIn: ptr(7 * 24 * 3600)})
		want(t, "its token", tr, err, 201)
		return tr.JSON201.Token
	}
	h.one, h.two = bot("scaler"), bot("scaler-two")
	return h
}

func (h *scaleSetHarness) enqueue(repo string, labels ...string) {
	h.t.Helper()
	if _, _, err := h.svc.Enqueue(ctx, actions.Run{Repo: uuid.MustParse(repo), Workflow: ".github/workflows/ci.yml", Name: "ci",
		Event: "push", Ref: "refs/heads/main", Sha: strings.Repeat("a", 40), Source: strings.Repeat("a", 40), Trust: "trusted",
		Jobs: []actions.Job{{Key: strings.Join(labels, "-"), Name: strings.Join(labels, "-"), Class: "standard", RunsOn: labels,
			Payload: []byte("name: x\non: push\njobs: {}\n")}}}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *scaleSetHarness) register(token, name string, labels ...string) *client.RegisterOrgRunnerScaleSetResponse {
	h.t.Helper()
	r, err := h.as(token).RegisterOrgRunnerScaleSetWithResponse(ctx, "acme", client.RegisterRunnerScaleSet{Name: name, Labels: labels})
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

func (h *scaleSetHarness) heartbeat(token string, id int64) *client.HeartbeatOrgRunnerScaleSetResponse {
	h.t.Helper()
	r, err := h.as(token).HeartbeatOrgRunnerScaleSetWithResponse(ctx, "acme", id, client.RunnerScaleSetHeartbeat{})
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

func (h *scaleSetHarness) demand(token, name string) client.RunnerDemand {
	h.t.Helper()
	r, err := h.as(token).GetOrgRunnerDemandWithResponse(ctx, "acme", &client.GetOrgRunnerDemandParams{ScaleSet: &name})
	want(h.t, "demand of "+name, r, err, 200)
	return *r.JSON200
}

func (h *scaleSetHarness) audited(event string, match func(map[string]any) bool) int {
	n := 0
	for _, e := range h.srv.Audit(h.t) {
		if e.Event == event && (match == nil || match(e.Detail)) {
			n++
		}
	}
	return n
}

// TestRunnerScaleSetRegistry: scale sets registered by two scalers that
// don't know of each other split the demand. A name is held by the
// credential that registered it (or a token rotated from it) while its
// lease is live; once the lease runs out the scale set isn't counted, by
// the others or itself, and another credential may take the name over.
// Admins see and remove them; housekeeping removes one a week after its
// lease ran out.
func TestRunnerScaleSetRegistry(t *testing.T) {
	t.Parallel()
	h := newScaleSetHarness(t)
	alice := h.as(fixture.TokenAlice)
	h.enqueue(fixture.RepoWidgets, "linux")

	// The first cluster's scale set, and its renewals and updates.
	r := h.register(h.one, "ns/a", "linux:docker://node:24", "x64")
	want(t, "register ns/a", r, nil, 201)
	a := r.JSON201
	if a.Scope != client.ScaleSetScopeOrg || a.Manager != "scaler" || !a.Live || !a.ManagedByYou || a.LeaseSeconds != 120 ||
		strings.Join(a.Labels, ",") != "linux,x64" || !a.LeaseExpiresAt.Equal(fixture.Now.Add(2*time.Minute)) {
		t.Fatalf("registered %+v", a)
	}
	want(t, "register it again", h.register(h.one, "ns/a", "x64", "linux"), nil, 200)
	if n := h.audited("runner.scaleset.registered", nil); n != 1 {
		t.Fatalf("a renewal is audited: %d records", n)
	}
	// Bob can't, nor see them.
	if r, err := h.as(fixture.TokenBob).ListOrgRunnerScaleSetsWithResponse(ctx, "acme"); err != nil || r.StatusCode() != 403 {
		t.Fatalf("bob lists: %v %d", err, r.StatusCode())
	}
	want(t, "bob registers", h.register(fixture.TokenBob, "ns/bob", "linux"), nil, 403)

	// The second cluster can't take the name while its lease is live, nor
	// renew it.
	if r := h.register(h.two, "ns/a", "linux"); r.StatusCode() != 409 || code(t, r.Body) != "taken" {
		t.Fatalf("another credential takes a live name: %d %s", r.StatusCode(), r.Body)
	}
	if r := h.heartbeat(h.two, a.Id); r.StatusCode() != 409 || code(t, r.Body) != "not_manager" {
		t.Fatalf("another credential's heartbeat: %d %s", r.StatusCode(), r.Body)
	}
	// It registers its own, with fewer labels, so the linux job is its.
	r = h.register(h.two, "other/b", "linux")
	want(t, "register other/b", r, nil, 201)
	b := r.JSON201
	if d := h.demand(h.one, "ns/a"); d.Queued != 0 || d.Ceded != 1 {
		t.Fatalf("ns/a's demand %+v", d)
	}
	if d := h.demand(h.two, "other/b"); d.Queued != 1 || d.Ceded != 0 {
		t.Fatalf("other/b's demand %+v", d)
	}
	// Neither may read the other's share.
	if r, err := h.as(h.two).GetOrgRunnerDemandWithResponse(ctx, "acme", &client.GetOrgRunnerDemandParams{ScaleSet: ptr("ns/a")}); err != nil ||
		r.StatusCode() != 409 || code(t, r.Body) != "not_manager" {
		t.Fatalf("another's share: %v %d %s", err, r.StatusCode(), r.Body)
	}

	// A rotated token manages what its predecessor did.
	rt, err := h.as(h.one).RotateOrgScalerTokenWithResponse(ctx, "acme", client.RotateScalerToken{})
	want(t, "rotate", rt, err, 201)
	one := rt.JSON201.Token
	want(t, "the rotated token's heartbeat", h.heartbeat(one, a.Id), nil, 200)
	if r := h.heartbeat(h.one, a.Id); r.StatusCode() != 409 {
		t.Fatalf("the old token's heartbeat once the new one took over: %d %s", r.StatusCode(), r.Body)
	}

	// other/b's scaler goes quiet: its lease runs out, and its job goes back
	// to ns/a. Asking for itself, it is counted nothing.
	h.advance(90 * time.Second)
	want(t, "ns/a's heartbeat", h.heartbeat(one, a.Id), nil, 200)
	h.advance(time.Minute)
	if d := h.demand(one, "ns/a"); d.Queued != 1 || d.Ceded != 0 {
		t.Fatalf("ns/a once other/b's lease ran out %+v", d)
	}
	if d := h.demand(h.two, "other/b"); d.Queued != 0 || d.Ceded != 1 || d.ScaleSet == nil || d.ScaleSet.Live {
		t.Fatalf("other/b's own demand once its lease ran out %+v", d)
	}
	ls, err := alice.ListOrgRunnerScaleSetsWithResponse(ctx, "acme")
	want(t, "list", ls, err, 200)
	if len(ls.JSON200.Items) != 2 || ls.JSON200.Items[0].Name != "ns/a" || !ls.JSON200.Items[0].Live ||
		ls.JSON200.Items[1].Live || ls.JSON200.Items[0].ManagedByYou || ls.JSON200.Items[1].Manager != "scaler-two" {
		t.Fatalf("listed %+v", ls.JSON200.Items)
	}
	// It comes back: the lease resumes, which is audited, and the job is its.
	want(t, "other/b resumes", h.heartbeat(h.two, b.Id), nil, 200)
	if n := h.audited("runner.scaleset.resumed", func(d map[string]any) bool { return d["name"] == "other/b" }); n != 1 {
		t.Fatalf("resumed: %d records", n)
	}
	if d := h.demand(one, "ns/a"); d.Queued != 0 || d.Ceded != 1 {
		t.Fatalf("ns/a once other/b resumed %+v", d)
	}

	// ns/a's lease runs out, and the second cluster takes the name over.
	h.advance(3 * time.Minute)
	r = h.register(h.two, "ns/a", "linux", "x64", "arm")
	want(t, "take ns/a over", r, nil, 200)
	if r.JSON200.Manager != "scaler-two" || r.JSON200.Id != a.Id || len(r.JSON200.Labels) != 3 {
		t.Fatalf("taken over %+v", r.JSON200)
	}
	if n := h.audited("runner.scaleset.registered", func(d map[string]any) bool {
		return d["outcome"] == "taken_over" && d["previous_manager"] != nil
	}); n != 1 {
		t.Fatalf("taken over: %d records", n)
	}
	if r := h.heartbeat(one, a.Id); r.StatusCode() != 409 {
		t.Fatalf("the first cluster's heartbeat after the takeover: %d", r.StatusCode())
	}

	// An admin removes one whose scaler is gone; a scaler deregisters its own.
	d, err := alice.DeleteOrgRunnerScaleSetWithResponse(ctx, "acme", b.Id)
	want(t, "an admin removes other/b", d, err, 204)
	d, err = h.as(h.two).DeleteOrgRunnerScaleSetWithResponse(ctx, "acme", a.Id)
	want(t, "its scaler deregisters ns/a", d, err, 204)
	d, err = alice.DeleteOrgRunnerScaleSetWithResponse(ctx, "acme", a.Id)
	want(t, "remove it again", d, err, 404)
	if h.audited("runner.scaleset.deleted", func(d map[string]any) bool { return d["deregistered"] == false }) != 1 ||
		h.audited("runner.scaleset.deleted", func(d map[string]any) bool { return d["deregistered"] == true }) != 1 {
		t.Fatal("removals audited")
	}
	if r := h.heartbeat(h.two, a.Id); r.StatusCode() != 404 {
		t.Fatalf("a removed scale set's heartbeat: %d", r.StatusCode())
	}

	// Housekeeping removes one a week after its lease ran out, not sooner.
	r = h.register(h.one, "ns/gone", "linux")
	want(t, "register ns/gone", r, nil, 201)
	h.advance(6 * 24 * time.Hour)
	if _, err := h.svc.Housekeep(ctx); err != nil {
		t.Fatal(err)
	}
	if ls, _ := alice.ListOrgRunnerScaleSetsWithResponse(ctx, "acme"); ls.JSON200 == nil || len(ls.JSON200.Items) != 1 {
		t.Fatalf("after 6 days %s", ls.Body)
	}
	h.advance(2 * 24 * time.Hour)
	if _, err := h.svc.Housekeep(ctx); err != nil {
		t.Fatal(err)
	}
	if ls, _ := alice.ListOrgRunnerScaleSetsWithResponse(ctx, "acme"); ls.JSON200 == nil || len(ls.JSON200.Items) != 0 {
		t.Fatalf("after 8 days %s", ls.Body)
	}

	// A repo's scale set, at the repo.
	rr, err := alice.RegisterRepoRunnerScaleSetWithResponse(ctx, "acme", "widgets", client.RegisterRunnerScaleSet{
		Name: "ns/w", Labels: []string{"linux"}, LeaseSeconds: ptr(600)})
	want(t, "a repo's scale set", rr, err, 201)
	if rr.JSON201.Scope != client.ScaleSetScopeRepo || rr.JSON201.LeaseSeconds != 600 {
		t.Fatalf("a repo's %+v", rr.JSON201)
	}
	rl, err := alice.ListRepoRunnerScaleSetsWithResponse(ctx, "acme", "widgets")
	want(t, "list the repo's", rl, err, 200)
	hb, err := alice.HeartbeatRepoRunnerScaleSetWithResponse(ctx, "acme", "widgets", rr.JSON201.Id,
		client.RunnerScaleSetHeartbeat{LeaseSeconds: ptr(10)})
	want(t, "too short a lease", hb, err, 400)
	rd, err := alice.DeleteRepoRunnerScaleSetWithResponse(ctx, "acme", "widgets", rr.JSON201.Id)
	want(t, "remove the repo's", rd, err, 204)
	if len(rl.JSON200.Items) != 1 {
		t.Fatalf("the repo's list %+v", rl.JSON200)
	}
}

// TestRunnerScaleSetLeaseInMaintenance: heartbeats go on while draining,
// and while read-only they're answered without writing: a lease live when
// writes stopped holds through the window and for a lease after it, so
// the split doesn't change because of it.
func TestRunnerScaleSetLeaseInMaintenance(t *testing.T) {
	t.Parallel()
	h := newScaleSetHarness(t)
	h.enqueue(fixture.RepoWidgets, "linux")
	r := h.register(h.one, "ns/a", "linux", "x64")
	want(t, "register ns/a", r, nil, 201)
	a := r.JSON201
	r = h.register(h.two, "other/b", "linux")
	want(t, "register other/b", r, nil, 201)
	b := r.JSON201

	// Draining: heartbeats are written, registering isn't.
	h.srv.SetMaintenance(maintenance.Fixed(maintenance.State{Mode: maintenance.Draining, Source: maintenance.FromOperator,
		StartedAt: h.now(), DrainUntil: h.now().Add(time.Minute)}))
	h.advance(30 * time.Second)
	hb := h.heartbeat(h.two, b.Id)
	want(t, "a heartbeat while draining", hb, nil, 200)
	if hb.JSON200.LeaseFrozen || !hb.JSON200.LeaseExpiresAt.Equal(h.now().Add(2*time.Minute)) {
		t.Fatalf("draining heartbeat %+v", hb.JSON200)
	}
	if r := h.register(h.two, "other/c", "linux"); r.StatusCode() != 503 {
		t.Fatalf("registering while draining: %d", r.StatusCode())
	}

	// Read-only: answered, not written, and the lease holds however long.
	start := h.now()
	h.srv.SetMaintenance(maintenance.Fixed(maintenance.State{Mode: maintenance.ReadOnly, Source: maintenance.FromOperator,
		StartedAt: start}))
	for range 4 {
		h.advance(time.Minute)
		hb = h.heartbeat(h.two, b.Id)
		want(t, "a heartbeat while read-only", hb, nil, 200)
		if !hb.JSON200.LeaseFrozen || !hb.JSON200.Live || !hb.JSON200.LeaseExpiresAt.Equal(start.Add(2*time.Minute)) {
			t.Fatalf("read-only heartbeat %+v", hb.JSON200)
		}
	}
	if r := h.heartbeat(h.one, b.Id); r.StatusCode() != 409 {
		t.Fatalf("another's heartbeat while read-only: %d", r.StatusCode())
	}
	if d := h.demand(h.one, "ns/a"); d.Ceded != 1 || d.Queued != 0 {
		t.Fatalf("ns/a's demand in the window %+v", d)
	}
	if h.audited("runner.scaleset.resumed", nil) != 0 {
		t.Fatal("a heartbeat in the window resumed a lease")
	}

	// Writes resume. Leases hold for a lease more, so other/b keeps its
	// job though its heartbeat isn't written yet.
	h.srv.SetMaintenance(nil)
	h.advance(time.Minute)
	if d := h.demand(h.one, "ns/a"); d.Ceded != 1 || d.Queued != 0 {
		t.Fatalf("ns/a's demand just after the window %+v", d)
	}
	// A lease after writes came back, neither has heartbeated: both have
	// run out, and other/b is counted nothing.
	h.advance(3 * time.Minute)
	if d := h.demand(h.two, "other/b"); d.Queued != 0 || d.ScaleSet == nil || d.ScaleSet.Live {
		t.Fatalf("other/b's demand a lease after the window %+v", d)
	}
	want(t, "ns/a heartbeats", h.heartbeat(h.one, a.Id), nil, 200)
	if d := h.demand(h.one, "ns/a"); d.Ceded != 0 || d.Queued != 1 {
		t.Fatalf("ns/a's demand once other/b is gone %+v", d)
	}
}

// A scaler on SPIFFE sends a new JWT-SVID every few minutes, each a
// credential of its own: the scale set its first SVID registered stays its
// own, while another bot's SVID, or the bot's token, still can't take it.
func TestRunnerScaleSetSVIDs(t *testing.T) {
	t.Parallel()
	h := newScaleSetHarness(t)
	alice := h.as(fixture.TokenAlice)
	k1 := newSigner(t, "k1")
	trust(t, h.harness, "acme.example", k1)
	bind := func(login, id string) {
		r, err := alice.CreateBotWithResponse(ctx, "acme", client.CreateBot{Login: login, SpiffeId: ptr(id),
			SpiffeScopes: &[]string{"org:runners"}})
		want(t, "bot "+login, r, err, 201)
		sm, err := alice.SetOrgMemberWithResponse(ctx, "acme", login, client.SetOrgMember{Role: ptr("owner")})
		want(t, login+" owns the org", sm, err, 200)
	}
	const id, other = "spiffe://acme.example/scaleset/a", "spiffe://acme.example/scaleset/b"
	bind("scaler-svid", id)
	bind("scaler-other", other)
	exp := fixture.Now.Add(5 * time.Minute)
	first, second := k1.svid(t, id, servertest.SPIFFEAudience, exp), k1.svid(t, id, servertest.SPIFFEAudience, exp.Add(time.Minute))

	r := h.register(first, "k8s/a", "linux")
	want(t, "register with the first SVID", r, nil, 201)
	sid := r.JSON201.Id
	want(t, "the next SVID's heartbeat", h.heartbeat(second, sid), nil, 200)
	want(t, "the next SVID registers it again", h.register(second, "k8s/a", "linux"), nil, 200)
	if n := h.audited("runner.scaleset.registered", func(d map[string]any) bool { return d["outcome"] == "taken_over" }); n != 0 {
		t.Fatalf("a new SVID took its own scale set over: %d records", n)
	}
	want(t, "the first SVID, still live", h.heartbeat(first, sid), nil, 200)

	o := k1.svid(t, other, servertest.SPIFFEAudience, exp)
	if r := h.register(o, "k8s/a", "linux"); r.StatusCode() != 409 || code(t, r.Body) != "taken" {
		t.Fatalf("another bot's SVID takes it: %d %s", r.StatusCode(), r.Body)
	}
	if r := h.heartbeat(o, sid); r.StatusCode() != 409 || code(t, r.Body) != "not_manager" {
		t.Fatalf("another bot's SVID heartbeats it: %d %s", r.StatusCode(), r.Body)
	}
	if r := h.heartbeat(h.one, sid); r.StatusCode() != 409 || code(t, r.Body) != "not_manager" {
		t.Fatalf("a token heartbeats it: %d %s", r.StatusCode(), r.Body)
	}
}
