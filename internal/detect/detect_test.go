package detect

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/signals"
)

var ctx = context.Background()

type fakeEnv struct {
	settings map[string]Settings
	exempt   map[uuid.UUID]bool
	creds    map[uuid.UUID]Credential
	known    map[string]bool
	asked    int
}

func (f *fakeEnv) Settings(_ uuid.UUID, rule string) Settings { return f.settings[rule] }
func (f *fakeEnv) Exempt(_, p uuid.UUID) bool                 { return f.exempt[p] }
func (f *fakeEnv) Credential(_ context.Context, id uuid.UUID) (Credential, error) {
	return f.creds[id], nil
}
func (f *fakeEnv) Known(_ context.Context, _ uuid.UUID, _, _ string, _ uuid.UUID, _, value string, _ time.Time) (bool, error) {
	f.asked++
	return f.known[value], nil
}

var (
	ent  = uuid.MustParse("00000000-0000-0000-0000-0000000000e1")
	org  = uuid.MustParse("00000000-0000-0000-0000-0000000000a1")
	bob  = uuid.MustParse("00000000-0000-0000-0000-0000000000b0")
	tok  = uuid.MustParse("00000000-0000-0000-0000-0000000000c0")
	t0   = time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	seq  int64
	none = &fakeEnv{}
)

func sig(class string, at time.Time, mod func(*signals.Signal)) signals.Signal {
	seq++
	p, c, o := bob, tok, org
	g := signals.Signal{ID: seq, At: at, EnterpriseID: ent, OrgID: &o, Class: class, Outcome: signals.Allowed, PrincipalID: &p,
		PrincipalKind: "user", CredentialID: &c, SourceIP: "203.0.113.7", Detail: map[string]any{}}
	if mod != nil {
		mod(&g)
	}
	return g
}

func repo(n int) *uuid.UUID {
	id := uuid.MustParse(fmt.Sprintf("00000000-0000-0000-0000-%012d", n+1000))
	return &id
}

func clone(at time.Time, n int) signals.Signal {
	return sig(signals.GitAccess, at, func(g *signals.Signal) {
		g.CredentialID = nil // gitdb's signals have no credential
		g.RepoID = repo(n)
		g.Detail["kind"] = "clone"
	})
}

func observe(t *testing.T, e *Engine, env Env, gs ...signals.Signal) []Hit {
	t.Helper()
	var out []Hit
	for _, g := range gs {
		hs, err := e.Observe(ctx, env, g, false)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, hs...)
	}
	return out
}

func rules(ids ...string) []Rule {
	var out []Rule
	for _, id := range ids {
		r, ok := Builtin(id)
		if !ok {
			panic(id)
		}
		out = append(out, *r)
	}
	return out
}

func TestRepoFanOut(t *testing.T) {
	e := New(rules("repo-fan-out"))
	var gs []signals.Signal
	for i := range 49 {
		gs = append(gs, clone(t0.Add(time.Duration(i)*time.Second), i))
	}
	// The same repo again, and a ref listing, don't count.
	gs = append(gs, clone(t0.Add(50*time.Second), 0), sig(signals.GitAccess, t0.Add(51*time.Second), func(g *signals.Signal) {
		g.RepoID, g.CredentialID = repo(900), nil
		g.Detail["kind"] = "ls-refs"
	}))
	if hs := observe(t, e, none, gs...); len(hs) != 0 {
		t.Fatalf("49 repos: %d hits", len(hs))
	}
	// The 50th: an archive download, whose signals have no kind.
	hs := observe(t, e, none, sig(signals.ArchiveDownload, t0.Add(52*time.Second), func(g *signals.Signal) { g.RepoID = repo(49) }))
	if len(hs) != 1 {
		t.Fatalf("50th repo: %d hits, want 1 (by principal; the archive's credential has only 1)", len(hs))
	}
	h := hs[0]
	if h.Rule.ID != "repo-fan-out" || h.Count != 50 || h.Threshold != 50 || h.GroupKey != "principal:"+bob.String() ||
		h.Mode != Notify || h.Response != FreezeCredential || h.OrgID == nil || *h.OrgID != org {
		t.Errorf("hit = %+v", h)
	}
	// Every matching signal is evidence: the repeated repo too.
	if len(h.Signals) != 51 || h.Summary["field"] != FieldRepo {
		t.Errorf("evidence: %d signals, summary %v", len(h.Signals), h.Summary)
	}
	// More within the minute: nothing new; a minute on, the count grows.
	if hs := observe(t, e, none, clone(t0.Add(55*time.Second), 50)); len(hs) != 0 {
		t.Errorf("51st within the minute: %d hits", len(hs))
	}
	hs = observe(t, e, none, clone(t0.Add(2*time.Minute), 51))
	if len(hs) != 1 || hs[0].Count != 52 {
		t.Errorf("a minute on: %+v", hs)
	}
}

