package server_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/geoip"
	"github.com/hyperspike/hagane/internal/geoip/geoiptest"
	"github.com/hyperspike/hagane/internal/ratelimit"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
	"github.com/hyperspike/hagane/internal/signals"
)

// newGeoHarness is newSignalsHarness with an ASN and a city database
// that place the test's loopback address in AS64500, Amsterdam.
func newGeoHarness(t *testing.T) *harness {
	t.Helper()
	s := servertest.NewWithSignals(t)
	asn := geoiptest.Write(t, "asn", geoiptest.Network{CIDR: "127.0.0.0/8", ASN: 64500, ASNName: "Loopback Net"})
	city := geoiptest.Write(t, "city", geoiptest.Network{CIDR: "127.0.0.0/8", Country: "NL", City: "Amsterdam"})
	g, err := geoip.Open(geoip.Config{ASN: asn, Geo: city})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	s.Server.SetGeo(g)
	ts := httptest.NewServer(checkPerms(t, s.DB, newConformance(t).wrap(server.New(s.Server))))
	t.Cleanup(ts.Close)
	return &harness{t: t, srv: s, ts: ts}
}

// stored reads an enterprise's signals of a class straight from the
// signals database, newest first.
func stored(t *testing.T, f *servertest.Fixture, enterprise, class string) []signals.Signal {
	t.Helper()
	if err := f.Server.FlushSignals(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := f.Signals.List(ctx, signals.Query{EnterpriseID: uuid.MustParse(enterprise), Classes: []string{class}, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func codes(rows []signals.Signal) map[string]int {
	out := map[string]int{}
	for _, g := range rows {
		c, _ := g.Detail["code"].(string)
		out[c]++
	}
	return out
}

// TestSignalRefusals: the API's refusals are api.refused signals, each
// with its code, operation and place: a bad token's (with its hash's
// prefix), an anonymous caller's hidden repo, a caller's 403, and another
// enterprise's caller (in both enterprises). A handler's own 404 is not a
// refusal.
func TestSignalRefusals(t *testing.T) {
	t.Parallel()
	h := newGeoHarness(t)
	alice, bob, carol := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenCarol)

	r, err := h.as("tok-nobody").GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "a bad token", r, err, 401)
	r, err = h.as("").GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "anonymous, a private repo", r, err, 404)
	i, err := alice.GetIssueWithResponse(ctx, "acme", "widgets", 9999, nil)
	want(t, "no such issue", i, err, 404)
	sv, err := bob.GetSignalSettingsWithResponse(ctx, "acme")
	want(t, "bob, the enterprise's settings", sv, err, 403)
	r, err = carol.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "carol, another enterprise's repo", r, err, 404)

	rows := stored(t, h.srv, fixture.EnterpriseAcme, signals.APIRefused)
	if c := codes(rows); c["unauthenticated"] != 1 || c["not_found"] != 2 || c["forbidden"]+c["insufficient_scope"] != 1 || len(rows) != 4 {
		t.Fatalf("acme's refusals %v: %+v", c, rows)
	}
	for _, g := range rows {
		if g.Outcome != signals.Refused || g.SourceIP == "" || g.ASN != 64500 || g.Country != "" || g.City != "" ||
			g.Detail["asn_name"] != "Loopback Net" {
			t.Errorf("refusal %+v", g)
		}
		switch g.Detail["code"] {
		case "unauthenticated":
			if g.PrincipalID != nil || g.OrgID == nil || g.Detail["org"] != "acme" || len(g.Detail["token_sha256_prefix"].(string)) != 8 ||
				g.Detail["status"] != float64(401) {
				t.Errorf("a bad token's %+v", g)
			}
		case "not_found":
			if g.Detail["operation"] != "getRepository" || g.Detail["repo"] != "acme/widgets" || g.OrgID == nil {
				t.Errorf("a hidden repo's %+v", g)
			}
			if g.Detail["foreign"] == true && (g.PrincipalID != nil || g.CredentialID != nil) {
				t.Errorf("another enterprise's caller, named %+v", g)
			}
		default:
			if g.PrincipalID == nil || g.PrincipalID.String() != fixture.Bob || g.CredentialID == nil || g.Detail["operation"] != "getSignalSettings" {
				t.Errorf("bob's %+v", g)
			}
		}
	}
	// The caller's own enterprise has its copy, with who.
	theirs := stored(t, h.srv, fixture.EnterpriseOther, signals.APIRefused)
	if len(theirs) != 1 || theirs[0].PrincipalID == nil || theirs[0].PrincipalID.String() != fixture.Carol || theirs[0].OrgID != nil {
		t.Fatalf("carol's enterprise %+v", theirs)
	}

	// The enterprise reads them through the API too.
	l, err := alice.ListEnterpriseSignalsWithResponse(ctx, "acme", &client.ListEnterpriseSignalsParams{Class: ptr("api.refused")})
	want(t, "the owner reads refusals", l, err, 200)
	if len(l.JSON200.Items) != 4 {
		t.Fatalf("api %+v", l.JSON200.Items)
	}
}

