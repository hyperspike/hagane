package detect

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/signals"
)

// countingCounter answers each count with the next of ns, and counts how
// often it was asked.
type countingCounter struct {
	calls, counts int
	n             int
	first         bool
}

func (c *countingCounter) Add(_ context.Context, _ time.Time, cs []Count) ([]Counted, error) {
	c.calls++
	c.counts += len(cs)
	out := make([]Counted, len(cs))
	for i := range out {
		out[i] = Counted{N: c.n, First: c.first}
	}
	return out, nil
}

func TestInLineRules(t *testing.T) {
	t.Parallel()
	for id, want := range map[string]bool{"repo-fan-out": true, "refusal-burst": true, "token-probe": true,
		"create-then-publicise": false, "new-network": false, "grant-refusals": false, "agent-fan-out": false} {
		r, ok := Builtin(id)
		if !ok {
			t.Fatalf("no %s", id)
		}
		if r.InLine() != want {
			t.Errorf("%s in-line: %v, want %v", id, r.InLine(), want)
		}
	}
	for w, want := range map[time.Duration][2]int64{10 * time.Minute: {1, 10}, time.Hour: {2, 30}, 24 * time.Hour: {48, 30},
		7 * 24 * time.Hour: {336, 30}, 90 * time.Second: {1, 2}} {
		width, n := InLineBuckets(w)
		if int64(width/time.Minute) != want[0] || int64(n) != want[1] {
			t.Errorf("window %v: %v × %d, want %d min × %d", w, width, n, want[0], want[1])
		}
	}
}

// TestInLineAfterFields: a rule that matches git.access on what's known
// only after the exchange (bytes, duration) stays with the detector, as
// an in-line count, made before, would miss what it matches.
func TestInLineAfterFields(t *testing.T) {
	t.Parallel()
	limits := []Limit{{Group: GroupPrincipal, Window: time.Hour, Threshold: 10}}
	for _, c := range []struct {
		m    Match
		want bool
	}{
		{Match{Classes: []string{signals.GitAccess}, Detail: map[string][]string{"kind": {"clone"}}}, true},
		{Match{Classes: []string{signals.GitAccess}, MinDetail: map[string]float64{"bytes_out": 1 << 30}}, false},
		{Match{Classes: []string{signals.GitAccess}, ClassDetail: map[string]map[string][]string{signals.GitAccess: {"duration_ms": {"0"}}}}, false},
		{Match{Classes: []string{signals.ArchiveDownload}, MinDetail: map[string]float64{"bytes_out": 1}}, true},
	} {
		r := Rule{ID: "x", Kind: Threshold, Match: c.m, Limits: limits}
		if r.InLine() != c.want {
			t.Errorf("%+v in-line: %v, want %v", c.m, r.InLine(), c.want)
		}
	}
}