func TestWindowSlides(t *testing.T) {
	e := New(rules("repo-fan-out"))
	var gs []signals.Signal
	// 60 repos over two hours: never 50 in one, and under 200 in a day.
	for i := range 60 {
		gs = append(gs, clone(t0.Add(time.Duration(i)*2*time.Minute), i))
	}
	if hs := observe(t, e, none, gs...); len(hs) != 0 {
		t.Fatalf("%d hits, want none", len(hs))
	}
}

func TestSettings(t *testing.T) {
	gs := func() []signals.Signal {
		var out []signals.Signal
		for i := range 5 {
			out = append(out, clone(t0.Add(time.Duration(i)*time.Second), i))
		}
		return out
	}
	env := &fakeEnv{settings: map[string]Settings{"repo-fan-out": {Mode: Enforce, Thresholds: []int{5}}}}
	hs := observe(t, New(rules("repo-fan-out")), env, gs()...)
	if len(hs) != 1 || hs[0].Mode != Enforce || hs[0].Threshold != 5 {
		t.Fatalf("threshold 5, enforce: %+v", hs)
	}
	for name, env := range map[string]*fakeEnv{
		"off":      {settings: map[string]Settings{"repo-fan-out": {Mode: Off, Thresholds: []int{5}}}},
		"excluded": {settings: map[string]Settings{"repo-fan-out": {Thresholds: []int{5}, Exclusions: map[uuid.UUID]bool{bob: true}}}},
		"exempt":   {settings: map[string]Settings{"repo-fan-out": {Thresholds: []int{5}}}, exempt: map[uuid.UUID]bool{bob: true}},
	} {
		if hs := observe(t, New(rules("repo-fan-out")), env, gs()...); len(hs) != 0 {
			t.Errorf("%s: %d hits", name, len(hs))
		}
	}
	// A job's token is exempt.
	env = &fakeEnv{settings: map[string]Settings{"refusal-burst": {Thresholds: []int{2}}}, creds: map[uuid.UUID]Credential{tok: {Found: true, Job: true}}}
	refused := func() signals.Signal {
		return sig(signals.APIRefused, t0, func(g *signals.Signal) { g.Outcome = signals.Refused; g.Detail["code"] = "forbidden" })
	}
	if hs := observe(t, New(rules("refusal-burst")), env, refused(), refused(), refused()); len(hs) != 0 {
		t.Errorf("job token: %d hits", len(hs))
	}
}

func TestRefusals(t *testing.T) {
	e := New(rules("refusal-burst", "token-probe"))
	anon := func(code, prefix string) signals.Signal {
		return sig(signals.APIRefused, t0.Add(time.Second), func(g *signals.Signal) {
			g.PrincipalID, g.CredentialID, g.PrincipalKind, g.Outcome = nil, nil, "", signals.Refused
			g.Detail["code"] = code
			if prefix != "" {
				g.Detail["token_sha256_prefix"] = prefix
			}
		})
	}
	var gs []signals.Signal
	for i := range 19 {
		gs = append(gs, anon("unauthenticated", fmt.Sprintf("%08x", i)))
	}
	// Rate limits are no refusal burst, and the same prefix is one token.
	for range 400 {
		gs = append(gs, anon("rate_limited", ""))
	}
	gs = append(gs, anon("unauthenticated", "00000000"))
	if hs := observe(t, e, none, gs...); len(hs) != 0 {
		t.Fatalf("%d hits: %+v", len(hs), hs[0])
	}
	hs := observe(t, e, none, anon("unauthenticated", "ffffffff"))
	if len(hs) != 1 || hs[0].Rule.ID != "token-probe" || hs[0].Response != Throttle || hs[0].GroupKey != "address:203.0.113.7" {
		t.Fatalf("20th token: %+v", hs)
	}
	for range 278 {
		observe(t, e, none, anon("not_found", ""))
	}
	hs = observe(t, e, none, anon("forbidden", ""))
	if len(hs) != 1 || hs[0].Rule.ID != "refusal-burst" || hs[0].Response != Throttle || hs[0].Limit != 1 {
		t.Fatalf("300th refusal: %+v", hs)
	}
}

