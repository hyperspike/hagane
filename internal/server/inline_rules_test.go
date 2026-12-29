package server_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/detect"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
	"github.com/hyperspike/hagane/internal/signals"
)

// newInLineHarness is newSignalsHarness counting in-line rules in c (nil:
// the server's own, in its memory).
func newInLineHarness(t *testing.T, c detect.Counter) *harness {
	t.Helper()
	s := servertest.NewWithSignals(t)
	if c != nil {
		s.Server.SetInLineCounter(c)
	}
	ts := httptest.NewServer(checkPerms(t, s.DB, newConformance(t).wrap(server.New(s.Server))))
	t.Cleanup(ts.Close)
	return &harness{t: t, srv: s, ts: ts}
}

func enforce(t *testing.T, h *harness, rule string, thresholds []int) {
	t.Helper()
	mode := client.SecurityRuleEnforce
	b := client.UpdateSecurityRule{Mode: &mode}
	if thresholds != nil {
		b.Thresholds = &thresholds
	}
	u, err := h.as(fixture.TokenAlice).UpdateEnterpriseSecurityRuleWithResponse(ctx, "acme", rule, nil, b)
	want(t, "enforce "+rule, u, err, 200)
}

func findings(t *testing.T, h *harness, rule string) []client.SecurityFinding {
	t.Helper()
	h.srv.Server.FlushInLine()
	f, err := h.as(fixture.TokenAlice).ListEnterpriseSecurityFindingsWithResponse(ctx, "acme", &client.ListEnterpriseSecurityFindingsParams{Rule: &rule})
	want(t, "findings", f, err, 200)
	return f.JSON200.Items
}

