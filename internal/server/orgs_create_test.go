package server_test

import (
	"slices"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestCreateOrganization: an enterprise owner makes an org (in gitdb too)
// and owns it; others can't, and a taken name is refused.
func TestCreateOrganization(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, carol, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenCarol), h.as(fixture.TokenAgentBob)
	r, err := bob.CreateOrganizationWithResponse(ctx, "acme", client.CreateOrganization{Login: "beta"})
	want(t, "bob isn't an enterprise owner", r, err, 403)
	r, err = agent.CreateOrganizationWithResponse(ctx, "acme", client.CreateOrganization{Login: "beta"})
	want(t, "an agent", r, err, 403)
	r, err = carol.CreateOrganizationWithResponse(ctx, "acme", client.CreateOrganization{Login: "beta"})
	want(t, "another enterprise", r, err, 404)
	for _, taken := range []string{"acme", "Bob"} {
		r, err = alice.CreateOrganizationWithResponse(ctx, "acme", client.CreateOrganization{Login: taken})
		want(t, taken+" is taken", r, err, 409)
	}
	r, err = alice.CreateOrganizationWithResponse(ctx, "acme", client.CreateOrganization{Login: "Beta", Name: ptr("Beta team")})
	want(t, "alice makes Beta", r, err, 201)
	if r.JSON201.Login != "Beta" || r.JSON201.Name != "Beta team" || !slices.Contains(r.JSON201.ViewerPermissions, "org.repos.create") {
		t.Fatalf("org %+v", r.JSON201)
	}
	if !slices.Contains(h.srv.Git.Orgs, "beta") {
		t.Fatalf("gitdb orgs %v", h.srv.Git.Orgs)
	}
	// Alice owns it: she makes a repo there, and it's in her orgs.
	cr, err := alice.CreateOrgRepositoryWithResponse(ctx, "beta", nil, client.CreateRepository{Name: "first"})
	want(t, "a repo in beta", cr, err, 201)
	mine, err := alice.ListAuthenticatedUserOrgsWithResponse(ctx, nil)
	want(t, "alice's orgs", mine, err, 200)
	found := false
	for _, o := range mine.JSON200.Items {
		found = found || o.Login == "Beta"
	}
	if !found {
		t.Fatalf("orgs %+v", mine.JSON200.Items)
	}
	audited := false
	for _, a := range h.srv.Audit(t) {
		audited = audited || (a.Event == "org.created" && a.Actor == "alice" && a.Resource == "org:Beta")
	}
	if !audited {
		t.Fatal("no org.created audit record")
	}
}

// TestOrgProfile: owners rename an org; members don't. The signed-in
// user's enterprise permissions say who may create orgs, and the web
// app's top-level names are reserved.
func TestOrgProfile(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	name := "Acme, Inc."
	u, err := alice.UpdateOrganizationWithResponse(ctx, "acme", client.UpdateOrganization{Name: &name})
	want(t, "rename", u, err, 200)
	if u.JSON200.Name != name {
		t.Fatalf("name %q", u.JSON200.Name)
	}
	u, err = bob.UpdateOrganizationWithResponse(ctx, "acme", client.UpdateOrganization{Name: &name})
	want(t, "a member renames", u, err, 403)
	found := false
	for _, a := range h.srv.Audit(t) {
		found = found || (a.Event == "org.updated" && a.Actor == "alice")
	}
	if !found {
		t.Fatal("no org.updated record")
	}

	me, err := alice.GetAuthenticatedUserWithResponse(ctx)
	want(t, "alice", me, err, 200)
	if !slices.Contains(me.JSON200.EnterprisePermissions, "enterprise.orgs.create") {
		t.Fatalf("alice's %v", me.JSON200.EnterprisePermissions)
	}
	me, err = bob.GetAuthenticatedUserWithResponse(ctx)
	want(t, "bob", me, err, 200)
	if slices.Contains(me.JSON200.EnterprisePermissions, "enterprise.orgs.create") {
		t.Fatalf("bob's %v", me.JSON200.EnterprisePermissions)
	}

	for _, n := range []string{"organizations", "enterprises", "login", "new", "approvals"} {
		c, err := alice.CreateOrganizationWithResponse(ctx, "acme", client.CreateOrganization{Login: n})
		want(t, n, c, err, 409)
	}
}