// TestCheckInLineCost: a signal no enforcing in-line rule counts costs no
// call to the counter and no allocation, whatever the rules; one that a
// rule counts costs one call, for all its limits together.
func TestCheckInLineCost(t *testing.T) {
	t.Parallel()
	fan, _ := Builtin("repo-fan-out")
	probe, _ := Builtin("token-probe")
	env := &fakeEnv{settings: map[string]Settings{"repo-fan-out": {Mode: Enforce}, "token-probe": {Mode: Enforce}}}
	c := &countingCounter{n: 1}
	repo := uuid.New()
	push := signals.Signal{At: t0, EnterpriseID: ent, OrgID: &org, RepoID: &repo, Class: signals.GitAccess, PrincipalID: &bob,
		CredentialID: &tok, Outcome: signals.Allowed, SourceIP: "198.51.100.7", Detail: map[string]any{"kind": "push"}}
	use := push
	use.Class = signals.CredentialUse
	for _, g := range []signals.Signal{push, use} {
		for range 1000 {
			if hits, err := CheckInLine(ctx, env, c, Builtins, g); err != nil || hits != nil {
				t.Fatal(hits, err)
			}
		}
	}
	if c.calls != 0 {
		t.Fatalf("%d counter calls for signals no rule counts", c.calls)
	}

	// In notify (the built-ins' default) nothing runs in-line.
	clone := push
	clone.Detail = map[string]any{"kind": "clone"}
	if hits, err := CheckInLine(ctx, &fakeEnv{}, c, Builtins, clone); err != nil || hits != nil || c.calls != 0 {
		t.Fatalf("notify: %v %v, %d calls", hits, err, c.calls)
	}

	// Enforcing: the clone is counted once, by principal and credential,
	// for an hour and a day: four counts in one call. Below the threshold
	// it's no hit.
	hits, err := CheckInLine(ctx, env, c, Builtins, clone)
	if err != nil || hits != nil || c.calls != 1 || c.counts != 4 {
		t.Fatalf("below: %v %v, %d calls of %d counts", hits, err, c.calls, c.counts)
	}
	// At it, each limit's a hit, the first of its window raised.
	c.n, c.first = fan.Limits[0].Threshold, true
	hits, err = CheckInLine(ctx, env, c, Builtins, clone)
	if err != nil || len(hits) != 2 || c.calls != 2 {
		t.Fatalf("at the hour's 50: %+v %v", hits, err)
	}
	for _, h := range hits {
		if h.Rule.ID != "repo-fan-out" || h.Response != FreezeCredential || !h.First || h.OrgID != nil || h.Window != time.Hour ||
			h.Summary["in_line"] != true {
			t.Errorf("hit %+v", h)
		}
	}
	if hits[0].GroupKey != "principal:"+bob.String() || hits[1].GroupKey != "credential:"+tok.String() {
		t.Errorf("groups %s, %s", hits[0].GroupKey, hits[1].GroupKey)
	}

	// Excluded, exempt or a job's token: not counted.
	jobTok := uuid.New()
	for name, e := range map[string]*fakeEnv{
		"excluded": {settings: map[string]Settings{"repo-fan-out": {Mode: Enforce, Exclusions: map[uuid.UUID]bool{bob: true}}}},
		"exempt":   {settings: env.settings, exempt: map[uuid.UUID]bool{bob: true}},
		"job":      {settings: env.settings, creds: map[uuid.UUID]Credential{jobTok: {Found: true, Job: true}}},
	} {
		g := clone
		if name == "job" {
			g.CredentialID = &jobTok
		}
		before := c.calls
		if hits, err := CheckInLine(ctx, e, c, Builtins, g); err != nil || hits != nil || c.calls != before {
			t.Errorf("%s: %v %v, counted %d", name, hits, err, c.calls-before)
		}
	}

	// token-probe counts by address, anonymous only, the token's prefix.
	c.n = probe.Limits[0].Threshold
	anon := signals.Signal{At: t0, EnterpriseID: ent, Class: signals.APIRefused, Outcome: signals.Refused, SourceIP: "203.0.113.4",
		Detail: map[string]any{"code": "unauthenticated", "token_sha256_prefix": "abcd1234"}}
	hits, err = CheckInLine(ctx, env, c, Builtins, anon)
	if err != nil || len(hits) != 1 || hits[0].Response != Throttle || hits[0].GroupKey != "address:203.0.113.4" {
		t.Fatalf("probe %+v %v", hits, err)
	}
	signed := anon
	signed.PrincipalID = &bob
	before := c.calls
	if hits, _ := CheckInLine(ctx, env, c, Builtins, signed); hits != nil || c.calls != before {
		t.Fatalf("a signed-in caller's refusal counted as a probe: %v", hits)
	}
}

// TestCheckInLineAllocs: a signal no in-line rule counts allocates
// nothing. Not parallel: AllocsPerRun sets GOMAXPROCS, the process's.
func TestCheckInLineAllocs(t *testing.T) {
	env := &fakeEnv{settings: map[string]Settings{"repo-fan-out": {Mode: Enforce}, "token-probe": {Mode: Enforce}}}
	c := &countingCounter{n: 1}
	repo := uuid.New()
	push := signals.Signal{At: t0, EnterpriseID: ent, OrgID: &org, RepoID: &repo, Class: signals.GitAccess, PrincipalID: &bob,
		CredentialID: &tok, Outcome: signals.Allowed, Detail: map[string]any{"kind": "push"}}
	if allocs := testing.AllocsPerRun(1000, func() {
		if hits, err := CheckInLine(ctx, env, c, Builtins, push); err != nil || hits != nil {
			t.Fatal(hits, err)
		}
	}); allocs != 0 || c.calls != 0 {
		t.Errorf("%v allocations and %d counter calls a check, want none", allocs, c.calls)
	}
}

// A custom rule runs in-line for its own enterprise only, and in enforce.
func TestCheckInLineCustom(t *testing.T) {
	t.Parallel()
	r, err := Compile("many-pulls", Definition{Name: "Many pulls", Kind: Threshold, Severity: Medium, Response: Throttle,
		Match:  MatchDef{Classes: []string{signals.RegistryPull}},
		Limits: []LimitDef{{Group: GroupPrincipal, WindowSeconds: 600, Threshold: 3}}}, ent, nil)
	if err != nil {
		t.Fatal(err)
	}
	rules := []Rule{r}
	c := &countingCounter{n: 3, first: true}
	g := signals.Signal{At: t0, EnterpriseID: ent, Class: signals.RegistryPull, PrincipalID: &bob, Outcome: signals.Allowed}
	if hits, _ := CheckInLine(ctx, &fakeEnv{}, c, rules, g); hits != nil {
		t.Fatal("a custom rule in notify ran in-line")
	}
	env := &fakeEnv{settings: map[string]Settings{"many-pulls": {Mode: Enforce}}}
	if hits, _ := CheckInLine(ctx, env, c, rules, g); len(hits) != 1 || hits[0].Response != Throttle {
		t.Fatalf("enforcing: %+v", hits)
	}
	other := g
	other.EnterpriseID = uuid.New()
	before := c.calls
	if hits, _ := CheckInLine(ctx, env, c, rules, other); hits != nil || c.calls != before {
		t.Fatal("another enterprise's signal counted")
	}
}
