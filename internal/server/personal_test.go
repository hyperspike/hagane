package server_test

import (
	"slices"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

func TestPersonalRepositories(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob, dave, carol := h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenCarol)

	key := &client.CreateUserRepositoryParams{IdempotencyKey: ptr(client.IdempotencyKeyParam("p-1"))}
	c, err := bob.CreateUserRepositoryWithResponse(ctx, key, client.CreateRepository{Name: "Notes", AutoInit: ptr(true)})
	want(t, "a personal repo", c, err, 201)
	r := c.JSON201
	if r.FullName != "bob/Notes" || r.Owner.Kind != client.OwnerRefKindUser || r.Owner.Login != "bob" || r.Owner.Id.String() != fixture.Bob ||
		r.Visibility != "private" {
		t.Fatalf("repo %+v", r)
	}
	if a := h.srv.Last(t); a.Event != "repo.created" || a.Resource != "repo:"+r.Id.String() {
		t.Fatalf("audit %+v", a)
	}
	// bob wasn't in gitdb (no sync-gitdb-users yet, as for someone an
	// identity provider just signed in): his repo made his gitdb user, and
	// with it his personal org, not a plain org that would take his name.
	if _, ok := h.srv.Git.UserIDs["bob"]; !ok || !slices.Contains(h.srv.Git.Orgs, "bob") {
		t.Fatalf("gitdb users %v, orgs %v", h.srv.Git.UserIDs, h.srv.Git.Orgs)
	}
	again, err := bob.CreateUserRepositoryWithResponse(ctx, key, client.CreateRepository{Name: "Notes", AutoInit: ptr(true)})
	want(t, "a replay", again, err, 201)
	if again.JSON201.Id != r.Id {
		t.Fatalf("replay made another: %v", again.JSON201.Id)
	}
	dup, err := bob.CreateUserRepositoryWithResponse(ctx, nil, client.CreateRepository{Name: "notes"})
	want(t, "the same name", dup, err, 409)
	pub := client.Visibility("internal")
	c, err = bob.CreateUserRepositoryWithResponse(ctx, nil, client.CreateRepository{Name: "dotfiles", Visibility: &pub})
	want(t, "an internal one", c, err, 201)

	// It's bob's: he administers it, and others see it as its visibility says.
	g, err := bob.GetRepositoryWithResponse(ctx, "bob", "notes")
	want(t, "bob reads it", g, err, 200)
	if !slicesHas(*g.JSON200.ViewerPermissions, "repo.delete") {
		t.Fatalf("bob's permissions %v", g.JSON200.ViewerPermissions)
	}
	g, err = dave.GetRepositoryWithResponse(ctx, "bob", "notes")
	want(t, "dave, private", g, err, 404)
	g, err = dave.GetRepositoryWithResponse(ctx, "bob", "dotfiles")
	want(t, "dave, internal", g, err, 200)
	g, err = carol.GetRepositoryWithResponse(ctx, "bob", "dotfiles")
	want(t, "another enterprise", g, err, 404)

	l, err := dave.ListUserRepositoriesWithResponse(ctx, "bob", nil)
	want(t, "dave lists bob's", l, err, 200)
	if names(l.JSON200.Items) != "dotfiles" {
		t.Fatalf("dave sees %s", names(l.JSON200.Items))
	}
	l, err = bob.ListUserRepositoriesWithResponse(ctx, "bob", nil)
	want(t, "bob lists his", l, err, 200)
	if names(l.JSON200.Items) != "Notes,dotfiles" {
		t.Fatalf("bob sees %s", names(l.JSON200.Items))
	}
	l, err = bob.ListUserRepositoriesWithResponse(ctx, "dave", nil)
	want(t, "a user with none", l, err, 200)
	if len(l.JSON200.Items) != 0 {
		t.Fatalf("dave's %+v", l.JSON200.Items)
	}
	l, err = bob.ListUserRepositoriesWithResponse(ctx, "nobody", nil)
	want(t, "no such user", l, err, 404)
	l, err = carol.ListUserRepositoriesWithResponse(ctx, "bob", nil)
	want(t, "another enterprise's user", l, err, 404)

	// The personal org is no org.
	o, err := bob.GetOrganizationWithResponse(ctx, "bob")
	want(t, "the personal org", o, err, 404)
	mo, err := bob.ListAuthenticatedUserOrgsWithResponse(ctx, nil)
	want(t, "bob's orgs", mo, err, 200)
	for _, x := range mo.JSON200.Items {
		if x.Login == "bob" {
			t.Fatal("the personal org is listed among bob's orgs")
		}
	}

	// A collaborator needs no membership.
	sc, err := bob.SetCollaboratorWithResponse(ctx, "bob", "notes", "dave", client.SetCollaborator{Role: "write"})
	want(t, "dave as a collaborator", sc, err, 200)
	g, err = dave.GetRepositoryWithResponse(ctx, "bob", "notes")
	want(t, "dave, a collaborator", g, err, 200)
	if !slicesHas(*g.JSON200.ViewerPermissions, "repo.branches.write") || slicesHas(*g.JSON200.ViewerPermissions, "repo.delete") {
		t.Fatalf("dave's permissions %v", g.JSON200.ViewerPermissions)
	}
	lc, err := bob.ListCollaboratorsWithResponse(ctx, "bob", "notes", nil)
	want(t, "bob's collaborators", lc, err, 200)
	if len(lc.JSON200.Items) != 1 || lc.JSON200.Items[0].Login != "dave" || !lc.JSON200.Items[0].Active {
		t.Fatalf("collaborators %+v", lc.JSON200.Items)
	}
	sc, err = dave.SetCollaboratorWithResponse(ctx, "bob", "notes", "carol", client.SetCollaborator{Role: "read"})
	want(t, "a writer grants", sc, err, 403)

	// An agent may not, nor may an org take a user's login.
	ag, err := h.as(fixture.TokenAgentBob).CreateUserRepositoryWithResponse(ctx, nil, client.CreateRepository{Name: "x"})
	want(t, "an agent", ag, err, 403)
	co, err := h.as(fixture.TokenAlice).CreateOrganizationWithResponse(ctx, "acme", client.CreateOrganization{Login: "Dave"})
	want(t, "an org with a user's login", co, err, 409)

	// Deleted, it's listed as deleted to its owner alone, and restorable.
	deleted := &client.ListUserRepositoriesParams{State: ptr(client.ListUserRepositoriesParamsStateDeleted)}
	d, err := bob.DeleteRepositoryWithResponse(ctx, "bob", "dotfiles")
	want(t, "bob deletes dotfiles", d, err, 204)
	l, err = bob.ListUserRepositoriesWithResponse(ctx, "bob", deleted)
	want(t, "bob's deleted", l, err, 200)
	if names(l.JSON200.Items) != "dotfiles" || l.JSON200.Items[0].DeletedAt == nil {
		t.Fatalf("bob's deleted %+v", l.JSON200.Items)
	}
	l, err = dave.ListUserRepositoriesWithResponse(ctx, "bob", deleted)
	want(t, "dave lists bob's deleted", l, err, 200)
	if len(l.JSON200.Items) != 0 {
		t.Fatalf("dave sees bob's deleted %+v", l.JSON200.Items)
	}
	l, err = bob.ListUserRepositoriesWithResponse(ctx, "bob", nil)
	want(t, "bob's after the delete", l, err, 200)
	if names(l.JSON200.Items) != "Notes" {
		t.Fatalf("bob's after the delete %s", names(l.JSON200.Items))
	}
	rs, err := bob.RestoreRepositoryWithResponse(ctx, "bob", "dotfiles")
	want(t, "bob restores dotfiles", rs, err, 200)
	l, err = bob.ListUserRepositoriesWithResponse(ctx, "bob", nil)
	want(t, "bob's after the restore", l, err, 200)
	if names(l.JSON200.Items) != "Notes,dotfiles" {
		t.Fatalf("bob's after the restore %s", names(l.JSON200.Items))
	}
}

