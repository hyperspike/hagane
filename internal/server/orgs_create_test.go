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