// TestSignalSettings: geo is off by default (no country, no city); the
// owner turns it on and later signals have the place; with org owners
// kept from addresses, the org's signals show the network instead.
func TestSignalSettings(t *testing.T) {
	t.Parallel()
	h := newGeoHarness(t)
	alice := h.as(fixture.TokenAlice)
	g, err := alice.GetSignalSettingsWithResponse(ctx, "acme")
	want(t, "settings", g, err, 200)
	if s := g.JSON200; s.Geo != "off" || !s.OrgOwnersSeeAddresses || s.RetentionDays != 90 || !s.AsnDatabase || !s.GeoDatabase {
		t.Fatalf("defaults %+v", s)
	}
	bad, err := alice.UpdateSignalSettingsWithResponse(ctx, "acme", client.UpdateSignalSettings{RetentionDays: ptr(7)})
	want(t, "too short", bad, err, 400)
	city := client.UpdateSignalSettingsGeo("city")
	u, err := alice.UpdateSignalSettingsWithResponse(ctx, "acme", client.UpdateSignalSettings{Geo: &city, OrgOwnersSeeAddresses: ptr(false)})
	want(t, "geo on", u, err, 200)
	if s := u.JSON200; s.Geo != "city" || s.OrgOwnersSeeAddresses || s.RetentionDays != 90 {
		t.Fatalf("updated %+v", s)
	}
	if a := h.srv.Last(t); a.Event != "signals.settings.updated" || a.Detail["geo"] != "city" {
		t.Fatalf("audit %+v", a)
	}

	r, err := h.as("").GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "anonymous", r, err, 404)
	rows := stored(t, h.srv, fixture.EnterpriseAcme, signals.APIRefused)
	if len(rows) != 1 || rows[0].Country != "NL" || rows[0].City != "Amsterdam" {
		t.Fatalf("with geo %+v", rows)
	}
	o, err := alice.ListOrgSignalsWithResponse(ctx, "acme", nil)
	want(t, "the org's", o, err, 200)
	if len(o.JSON200.Items) != 1 || o.JSON200.Items[0].SourceIp != "" || o.JSON200.Items[0].Detail["network"] != "127.0.0.0/24" {
		t.Fatalf("org owners without addresses %+v", o.JSON200.Items)
	}
	e, err := alice.ListEnterpriseSignalsWithResponse(ctx, "acme", &client.ListEnterpriseSignalsParams{Class: ptr("api.refused")})
	want(t, "the enterprise's", e, err, 200)
	if len(e.JSON200.Items) != 1 || e.JSON200.Items[0].SourceIp == "" || e.JSON200.Items[0].City != "Amsterdam" {
		t.Fatalf("enterprise owners %+v", e.JSON200.Items)
	}
}