func TestPersonalForksAndTransfers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob, dave, alice := h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenAlice)

	// With no org named, a fork is the caller's.
	f, err := dave.CreateForkWithResponse(ctx, "acme", "site", nil, client.CreateFork{})
	want(t, "a personal fork", f, err, 202)
	if f.JSON202.FullName != "dave/site" || f.JSON202.Owner.Kind != client.OwnerRefKindUser {
		t.Fatalf("fork %+v", f.JSON202)
	}
	g, err := dave.GetRepositoryWithResponse(ctx, "dave", "site")
	want(t, "dave reads his fork", g, err, 200)

	// A personal repo moves to an org; no repo moves to a user.
	c, err := bob.CreateUserRepositoryWithResponse(ctx, nil, client.CreateRepository{Name: "tool"})
	want(t, "a personal repo", c, err, 201)
	tr, err := bob.TransferRepositoryWithResponse(ctx, "bob", "tool", nil, client.CreateTransfer{NewOwner: "dave"})
	want(t, "to a user", tr, err, 404)
	tr, err = bob.TransferRepositoryWithResponse(ctx, "bob", "tool", nil, client.CreateTransfer{NewOwner: "acme"})
	want(t, "to acme", tr, err, 202)
	if tr.JSON202.From.Kind != client.OwnerRefKindUser || tr.JSON202.From.Login != "bob" || tr.JSON202.To.Login != "acme" {
		t.Fatalf("offer %+v", tr.JSON202)
	}
	a, err := alice.AcceptRepositoryTransferWithResponse(ctx, "acme", tr.JSON202.Id, client.AcceptTransfer{})
	want(t, "acme accepts", a, err, 200)
	g, err = alice.GetRepositoryWithResponse(ctx, "acme", "tool")
	want(t, "acme's now", g, err, 200)
	if g.JSON200.Owner.Kind != client.OwnerRefKindOrg {
		t.Fatalf("owner %+v", g.JSON200.Owner)
	}
}

func slicesHas[T comparable](s []T, v T) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func names(rs []client.Repository) string {
	out := ""
	for i, r := range rs {
		if i > 0 {
			out += ","
		}
		out += r.Name
	}
	return out
}

// TestPersonalRepositoryPlainOrg: where gitdb already holds a plain org
// with the user's name, made before personal repos made the user, a
// personal repo still goes in it.
func TestPersonalRepositoryPlainOrg(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.srv.Git.Orgs = append(h.srv.Git.Orgs, "dave")
	c, err := h.as(fixture.TokenDave).CreateUserRepositoryWithResponse(ctx, nil, client.CreateRepository{Name: "notes"})
	want(t, "a personal repo", c, err, 201)
	if _, ok := h.srv.Git.UserIDs["dave"]; ok {
		t.Fatalf("gitdb users %v: the org has the name", h.srv.Git.UserIDs)
	}
}
