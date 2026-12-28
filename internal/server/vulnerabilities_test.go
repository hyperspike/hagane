package server_test

import (
	"slices"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// vulnFixture puts alerts of every kind in widgets (private) and one in
// site (public), and sweeps them in.
func vulnFixture(t *testing.T, h *harness) {
	t.Helper()
	const widgetsGitdb = 77
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE repos SET gitdb_id = $1 WHERE id = $2`, widgetsGitdb, fixture.RepoWidgets); err != nil {
		t.Fatal(err)
	}
	h.srv.Git.Findings = map[int64][]server.SecretFinding{widgetsGitdb: {
		{ID: 1, Rule: "aws-access-token", Category: "credential", Path: "config.env", Line: 1, State: "open", Created: fixture.Now.AddDate(0, 0, -10)},
		{ID: 2, Rule: "aws-access-token", Category: "credential", Path: "config.env", Line: 1, State: "blocked", Created: fixture.Now},
		{ID: 3, Rule: "us-ssn", Category: "pii", Path: "people.json", Line: 4, State: "false_positive", Created: fixture.Now},
	}}
	h.srv.Graph.Put(fixture.RepoWidgets, "main", server.FakeGraphData{
		Advisories: api.GraphAdvisories{CommitId: "c1", Matches: []api.GraphAdvisoryMatch{
			{Advisory: "GHSA-crit", Aliases: []string{"CVE-2026-1"}, Severity: "CRITICAL", Dependency: "go:example.com/a", Version: "v1.0.0",
				Fixed: "v1.0.1", Level: api.AdvisoryReachable, Url: "https://osv.dev/GHSA-crit"},
			{Advisory: "GO-2026-2", Severity: "MODERATE", Dependency: "go:example.com/b", Version: "v2.0.0", Level: api.AdvisoryPinned},
		}},
		Findings: []api.GraphFinding{
			{Key: "k1", Tool: "gosec", RuleId: "G101", Severity: "error", Category: "security", Path: "main.go", StartLine: 7, FoundCommit: "c1"},
			{Key: "k2", Tool: "golangci-lint", RuleId: "gofmt", Severity: "warning", Category: "style", Path: "main.go", FoundCommit: "c1"},
		},
	})
	h.srv.Graph.Put(fixture.RepoSite, "main", server.FakeGraphData{
		Advisories: api.GraphAdvisories{CommitId: "c2", Matches: []api.GraphAdvisoryMatch{
			{Advisory: "GHSA-high", Severity: "HIGH", Dependency: "npm:left-pad", Version: "1.0.0", Level: api.AdvisoryImported},
		}},
	})
	if err := h.srv.SweepVulnerabilities(ctx); err != nil {
		t.Fatal(err)
	}
}

func vulnTitles(p *client.VulnerabilityAlertPage) []string {
	out := []string{}
	for _, a := range p.Items {
		out = append(out, a.Repo+" "+a.Title)
	}
	return out
}

// TestVulnerabilityOverview: the sweep copies each repo's dependency, code
// and secret alerts; the org's overview lists and counts the ones the
// caller may read, worst first, and filters them; a fixed one stays, as
// fixed, and the trend counts each day's open ones.
func TestVulnerabilityOverview(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	vulnFixture(t, h)
	alice := h.as(fixture.TokenAlice)

	l, err := alice.ListOrgVulnerabilitiesWithResponse(ctx, "acme", nil)
	want(t, "alice's alerts", l, err, 200)
	// Critical first (newest first among equals: the secret was found ten days ago), then high, then medium.
	if got := vulnTitles(l.JSON200); !slices.Equal(got, []string{"acme/widgets GHSA-crit", "acme/widgets aws-access-token",
		"acme/widgets G101", "acme/site GHSA-high", "acme/widgets GO-2026-2"}) && !slices.Equal(got, []string{"acme/widgets GHSA-crit",
		"acme/widgets aws-access-token", "acme/site GHSA-high", "acme/widgets G101", "acme/widgets GO-2026-2"}) {
		t.Fatalf("alerts: %v", got)
	}
	first := l.JSON200.Items[0]
	if first.Kind != client.VulnDependency || first.Severity != client.VulnCritical || first.Reachable == nil || !*first.Reachable || first.Level == nil || *first.Level != client.VulnReachable ||
		val(first.FixedIn) != "v1.0.1" || val(first.Location) != "go:example.com/a@v1.0.0" || first.Aliases == nil ||
		!slices.Equal(*first.Aliases, []string{"CVE-2026-1"}) || val(first.Ref) != "main" || val(first.CommitId) != "c1" || first.State != client.VulnOpen {
		t.Fatalf("the critical one: %+v", first)
	}
	if s := l.JSON200.Items[1]; s.Kind != client.VulnSecret || val(s.Location) != "config.env:1" || !s.FirstSeenAt.Equal(fixture.Now.AddDate(0, 0, -10)) {
		t.Fatalf("the secret: %+v", s)
	}

	sum, err := alice.GetOrgVulnerabilitySummaryWithResponse(ctx, "acme", &client.GetOrgVulnerabilitySummaryParams{Days: ptr(3)})
	want(t, "alice's summary", sum, err, 200)
	s := sum.JSON200
	if s.Total != 5 || s.Repos != 2 || s.BySeverity != (client.VulnerabilitySeverityCounts{Critical: 2, High: 2, Medium: 1}) ||
		s.ByKind != (client.VulnerabilityKindCounts{Dependency: 3, Code: 1, Secret: 1}) || s.Reachable != 1 || s.UnreadRepos != 0 ||
		s.SyncedAt == nil || len(s.TopRepos) != 2 || s.TopRepos[0].Repo != "acme/widgets" || s.TopRepos[0].N != 4 ||
		s.TopRepos[0].BySeverity.Critical != 2 {
		t.Fatalf("summary: %+v", s)
	}

	// Filters.
	for _, c := range []struct {
		name string
		p    client.ListOrgVulnerabilitiesParams
		n    int
	}{
		{"every secret", client.ListOrgVulnerabilitiesParams{Kind: ptr(client.VulnSecret), State: ptr(client.VulnsAll)}, 2},
		{"dismissed", client.ListOrgVulnerabilitiesParams{State: ptr(client.VulnsDismissed)}, 1},
		{"reachable", client.ListOrgVulnerabilitiesParams{Reachable: ptr(client.VulnReachableTrue)}, 1},
		{"not reachable", client.ListOrgVulnerabilitiesParams{Reachable: ptr(client.VulnReachableFalse)}, 2},
		{"site's", client.ListOrgVulnerabilitiesParams{Repo: ptr("site")}, 1},
		{"critical", client.ListOrgVulnerabilitiesParams{Severity: ptr(client.VulnCritical)}, 2},
		{"code", client.ListOrgVulnerabilitiesParams{Kind: ptr(client.VulnCode)}, 1},
		{"a week old", client.ListOrgVulnerabilitiesParams{MinAgeDays: ptr(7)}, 1},
		{"this week's", client.ListOrgVulnerabilitiesParams{MaxAgeDays: ptr(7)}, 4},
	} {
		r, err := alice.ListOrgVulnerabilitiesWithResponse(ctx, "acme", &c.p)
		want(t, c.name, r, err, 200)
		if len(r.JSON200.Items) != c.n {
			t.Errorf("%s: %v, want %d", c.name, vulnTitles(r.JSON200), c.n)
		}
	}

	// Pages of two.
	var paged []string
	p := &client.ListOrgVulnerabilitiesParams{Limit: ptr(2)}
	for range 5 {
		r, err := alice.ListOrgVulnerabilitiesWithResponse(ctx, "acme", p)
		want(t, "a page", r, err, 200)
		paged = append(paged, vulnTitles(r.JSON200)...)
		if r.JSON200.NextCursor == nil {
			break
		}
		p.Cursor = r.JSON200.NextCursor
	}
	if !slices.Equal(paged, vulnTitles(l.JSON200)) {
		t.Fatalf("paged %v, listed %v", paged, vulnTitles(l.JSON200))
	}

	// The critical one is fixed: the graph no longer has it.
	h.srv.Graph.Put(fixture.RepoWidgets, "main", server.FakeGraphData{
		Advisories: api.GraphAdvisories{CommitId: "c3", Matches: []api.GraphAdvisoryMatch{
			{Advisory: "GO-2026-2", Severity: "MODERATE", Dependency: "go:example.com/b", Version: "v2.0.0", Level: api.AdvisoryPinned},
		}},
		Findings: []api.GraphFinding{{Key: "k1", Tool: "gosec", RuleId: "G101", Severity: "error", Category: "security", Path: "main.go", FoundCommit: "c3"}},
	})
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE security_alert_syncs SET dirty = true WHERE repo_id = $1`, fixture.RepoWidgets); err != nil {
		t.Fatal(err)
	}
	h.srv.Advance(time.Hour)
	if err := h.srv.SweepVulnerabilities(ctx); err != nil {
		t.Fatal(err)
	}
	f, err := alice.ListOrgVulnerabilitiesWithResponse(ctx, "acme", &client.ListOrgVulnerabilitiesParams{State: ptr(client.VulnsFixed)})
	want(t, "fixed", f, err, 200)
	if got := vulnTitles(f.JSON200); !slices.Equal(got, []string{"acme/widgets GHSA-crit"}) || f.JSON200.Items[0].ClosedAt == nil {
		t.Fatalf("fixed: %v %+v", got, f.JSON200.Items)
	}
	sum, err = alice.GetOrgVulnerabilitySummaryWithResponse(ctx, "acme", &client.GetOrgVulnerabilitySummaryParams{Days: ptr(3)})
	want(t, "the summary after", sum, err, 200)
	var trend []int64
	for _, d := range sum.JSON200.Trend {
		trend = append(trend, d.Open)
	}
	// Two days of the secret alone, then today's four: the sweep found the rest today, and one is fixed.
	if sum.JSON200.Total != 4 || !slices.Equal(trend, []int64{1, 1, 4}) || sum.JSON200.Trend[2].Day.Format("2006-01-02") != "2026-12-20" {
		t.Fatalf("after the fix: %d, trend %v %+v", sum.JSON200.Total, trend, sum.JSON200.Trend)
	}
}