// TestSightings: each credential's place is a credential.use signal once
// an hour, and a sighting; you read your own, the owner everyone's.
func TestSightings(t *testing.T) {
	t.Parallel()
	h := newGeoHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	me, err := alice.GetAuthenticatedUserWithResponse(ctx)
	want(t, "alice", me, err, 200)
	for range 3 {
		r, err := bob.GetRepositoryWithResponse(ctx, "acme", "widgets")
		want(t, "bob reads", r, err, 200)
	}
	uses := stored(t, h.srv, fixture.EnterpriseAcme, signals.CredentialUse)
	if len(uses) != 2 || uses[0].PrincipalID.String() != fixture.Bob || uses[0].Detail["network"] != "127.0.0.0/24" ||
		uses[0].Detail["credential_kind"] != "token" || uses[0].ASN != 64500 {
		t.Fatalf("uses %+v", uses)
	}
	m, err := bob.ListMySightingsWithResponse(ctx, nil)
	want(t, "bob's own", m, err, 200)
	if len(m.JSON200.Items) != 1 || m.JSON200.Items[0].Actor != "bob" || m.JSON200.Items[0].Network != "127.0.0.0/24" ||
		m.JSON200.Items[0].Asn != 64500 || m.JSON200.Items[0].LastIp == "" || m.JSON200.Items[0].Seen != 1 {
		t.Fatalf("mine %+v", m.JSON200.Items)
	}
	e, err := alice.ListEnterpriseSightingsWithResponse(ctx, "acme", &client.ListEnterpriseSightingsParams{Actor: ptr("bob")})
	want(t, "the owner's", e, err, 200)
	if len(e.JSON200.Items) != 1 {
		t.Fatalf("enterprise %+v", e.JSON200.Items)
	}
	all, err := alice.ListEnterpriseSightingsWithResponse(ctx, "acme", nil)
	want(t, "everyone's", all, err, 200)
	if len(all.JSON200.Items) != 2 { // bob's, and alice's from these calls
		t.Fatalf("all %+v", all.JSON200.Items)
	}
	b, err := bob.ListEnterpriseSightingsWithResponse(ctx, "acme", nil)
	want(t, "not bob", b, err, 403)
}

// TestOrgSightings: a credential used on an org's resources is an org
// sighting, once an hour a place, for the org's owners and on the session
// API only; what the caller does outside the org isn't the org's, and the
// enterprise's sightings and signals count the use once.
func TestOrgSightings(t *testing.T) {
	t.Parallel()
	h := newGeoHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	for range 3 {
		r, err := bob.GetRepositoryWithResponse(ctx, "acme", "widgets")
		want(t, "bob reads", r, err, 200)
	}
	me, err := bob.GetAuthenticatedUserWithResponse(ctx)
	want(t, "bob, himself", me, err, 200)
	if err := h.srv.Server.FlushSignals(ctx); err != nil {
		t.Fatal(err)
	}
	ui := h.ui(fixture.SessionAlice)
	l, err := ui.ListOrgSightingsWithResponse(ctx, "acme", &client.ListOrgSightingsParams{Actor: ptr("bob")})
	want(t, "the org's owner", l, err, 200)
	if len(l.JSON200.Items) != 1 {
		t.Fatalf("bob's in acme %+v", l.JSON200.Items)
	}
	g := l.JSON200.Items[0]
	if g.Actor != "bob" || g.Network != "127.0.0.0/24" || g.Asn != 64500 || g.AsnName != "Loopback Net" || g.LastIp == "" || g.Seen != 1 {
		t.Fatalf("bob's sighting %+v", g)
	}
	// The enterprise's sighting, and its credential.use signal, once.
	e, err := alice.ListEnterpriseSightingsWithResponse(ctx, "acme", &client.ListEnterpriseSightingsParams{Actor: ptr("bob")})
	want(t, "the enterprise's", e, err, 200)
	if len(e.JSON200.Items) != 1 || e.JSON200.Items[0].Seen != 1 {
		t.Fatalf("enterprise %+v", e.JSON200.Items)
	}
	bobs := 0
	for _, g := range stored(t, h.srv, fixture.EnterpriseAcme, signals.CredentialUse) {
		if g.OrgID != nil {
			t.Fatalf("a use with an org %+v", g)
		}
		if g.PrincipalID.String() == fixture.Bob {
			bobs++
		}
	}
	if bobs != 1 {
		t.Fatalf("bob's uses: %d", bobs)
	}
	if rows := stored(t, h.srv, fixture.EnterpriseAcme, signals.OrgSighting); len(rows) != 0 {
		t.Fatalf("org sightings as signals %+v", rows)
	}
	// Bob's session on /api/ui is a credential too; he isn't an owner.
	b, err := h.ui(fixture.SessionBob).ListOrgSightingsWithResponse(ctx, "acme", nil)
	want(t, "not bob", b, err, 403)
	// Kept from org owners, an address is its network alone.
	off := false
	u, err := alice.UpdateSignalSettingsWithResponse(ctx, "acme", client.UpdateSignalSettings{OrgOwnersSeeAddresses: &off})
	want(t, "addresses kept", u, err, 200)
	l, err = ui.ListOrgSightingsWithResponse(ctx, "acme", &client.ListOrgSightingsParams{Actor: ptr("bob")})
	want(t, "without addresses", l, err, 200)
	if len(l.JSON200.Items) != 1 || l.JSON200.Items[0].LastIp != "" || l.JSON200.Items[0].Network != "127.0.0.0/24" {
		t.Fatalf("without addresses %+v", l.JSON200.Items)
	}
	// Session only: a token can't read it.
	resp, _ := call{method: "GET", path: "/api/v1/orgs/acme/sightings", token: fixture.TokenAlice}.do(t, h.ts)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a token: %d", resp.StatusCode)
	}
}