func TestFirstSeen(t *testing.T) {
	use := func(at time.Time, asn int64, tags ...string) signals.Signal {
		return sig(signals.CredentialUse, at, func(g *signals.Signal) {
			g.ASN = asn
			g.Detail["network"], g.Detail["credential_kind"] = "203.0.113.0/24", "token"
			if len(tags) > 0 {
				g.Detail["network_tags"] = tags
			}
		})
	}
	// Learning: a token a day old says nothing.
	env := &fakeEnv{creds: map[uuid.UUID]Credential{tok: {Found: true, Kind: "token", Created: t0.Add(-24 * time.Hour)}}}
	if hs := observe(t, New(rules("new-network")), env, use(t0, 64500)); len(hs) != 0 {
		t.Fatalf("learning: %d hits", len(hs))
	}
	env.creds[tok] = Credential{Found: true, Kind: "token", Created: t0.Add(-30 * 24 * time.Hour)}
	env.known = map[string]bool{"AS64501": true}
	e := New(rules("new-network", "hosting-asn"))
	hs := observe(t, e, env, use(t0, 64501), use(t0, 64500))
	if len(hs) != 1 || hs[0].Rule.ID != "new-network" || hs[0].Summary["baseline"] != "AS64500" || hs[0].GroupKey != "credential:"+tok.String() {
		t.Fatalf("new network: %+v", hs)
	}
	// Once raised, the value isn't asked about again.
	asked := env.asked
	if hs := observe(t, e, env, use(t0.Add(time.Hour), 64500)); len(hs) != 0 || env.asked != asked {
		t.Errorf("again: %d hits, %d more lookups", len(hs), env.asked-asked)
	}
	// A hosting network: both rules.
	hs = observe(t, e, env, use(t0.Add(2*time.Hour), 16509, "hosting"))
	if len(hs) != 2 {
		t.Fatalf("hosting: %+v", hs)
	}
	// No ASN: the network is the value.
	hs = observe(t, e, env, use(t0.Add(3*time.Hour), 0))
	if len(hs) != 1 || hs[0].Summary["value"] != "203.0.113.0/24" {
		t.Errorf("by network: %+v", hs)
	}
}

func TestDormant(t *testing.T) {
	e := New(rules("dormant-credential"))
	use := func(days any) signals.Signal {
		return sig(signals.CredentialUse, t0, func(g *signals.Signal) { g.Detail["dormant_days"] = days })
	}
	if hs := observe(t, e, none, use(10), sig(signals.CredentialUse, t0, nil)); len(hs) != 0 {
		t.Fatalf("%d hits", len(hs))
	}
	if hs := observe(t, e, none, use(float64(45))); len(hs) != 1 {
		t.Fatalf("45 days: %d hits", len(hs))
	}
}

