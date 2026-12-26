package server_test

import (
	"slices"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

func TestRolesList(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	l, err := h.as(fixture.TokenDave).ListRolesWithResponse(ctx, "acme", &client.ListRolesParams{Level: ptr(client.RoleLevelRepo)})
	want(t, "a member lists repo roles", l, err, 200)
	var names []string
	for _, r := range l.JSON200.Items {
		names = append(names, r.Name)
		if !r.Builtin {
			t.Fatalf("custom role %+v", r)
		}
	}
	if !slices.Equal(names, []string{"admin", "maintain", "read", "write"}) {
		t.Fatalf("repo roles %v", names)
	}
	g, err := h.as(fixture.TokenDave).GetRoleWithResponse(ctx, "acme", client.RoleLevelOrg, "owner")
	want(t, "get owner", g, err, 200)
	if g.JSON200.RepoRole == nil || *g.JSON200.RepoRole != "admin" || !slices.Contains(g.JSON200.Permissions, "org.members.write") {
		t.Fatalf("owner %+v", g.JSON200)
	}
	for _, c := range []struct{ who, token string }{{"another enterprise", fixture.TokenCarol}, {"anonymous", ""}} {
		r, err := h.as(c.token).ListRolesWithResponse(ctx, "acme", nil)
		want(t, c.who+" lists acme's roles", r, err, 404)
	}
	// A page at a time, by level and name.
	p, err := h.as(fixture.TokenDave).ListRolesWithResponse(ctx, "acme", &client.ListRolesParams{Limit: ptr(client.LimitParam(3))})
	want(t, "first page", p, err, 200)
	if len(p.JSON200.Items) != 3 || p.JSON200.NextCursor == nil {
		t.Fatalf("page %+v", p.JSON200)
	}
	p2, err := h.as(fixture.TokenDave).ListRolesWithResponse(ctx, "acme", &client.ListRolesParams{Limit: ptr(client.LimitParam(3)), Cursor: p.JSON200.NextCursor})
	want(t, "second page", p2, err, 200)
	if p2.JSON200.Items[0].Name == p.JSON200.Items[2].Name && p2.JSON200.Items[0].Level == p.JSON200.Items[2].Level {
		t.Fatal("pages overlap")
	}
}

func TestCustomRoles(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, erin := addErin(t, h)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	triage := client.CreateRole{Level: client.CreateRoleLevelRepo, Name: "triage", Description: ptr("Branches, no settings."),
		Permissions: []string{"repo.metadata.read", "repo.contents.read", "repo.branches.write", "repo.contents.read"}}

	dc, err := dave.CreateRoleWithResponse(ctx, "acme", triage)
	want(t, "a member creates a role", dc, err, 403)
	ac, err := h.as(fixture.TokenAgentBob).CreateRoleWithResponse(ctx, "acme", triage)
	want(t, "an agent creates a role", ac, err, 403)
	cc, err := h.as(fixture.TokenCarol).CreateRoleWithResponse(ctx, "acme", triage)
	want(t, "another enterprise creates a role", cc, err, 404)
	bad := triage
	bad.Permissions = []string{"repo.contents.read", "org.teams.read", "repo.nonsense"}
	br, err := alice.CreateRoleWithResponse(ctx, "acme", bad)
	want(t, "org and unknown permissions in a repo role", br, err, 400)
	shadow := triage
	shadow.Name = "admin"
	sr, err := alice.CreateRoleWithResponse(ctx, "acme", shadow)
	want(t, "a built-in name", sr, err, 409)
	carry := triage
	carry.RepoRole = ptr("read")
	cr, err := alice.CreateRoleWithResponse(ctx, "acme", carry)
	want(t, "a repo role carrying a repo role", cr, err, 400)

	c, err := alice.CreateRoleWithResponse(ctx, "acme", triage)
	want(t, "create triage", c, err, 201)
	if c.JSON201.Builtin || !slices.Equal(c.JSON201.Permissions, []string{"repo.branches.write", "repo.contents.read", "repo.metadata.read"}) {
		t.Fatalf("triage %+v", c.JSON201)
	}
	if a := h.srv.Last(t); a.Event != "role.created" {
		t.Fatalf("audit %+v", a)
	}
	dup, err := alice.CreateRoleWithResponse(ctx, "acme", triage)
	want(t, "create triage again", dup, err, 409)

	// It is given as built-in roles are: here to a collaborator.
	m, err := alice.SetOrgMemberWithResponse(ctx, "acme", "erin", client.SetOrgMember{})
	want(t, "erin joins", m, err, 200)
	sc, err := alice.SetCollaboratorWithResponse(ctx, "acme", "widgets", "erin", client.SetCollaborator{Role: "triage"})
	want(t, "erin triages", sc, err, 200)
	b, err := h.as(erin).CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "t1", From: "main"})
	want(t, "erin creates a branch", b, err, 201)
	d, err := h.as(erin).DeleteBranchWithResponse(ctx, "acme", "widgets", "t1", nil)
	want(t, "erin deletes a branch", d, err, 403)

	// Changing it changes erin's access at once.
	perms := []string{"repo.metadata.read", "repo.contents.read"}
	u, err := alice.UpdateRoleWithResponse(ctx, "acme", client.RoleLevelRepo, "triage", client.UpdateRole{Permissions: &perms})
	want(t, "narrow triage", u, err, 200)
	b, err = h.as(erin).CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "t2", From: "main"})
	want(t, "erin, narrowed, creates a branch", b, err, 403)
	bu, err := alice.UpdateRoleWithResponse(ctx, "acme", client.RoleLevelRepo, "admin", client.UpdateRole{Permissions: &perms})
	want(t, "change a built-in role", bu, err, 409)

	del, err := alice.DeleteRoleWithResponse(ctx, "acme", client.RoleLevelRepo, "triage")
	want(t, "delete triage, held", del, err, 409)
	rc, err := alice.RemoveCollaboratorWithResponse(ctx, "acme", "widgets", "erin")
	want(t, "erin no longer triages", rc, err, 204)
	del, err = alice.DeleteRoleWithResponse(ctx, "acme", client.RoleLevelRepo, "triage")
	want(t, "delete triage", del, err, 204)
	g, err := alice.GetRoleWithResponse(ctx, "acme", client.RoleLevelRepo, "triage")
	want(t, "get deleted", g, err, 404)
}