// TestSignalRateLimited: a 429 is a refusal, once a minute a caller.
func TestSignalRateLimited(t *testing.T) {
	t.Parallel()
	f := servertest.NewWithSignals(t)
	b := ratelimit.Budget{PerHour: 1, Burst: 2}
	f.Server.SetLimiter(ratelimit.New(nil).WithBudgets(map[ratelimit.Class]ratelimit.Budget{
		ratelimit.User: b, ratelimit.Session: b, ratelimit.Bot: b, ratelimit.Agent: b, ratelimit.Anonymous: b}))
	mux := http.NewServeMux()
	mux.Handle("/api/", server.New(f.Server))
	ts := httptest.NewServer(f.Server.RateLimit(mux))
	t.Cleanup(ts.Close)
	got := 0
	for range 6 {
		resp, _ := call{method: "GET", path: "/api/v1/repos/acme/widgets", token: fixture.TokenBob}.do(t, ts)
		if resp.StatusCode == http.StatusTooManyRequests {
			got++
		}
	}
	if got < 3 {
		t.Fatalf("429s: %d", got)
	}
	rows := stored(t, f, fixture.EnterpriseAcme, signals.APIRefused)
	if len(rows) != 1 || rows[0].Detail["code"] != "rate_limited" || rows[0].PrincipalID.String() != fixture.Bob || rows[0].OrgID == nil {
		t.Fatalf("rate limited %+v", rows)
	}
}

// TestSignalRefusedIP: a principal refused by an IP allowlist is an
// api.refused signal each time, and security.refused.ip in the audit log
// once an hour.
func TestSignalRefusedIP(t *testing.T) {
	t.Parallel()
	h := newSignalsHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	s, err := alice.SetOrgIPAllowlistWithResponse(ctx, "acme", client.IPAllowlist{Enabled: true,
		Entries: []client.IPAllowlistEntry{{Cidr: "127.0.0.1", Description: ptr("here")}, {Cidr: "10.0.0.0/8", Description: ptr("office")}}})
	want(t, "a list", s, err, 200)
	if _, err := h.srv.DB.Super.Exec(ctx, `DELETE FROM ip_allowlist_entries WHERE cidr = '127.0.0.1/32'`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		r, err := bob.GetRepositoryWithResponse(ctx, "acme", "widgets")
		want(t, "bob, outside it", r, err, 403)
	}
	rows := stored(t, h.srv, fixture.EnterpriseAcme, signals.APIRefused)
	if c := codes(rows); c["ip_not_allowed"] != 2 {
		t.Fatalf("refusals %v", c)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var n int
		if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event = 'security.refused.ip' AND actor_id = $1
			AND enterprise_id = $2 AND org_id = $3`, fixture.Bob, fixture.EnterpriseAcme, fixture.OrgAcme).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 1 {
			break
		}
		if n > 1 || time.Now().After(deadline) {
			t.Fatalf("security.refused.ip records: %d", n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