func TestSequences(t *testing.T) {
	e := New(rules("create-then-publicise", "credential-after-risk", "bulk-publicise"))
	created := func(at time.Time, n int) signals.Signal {
		return sig(signals.RepoCreated, at, func(g *signals.Signal) { g.RepoID = repo(n) })
	}
	exposed := func(at time.Time, n int, how string) signals.Signal {
		return sig(signals.RepoExposed, at, func(g *signals.Signal) { g.RepoID = repo(n); g.Detail["how"] = how })
	}
	hs := observe(t, e, none, created(t0, 1), exposed(t0.Add(5*time.Minute), 1, "visibility"),
		created(t0, 2), exposed(t0.Add(11*time.Minute), 2, "visibility"),
		created(t0, 3), exposed(t0.Add(time.Minute), 3, "transfer"))
	if len(hs) != 2 {
		t.Fatalf("hits: %+v", hs)
	}
	if hs[0].Rule.ID != "create-then-publicise" || hs[0].GroupKey != "repo:"+repo(1).String() || len(hs[0].Signals) != 2 {
		t.Errorf("create, then publicise: %+v", hs[0])
	}
	if hs[1].Rule.ID != "bulk-publicise" || hs[1].Count != 3 {
		t.Errorf("third exposure: %+v", hs[1])
	}

	newKey := uuid.New()
	addKey := func(at time.Time) signals.Signal {
		return sig(signals.CredentialCreated, at, func(g *signals.Signal) {
			g.Detail["created_id"], g.Detail["kind"] = newKey.String(), "token"
		})
	}
	e.Finding(ent, bob, Low, t0)
	if hs := observe(t, e, none, addKey(t0.Add(time.Hour))); len(hs) != 0 {
		t.Fatalf("after a low finding: %+v", hs)
	}
	e.Finding(ent, bob, High, t0)
	hs = observe(t, e, none, addKey(t0.Add(time.Hour)))
	if len(hs) != 1 || hs[0].CredentialID == nil || *hs[0].CredentialID != newKey || hs[0].Response != FreezeCredential {
		t.Fatalf("after a high finding: %+v", hs)
	}
	e.Finding(ent, bob, Critical, t0)
	if hs := observe(t, e, none, addKey(t0.Add(7*time.Hour))); len(hs) != 0 {
		t.Errorf("seven hours on: %+v", hs)
	}
}

func TestReplay(t *testing.T) {
	e := New(rules("repo-fan-out"))
	for i := range 50 {
		if hs, err := e.Observe(ctx, none, clone(t0.Add(time.Duration(i)*time.Second), i), true); err != nil || len(hs) != 0 {
			t.Fatalf("replay: %v %d", err, len(hs))
		}
	}
	// The count was kept, and its crossing taken as raised already.
	if hs := observe(t, e, none, clone(t0.Add(51*time.Second), 50)); len(hs) != 0 {
		t.Errorf("after replay, within the minute: %d hits", len(hs))
	}
	if hs := observe(t, e, none, clone(t0.Add(2*time.Minute), 51)); len(hs) != 1 || hs[0].Count != 52 {
		t.Errorf("after replay, a minute on: %+v", hs)
	}
	e.Sweep(t0.Add(26 * time.Hour))
	if e.Size() != 0 {
		t.Errorf("after the sweep: %d groups", e.Size())
	}
}

func TestImpossibleTravel(t *testing.T) {
	e := New(rules("impossible-travel"))
	at := func(d time.Duration, city string, lat, lon float64) signals.Signal {
		return sig(signals.CredentialUse, t0.Add(d), func(g *signals.Signal) {
			g.City = city
			g.Detail["lat"], g.Detail["lon"] = lat, lon
		})
	}
	unlocated := sig(signals.CredentialUse, t0, nil)
	// Amsterdam, then Rotterdam ten minutes on: near, however fast.
	// Then Frankfurt (360 km) by car, over four hours.
	hs := observe(t, e, none, unlocated, at(0, "Amsterdam", 52.4, 4.9), at(10*time.Minute, "Rotterdam", 51.9, 4.5),
		at(4*time.Hour, "Frankfurt", 50.1, 8.7))
	if len(hs) != 0 {
		t.Fatalf("plausible: %+v", hs)
	}
	// Then Singapore an hour after Frankfurt: some 10,000 km.
	hs = observe(t, e, none, at(5*time.Hour, "Singapore", 1.3, 103.8))
	if len(hs) != 1 || hs[0].Rule.ID != "impossible-travel" || hs[0].Summary["from"] != "Frankfurt" || hs[0].Summary["to"] != "Singapore" {
		t.Fatalf("Singapore: %+v", hs)
	}
	if km := hs[0].Summary["km"].(int); km < 9000 || km > 11000 || len(hs[0].Signals) != 2 || hs[0].Count != 2 {
		t.Fatalf("Singapore: %+v", hs[0])
	}
	// A day and more later, the last place is forgotten.
	if hs := observe(t, e, none, at(30*time.Hour, "Amsterdam", 52.4, 4.9)); len(hs) != 0 {
		t.Fatalf("after the window: %+v", hs)
	}
	// An agent's travels are its runners', not a person's.
	agent := at(31*time.Hour, "Sydney", -33.9, 151.2)
	agent.PrincipalKind = "agent"
	if hs := observe(t, e, none, agent); len(hs) != 0 {
		t.Fatalf("agent: %+v", hs)
	}
}