func TestCustomOrgRoles(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, erin := addErin(t, h)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)

	// An org role that manages people, and one that reads every repo.
	people := client.CreateRole{Level: client.CreateRoleLevelOrg, Name: "people",
		Permissions: []string{"org.repos.list", "org.members.read", "org.members.write", "org.teams.read",
			"org.bots.read", "org.agents.read", "org.agents.create", "org.projects.create", "org.channels.create"}}
	c, err := alice.CreateRoleWithResponse(ctx, "acme", people)
	want(t, "create people", c, err, 201)
	auditor := client.CreateRole{Level: client.CreateRoleLevelOrg, Name: "auditor", RepoRole: ptr("read"),
		Permissions: []string{"org.repos.list", "org.members.read"}}
	c, err = alice.CreateRoleWithResponse(ctx, "acme", auditor)
	want(t, "create auditor", c, err, 201)
	if c.JSON201.RepoRole == nil || *c.JSON201.RepoRole != "read" {
		t.Fatalf("auditor %+v", c.JSON201)
	}

	m, err := alice.SetOrgMemberWithResponse(ctx, "acme", "dave", client.SetOrgMember{Role: ptr("people")})
	want(t, "dave manages people", m, err, 200)
	m, err = dave.SetOrgMemberWithResponse(ctx, "acme", "erin", client.SetOrgMember{})
	want(t, "dave adds erin", m, err, 200)
	// Dave can give only what he holds.
	m, err = dave.SetOrgMemberWithResponse(ctx, "acme", "erin", client.SetOrgMember{Role: ptr("owner")})
	want(t, "dave makes erin an owner", m, err, 403)
	m, err = dave.SetOrgMemberWithResponse(ctx, "acme", "erin", client.SetOrgMember{Role: ptr("auditor")})
	want(t, "dave gives a role carrying repo read", m, err, 403)
	m, err = dave.SetOrgMemberWithResponse(ctx, "acme", "erin", client.SetOrgMember{Role: ptr("people")})
	want(t, "dave gives his own role", m, err, 200)

	// A carried repo role reaches every repo of the org.
	r, err := h.as(erin).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "erin, people, private repo", r, err, 404)
	m, err = alice.SetOrgMemberWithResponse(ctx, "acme", "erin", client.SetOrgMember{Role: ptr("auditor")})
	want(t, "erin audits", m, err, 200)
	r, err = h.as(erin).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "erin, auditor, private repo", r, err, 200)
	repoRole := ""
	u, err := alice.UpdateRoleWithResponse(ctx, "acme", client.RoleLevelOrg, "auditor", client.UpdateRole{RepoRole: &repoRole})
	want(t, "auditor carries nothing", u, err, 200)
	r, err = h.as(erin).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "erin, auditor without repo read", r, err, 404)

	del, err := alice.DeleteRoleWithResponse(ctx, "acme", client.RoleLevelRepo, "read")
	want(t, "delete a built-in role", del, err, 409)
}
