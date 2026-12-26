package server_test

import (
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/store/db"
)

// TestIPAllowlists: an org's owners turn its list on (never one that shuts
// them out); from outside it a member reaches only what the public can,
// and is told why. The enterprise's list holds for its orgs and for the
// enterprise's own settings, and the CLI turns a list off.
func TestIPAllowlists(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)

	g, err := alice.GetOrgIPAllowlistWithResponse(ctx, "acme")
	want(t, "the list", g, err, 200)
	if g.JSON200.Enabled || len(g.JSON200.Entries) != 0 || g.JSON200.YourIp == nil || *g.JSON200.YourIp != "127.0.0.1" {
		t.Fatalf("a new list: %+v", g.JSON200)
	}
	b, err := bob.GetOrgIPAllowlistWithResponse(ctx, "acme")
	want(t, "a member reads it", b, err, 403)

	entry := func(c string) client.IPAllowlistEntry {
		return client.IPAllowlistEntry{Cidr: c, Description: ptr("office")}
	}
	s, err := alice.SetOrgIPAllowlistWithResponse(ctx, "acme", client.IPAllowlist{Enabled: true, Entries: []client.IPAllowlistEntry{entry("10.0.0.0/8")}})
	want(t, "a list without her address", s, err, 409)
	if code(t, s.Body) != "lockout" {
		t.Fatalf("code %s", s.Body)
	}
	s, err = alice.SetOrgIPAllowlistWithResponse(ctx, "acme", client.IPAllowlist{Enabled: true, Entries: []client.IPAllowlistEntry{entry("not a network")}})
	want(t, "garbage", s, err, 400)
	s, err = alice.SetOrgIPAllowlistWithResponse(ctx, "acme", client.IPAllowlist{Enabled: true,
		Entries: []client.IPAllowlistEntry{entry("10.1.2.3/8"), entry("127.0.0.1"), entry("2001:db8::/32")}})
	want(t, "a list with it", s, err, 200)
	if l := s.JSON200; !l.Enabled || len(l.Entries) != 3 || l.Entries[0].Cidr != "10.0.0.0/8" || l.Entries[1].Cidr != "127.0.0.1/32" {
		t.Fatalf("the list: %+v", l)
	}
	if a := h.srv.Last(t); a.Event != "org.ipallowlist.updated" {
		t.Fatalf("audit %+v", a)
	}
	r, err := bob.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "bob, inside it", r, err, 200)

	// The address moves out of the list.
	if _, err := h.srv.DB.Super.Exec(ctx, `DELETE FROM ip_allowlist_entries WHERE cidr = '127.0.0.1/32'`); err != nil {
		t.Fatal(err)
	}
	r, err = bob.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "bob, outside it", r, err, 403)
	if code(t, r.Body) != "ip_not_allowed" {
		t.Fatalf("code %s", r.Body)
	}
	pub, err := bob.GetRepositoryWithResponse(ctx, "acme", "site")
	want(t, "a public repo, outside it", pub, err, 200)
	tm, err := bob.ListTeamsWithResponse(ctx, "acme", nil)
	want(t, "the org's teams, outside it", tm, err, 403)
	cr, err := h.as(fixture.TokenCarol).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "another enterprise's user, as before", cr, err, 404)
	g, err = alice.GetOrgIPAllowlistWithResponse(ctx, "acme")
	want(t, "the owner, outside it", g, err, 403)

	qs := db.New(h.srv.DB.Super)
	if done, err := qs.DisableIPAllowlist(ctx, db.DisableIPAllowlistParams{Enterprise: "acme", OrgLogin: "acme"}); err != nil || !done {
		t.Fatalf("disable: %v %v", done, err)
	}
	r, err = bob.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "bob, the list off", r, err, 200)

	// The enterprise's list.
	e, err := alice.SetEnterpriseIPAllowlistWithResponse(ctx, "acme", client.IPAllowlist{Enabled: true, Entries: []client.IPAllowlistEntry{entry("127.0.0.0/8")}})
	want(t, "the enterprise's list", e, err, 200)
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE ip_allowlist_entries SET cidr = '10.0.0.0/8' WHERE org_id IS NULL`); err != nil {
		t.Fatal(err)
	}
	r, err = bob.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "bob, outside the enterprise's", r, err, 403)
	eg, err := alice.GetEnterpriseIPAllowlistWithResponse(ctx, "acme")
	want(t, "the enterprise's owner, outside it", eg, err, 403)
	if code(t, eg.Body) != "ip_not_allowed" {
		t.Fatalf("code %s", eg.Body)
	}
	if done, err := qs.DisableIPAllowlist(ctx, db.DisableIPAllowlistParams{Enterprise: "acme"}); err != nil || !done {
		t.Fatalf("disable the enterprise's: %v %v", done, err)
	}
	eg, err = alice.GetEnterpriseIPAllowlistWithResponse(ctx, "acme")
	want(t, "the enterprise's owner, the list off", eg, err, 200)
}