// TestVulnerabilityOverviewAccess: a writer sees the code and dependency
// alerts of the repos whose findings they read, but no secrets; a member
// with no repo role sees nothing until a role gives them
// org.vulnerabilities.read; the enterprise's overview is its owners';
// agents are refused.
func TestVulnerabilityOverviewAccess(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	vulnFixture(t, h)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)

	b, err := bob.ListOrgVulnerabilitiesWithResponse(ctx, "acme", nil)
	want(t, "bob's", b, err, 200)
	if got := vulnTitles(b.JSON200); !slices.Equal(got, []string{"acme/widgets GHSA-crit", "acme/widgets G101", "acme/widgets GO-2026-2"}) {
		t.Fatalf("bob sees %v", got)
	}
	bs, err := bob.GetOrgVulnerabilitySummaryWithResponse(ctx, "acme", nil)
	want(t, "bob's summary", bs, err, 200)
	if bs.JSON200.Total != 3 || bs.JSON200.ByKind.Secret != 0 || len(bs.JSON200.Trend) != 30 {
		t.Fatalf("bob's summary: %+v", bs.JSON200)
	}

	d, err := dave.ListOrgVulnerabilitiesWithResponse(ctx, "acme", nil)
	want(t, "dave's", d, err, 200)
	if len(d.JSON200.Items) != 0 {
		t.Fatalf("dave sees %v", vulnTitles(d.JSON200))
	}
	carol, err := h.as(fixture.TokenCarol).ListOrgVulnerabilitiesWithResponse(ctx, "acme", nil)
	if err != nil || (carol.StatusCode() == 200 && len(carol.JSON200.Items) != 0) {
		t.Fatalf("carol: %d %v", carol.StatusCode(), err)
	}
	ag, err := h.as(fixture.TokenAgentBob).ListOrgVulnerabilitiesWithResponse(ctx, "acme", nil)
	want(t, "an agent", ag, err, 403)

	role, err := alice.CreateRoleWithResponse(ctx, "acme", client.CreateRole{Level: client.CreateRoleLevelOrg, Name: "security-manager",
		Permissions: []string{"org.members.read", "org.vulnerabilities.read"}})
	want(t, "a security manager role", role, err, 201)
	m, err := alice.SetOrgMemberWithResponse(ctx, "acme", "dave", client.SetOrgMember{Role: ptr("security-manager")})
	want(t, "dave manages security", m, err, 200)
	d, err = dave.ListOrgVulnerabilitiesWithResponse(ctx, "acme", nil)
	want(t, "dave's now", d, err, 200)
	if len(d.JSON200.Items) != 5 {
		t.Fatalf("the security manager sees %v", vulnTitles(d.JSON200))
	}

	e, err := alice.ListEnterpriseVulnerabilitiesWithResponse(ctx, "acme", nil)
	want(t, "the enterprise's", e, err, 200)
	if len(e.JSON200.Items) != 5 {
		t.Fatalf("enterprise: %v", vulnTitles(e.JSON200))
	}
	for _, c := range []struct {
		name string
		p    client.ListEnterpriseVulnerabilitiesParams
		n    int
	}{
		{"acme's", client.ListEnterpriseVulnerabilitiesParams{Org: ptr("acme")}, 5},
		{"no such org's", client.ListEnterpriseVulnerabilitiesParams{Org: ptr("nobody")}, 0},
		{"acme/site's", client.ListEnterpriseVulnerabilitiesParams{Repo: ptr("acme/site")}, 1},
	} {
		r, err := alice.ListEnterpriseVulnerabilitiesWithResponse(ctx, "acme", &c.p)
		want(t, c.name, r, err, 200)
		if len(r.JSON200.Items) != c.n {
			t.Errorf("%s: %v, want %d", c.name, vulnTitles(r.JSON200), c.n)
		}
	}
	es, err := alice.GetEnterpriseVulnerabilitySummaryWithResponse(ctx, "acme", nil)
	want(t, "the enterprise's summary", es, err, 200)
	if es.JSON200.Total != 5 || es.JSON200.Repos != 2 {
		t.Fatalf("enterprise summary: %+v", es.JSON200)
	}
	eb, err := bob.ListEnterpriseVulnerabilitiesWithResponse(ctx, "acme", nil)
	want(t, "bob, the enterprise's", eb, err, 403)
}