// TestInLineTokenProbe: with token-probe enforcing, the probe that
// reaches its threshold is answered 429, not 401, and so is the next;
// the finding is raised once (refused: this server has no rate limits to
// throttle the address with).
func TestInLineTokenProbe(t *testing.T) {
	t.Parallel()
	h := newInLineHarness(t, nil)
	enforce(t, h, "token-probe", []int{3})
	probe := func(i int) *client.GetRepositoryResponse {
		t.Helper()
		r, err := h.as("not-a-token-"+strconv.Itoa(i)).GetRepositoryWithResponse(ctx, "acme", "widgets")
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	for i := range 2 {
		if r := probe(i); r.StatusCode() != 401 {
			t.Fatalf("probe %d: %d %s", i, r.StatusCode(), r.Body)
		}
	}
	for i := 2; i < 4; i++ {
		r := probe(i)
		if r.StatusCode() != 429 || code(t, r.Body) != "security_throttled" || r.HTTPResponse.Header.Get("Retry-After") != "600" {
			t.Fatalf("probe %d: %d %s %v", i, r.StatusCode(), r.Body, r.HTTPResponse.Header)
		}
	}
	f := findings(t, h, "token-probe")
	if len(f) != 1 || f[0].Response != "refused" || f[0].Mode != "enforce" {
		t.Fatalf("findings %+v", f)
	}
}

// TestInLineFanOut: with repo-fan-out enforcing at two repos, bob's
// second archive is refused before it's sent (and recorded as refused),
// his token is frozen, and the next request says so.
func TestInLineFanOut(t *testing.T) {
	t.Parallel()
	h := newInLineHarness(t, nil)
	enforce(t, h, "repo-fan-out", []int{2, 0, 2, 0})
	bob := h.as(fixture.TokenBob)
	ref := "feat/x"
	for _, repo := range []string{fixture.RepoWidgets, fixture.RepoSite} {
		h.srv.Git.PushAs(repo, ref, "Add", map[string]string{"a.txt": "hello"}, 42)
	}
	a, err := bob.GetArchiveWithResponse(ctx, "acme", "widgets", &client.GetArchiveParams{Ref: &ref})
	want(t, "the first repo", a, err, 200)
	a, err = bob.GetArchiveWithResponse(ctx, "acme", "widgets", &client.GetArchiveParams{Ref: &ref})
	want(t, "the same repo again", a, err, 200)
	s, err := bob.GetArchiveWithResponse(ctx, "acme", "site", &client.GetArchiveParams{Ref: &ref})
	want(t, "the second", s, err, 403)
	if code(t, s.Body) != "security_refused" {
		t.Fatalf("refused with %s", s.Body)
	}
	f := findings(t, h, "repo-fan-out")
	if len(f) != 2 { // by principal and by credential, an hour each
		t.Fatalf("findings %+v", f)
	}
	token := tokenID(t, h, fixture.TokenBob)
	var frozen bool
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT frozen_at IS NOT NULL FROM credentials WHERE id = $1`, token).Scan(&frozen); err != nil || !frozen {
		t.Fatalf("bob's token not frozen (%v)", err)
	}
	r, err := bob.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "frozen", r, err, 403)
	if code(t, r.Body) != "frozen" {
		t.Fatalf("code %s", r.Body)
	}
	byOutcome := map[string]int{}
	for _, g := range stored(t, h.srv, fixture.EnterpriseAcme, signals.ArchiveDownload) {
		byOutcome[g.Outcome]++
		if g.Outcome == signals.Refused && g.Detail["refused"] != "security_refused" {
			t.Errorf("refused %+v", g)
		}
	}
	if byOutcome[signals.Allowed] != 2 || byOutcome[signals.Refused] != 1 {
		t.Fatalf("archive signals %v", byOutcome)
	}
}

type downCounter struct{}

func (downCounter) Add(context.Context, time.Time, []detect.Count) ([]detect.Counted, error) {
	return nil, errors.New("valkey is down")
}

// TestInLineUnavailable: without its counts, an enforcing rule refuses
// what it would count with 503; a refusal stays the refusal it was.
func TestInLineUnavailable(t *testing.T) {
	t.Parallel()
	h := newInLineHarness(t, downCounter{})
	enforce(t, h, "repo-fan-out", nil)
	enforce(t, h, "token-probe", nil)
	ref := "feat/x"
	h.srv.Git.PushAs(fixture.RepoWidgets, ref, "Add", map[string]string{"a.txt": "hello"}, 42)
	a, err := h.as(fixture.TokenBob).GetArchiveWithResponse(ctx, "acme", "widgets", &client.GetArchiveParams{Ref: &ref})
	want(t, "an archive, uncounted", a, err, 503)
	if code(t, a.Body) != "security_rules_unavailable" {
		t.Fatalf("code %s", a.Body)
	}
	r, err := h.as("not-a-token").GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "a probe, uncounted", r, err, 401)
	// Rules in notify aren't counted in-line at all.
	h2 := newInLineHarness(t, downCounter{})
	a, err = h2.as(fixture.TokenBob).GetArchiveWithResponse(ctx, "acme", "widgets", &client.GetArchiveParams{Ref: &ref})
	if err != nil || a.StatusCode() == 503 {
		t.Fatalf("in notify: %v %v", a.StatusCode(), err)
	}
}

// TestInLineGit: while no rule counting git.access enforces, gitdb's role
// answers aren't marked for counting; with repo-fan-out enforcing, they
// are, and bob's clone of a second repo is refused as gitdb asks to count
// it, and bob (whose git access has no credential) is frozen. An
// advertisement isn't a clone, so repo-fan-out doesn't count it.
func TestInLineGit(t *testing.T) {
	t.Parallel()
	h := newInLineHarness(t, nil)
	for _, q := range []string{`UPDATE principals SET gitdb_id = 42 WHERE id = '` + fixture.Bob + `'`,
		`UPDATE repos SET gitdb_id = 7 WHERE id = '` + fixture.RepoWidgets + `'`,
		`UPDATE repos SET gitdb_id = 8 WHERE id = '` + fixture.RepoSite + `'`} {
		if _, err := h.srv.DB.Super.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	srv := h.srv.Server
	exchange := func(repo int64, kind string) server.GitAccessRecord {
		return server.GitAccessRecord{Repo: repo, Principal: 42, Transport: "http", Service: "upload-pack", Kind: kind, Wants: 1,
			Outcome: "ok", ClientIP: "198.51.100.1"}
	}
	if count, err := srv.GitCounting(ctx, 42, 0, 7); count || err != nil {
		t.Fatalf("in notify: counting %v %v", count, err)
	}
	enforce(t, h, "repo-fan-out", []int{2})
	if count, err := srv.GitCounting(ctx, 42, 0, 7); !count || err != nil {
		t.Fatalf("enforcing: counting %v %v", count, err)
	}
	if count, err := srv.GitCounting(ctx, 0, 0, 7); !count || err != nil {
		t.Fatalf("enforcing, anonymous: counting %v %v", count, err)
	}
	if why, err := srv.GitExchange(ctx, exchange(7, "clone")); why != "" || err != nil {
		t.Fatalf("the first repo: %q %v", why, err)
	}
	if why, err := srv.GitExchange(ctx, exchange(8, "advertise")); why != "" || err != nil {
		t.Fatalf("the second's advertisement: %q %v", why, err)
	}
	if why, err := srv.GitExchange(ctx, exchange(8, "clone")); why == "" || err != nil {
		t.Fatalf("the second: %q %v", why, err)
	}
	if f := findings(t, h, "repo-fan-out"); len(f) != 1 || f[0].Response != "froze_principal" {
		t.Fatalf("findings %+v", f)
	}
	var frozen bool
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT frozen_at IS NOT NULL FROM principals WHERE id = $1`, fixture.Bob).Scan(&frozen); err != nil || !frozen {
		t.Fatalf("bob not frozen (%v)", err)
	}
	if !audited(t, h, "security.frozen") {
		t.Fatal("not audited")
	}
}
