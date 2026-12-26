package server_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

type statused interface{ StatusCode() int }

func want(t *testing.T, what string, r statused, err error, status int) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if r.StatusCode() != status {
		body := ""
		if b, ok := r.(interface{ Bytes() []byte }); ok {
			body = string(b.Bytes())
		}
		t.Fatalf("%s: status %d, want %d %s", what, r.StatusCode(), status, body)
	}
}

// erin is in acme's enterprise but not the org: only a team makes her a
// member.
func addErin(t *testing.T, h *harness) (uuid.UUID, string) {
	t.Helper()
	id := uuid.New()
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO principals (id, enterprise_id, login, kind) VALUES ($1, $2, 'erin', 'user')`,
		id, fixture.EnterpriseAcme); err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO credentials (principal_id, kind, secret_hash) VALUES ($1, 'token', $2)`,
		id, fixture.Hash("tok-erin")); err != nil {
		t.Fatal(err)
	}
	return id, "tok-erin"
}

func TestTeams(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, erin := addErin(t, h)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)

	r0, err := h.as(erin).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "erin, before", r0, err, 404)
	l0, err := h.as(erin).ListTeamsWithResponse(ctx, "acme", nil)
	want(t, "erin lists teams, not a member", l0, err, 403)

	c, err := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "Platform Eng!"})
	want(t, "create", c, err, 201)
	if c.JSON201.Slug != "platform-eng" || c.JSON201.MembersCount != 0 {
		t.Fatalf("created %+v", c.JSON201)
	}
	if a := h.srv.Last(t); a.Event != "team.created" || a.Resource != "team:"+c.JSON201.Id.String() {
		t.Fatalf("audit %+v", a)
	}
	dup, err := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "x", Slug: ptr("platform-eng")})
	want(t, "duplicate slug", dup, err, 409)
	dc, err := dave.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "Dave's"})
	want(t, "member creates", dc, err, 403)
	ac, err := h.as(fixture.TokenAgentBob).CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "Agents"})
	want(t, "agent creates", ac, err, 403)
	cl, err := h.as(fixture.TokenCarol).ListTeamsWithResponse(ctx, "acme", nil)
	want(t, "other enterprise lists", cl, err, 403)

	m, err := alice.AddTeamMemberWithResponse(ctx, "acme", "platform-eng", "erin", client.SetTeamMember{})
	want(t, "add erin", m, err, 204)
	m, err = alice.AddTeamMemberWithResponse(ctx, "acme", "platform-eng", "erin", client.SetTeamMember{})
	want(t, "add erin again", m, err, 204)
	mc, err := alice.AddTeamMemberWithResponse(ctx, "acme", "platform-eng", "carol", client.SetTeamMember{})
	want(t, "add another enterprise's user", mc, err, 404)

	// A team member is an org member: she can list its teams.
	dl, err := h.as(erin).ListTeamsWithResponse(ctx, "acme", nil)
	want(t, "erin lists teams", dl, err, 200)
	if len(dl.JSON200.Items) != 1 || dl.JSON200.Items[0].MembersCount != 1 {
		t.Fatalf("teams %+v", dl.JSON200.Items)
	}
	r1, err := h.as(erin).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "erin, a member without a role", r1, err, 404)

	bad, err := alice.SetTeamRepositoryWithResponse(ctx, "acme", "platform-eng", "widgets", client.SetTeamRepository{Role: "bogus"})
	want(t, "unknown role", bad, err, 400)
	nr, err := alice.SetTeamRepositoryWithResponse(ctx, "acme", "platform-eng", "nope", client.SetTeamRepository{Role: "write"})
	want(t, "unknown repo", nr, err, 404)
	sr, err := alice.SetTeamRepositoryWithResponse(ctx, "acme", "platform-eng", "widgets", client.SetTeamRepository{Role: "read"})
	want(t, "grant read", sr, err, 200)

	r2, err := h.as(erin).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "erin reads widgets", r2, err, 200)
	b, err := h.as(erin).CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "erin", From: "main"})
	want(t, "erin, read, creates a branch", b, err, 403)

	sr, err = alice.SetTeamRepositoryWithResponse(ctx, "acme", "platform-eng", "widgets", client.SetTeamRepository{Role: "write"})
	want(t, "grant write", sr, err, 200)
	b, err = h.as(erin).CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "erin", From: "main"})
	want(t, "erin, write, creates a branch", b, err, 201)
	tr, err := alice.ListTeamRepositoriesWithResponse(ctx, "acme", "platform-eng", nil)
	want(t, "owner lists team repos", tr, err, 200)
	if len(tr.JSON200.Items) != 1 || tr.JSON200.Items[0] != (client.TeamRepository{Repository: "widgets", Role: "write"}) {
		t.Fatalf("team repos %+v", tr.JSON200.Items)
	}
	// A member who can't see widgets doesn't learn of it from the team.
	tr, err = dave.ListTeamRepositoriesWithResponse(ctx, "acme", "platform-eng", nil)
	want(t, "member lists team repos", tr, err, 200)
	if len(tr.JSON200.Items) != 0 {
		t.Fatalf("dave sees team repos %+v", tr.JSON200.Items)
	}

	rm, err := alice.RemoveTeamMemberWithResponse(ctx, "acme", "platform-eng", "erin")
	want(t, "remove erin", rm, err, 204)
	r3, err := h.as(erin).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "erin, removed", r3, err, 404)
	l3, err := h.as(erin).ListTeamsWithResponse(ctx, "acme", nil)
	want(t, "erin lists teams, removed", l3, err, 403)

	// Deleting the team takes its access away.
	m, err = alice.AddTeamMemberWithResponse(ctx, "acme", "platform-eng", "erin", client.SetTeamMember{})
	want(t, "add erin back", m, err, 204)
	del, err := alice.DeleteTeamWithResponse(ctx, "acme", "platform-eng")
	want(t, "delete", del, err, 204)
	r4, err := h.as(erin).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "erin, team deleted", r4, err, 404)
	g, err := alice.GetTeamWithResponse(ctx, "acme", "platform-eng")
	want(t, "get deleted", g, err, 404)
	again, err := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "Platform Eng"})
	want(t, "slug free again", again, err, 201)
	if again.JSON201.MembersCount != 0 {
		t.Fatalf("a new team with the slug has the old one's members: %+v", again.JSON201)
	}
}

func TestTeamIdpGroup(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	erinID, erin := addErin(t, h)
	alice := h.as(fixture.TokenAlice)
	su := h.srv.DB.Super

	var idp uuid.UUID
	if err := su.QueryRow(ctx, `INSERT INTO identity_providers (enterprise_id, slug, issuer, client_id)
		VALUES ($1, 'corp', 'https://idp.example', 'hagane') RETURNING id`, fixture.EnterpriseAcme).Scan(&idp); err != nil {
		t.Fatal(err)
	}
	var group, other uuid.UUID
	if err := su.QueryRow(ctx, `INSERT INTO idp_groups (enterprise_id, provider_id, display_name, created_at, updated_at)
		VALUES ($1, $2, 'eng', now(), now()) RETURNING id`, fixture.EnterpriseAcme, idp).Scan(&group); err != nil {
		t.Fatal(err)
	}
	var otherIdp uuid.UUID
	if err := su.QueryRow(ctx, `INSERT INTO identity_providers (enterprise_id, slug, issuer, client_id)
		VALUES ($1, 'other', 'https://idp.other', 'hagane') RETURNING id`, fixture.EnterpriseOther).Scan(&otherIdp); err != nil {
		t.Fatal(err)
	}
	if err := su.QueryRow(ctx, `INSERT INTO idp_groups (enterprise_id, provider_id, display_name, created_at, updated_at)
		VALUES ($1, $2, 'theirs', now(), now()) RETURNING id`, fixture.EnterpriseOther, otherIdp).Scan(&other); err != nil {
		t.Fatal(err)
	}

	gl, err := alice.ListOrgIdpGroupsWithResponse(ctx, "acme", nil)
	want(t, "list groups", gl, err, 200)
	if len(gl.JSON200.Items) != 1 || gl.JSON200.Items[0].Id != group || gl.JSON200.Items[0].Idp != "corp" {
		t.Fatalf("groups %+v", gl.JSON200.Items)
	}
	dg, err := h.as(fixture.TokenDave).ListOrgIdpGroupsWithResponse(ctx, "acme", nil)
	want(t, "member lists groups", dg, err, 403)

	c, err := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "Eng"})
	want(t, "create", c, err, 201)
	m, err := alice.AddTeamMemberWithResponse(ctx, "acme", "eng", "dave", client.SetTeamMember{})
	want(t, "add dave by hand", m, err, 204)
	sr, err := alice.SetTeamRepositoryWithResponse(ctx, "acme", "eng", "widgets", client.SetTeamRepository{Role: "read"})
	want(t, "grant read", sr, err, 200)

	lo, err := alice.LinkTeamIdpGroupWithResponse(ctx, "acme", "eng", client.LinkIdpGroup{GroupId: other})
	want(t, "link another enterprise's group", lo, err, 404)
	l, err := alice.LinkTeamIdpGroupWithResponse(ctx, "acme", "eng", client.LinkIdpGroup{GroupId: group})
	want(t, "link", l, err, 200)
	if l.JSON200.IdpGroup == nil || l.JSON200.IdpGroup.Id != group || l.JSON200.MembersCount != 0 {
		t.Fatalf("linked %+v", l.JSON200)
	}
	if a := h.srv.Last(t); a.Event != "team.group.linked" {
		t.Fatalf("audit %+v", a)
	}
	m, err = alice.AddTeamMemberWithResponse(ctx, "acme", "eng", "erin", client.SetTeamMember{})
	want(t, "add by hand to a linked team", m, err, 409)

	// SCIM puts erin in the group: she has the team's access.
	if _, err := su.Exec(ctx, `INSERT INTO idp_group_members (group_id, principal_id) VALUES ($1, $2)`, group, erinID); err != nil {
		t.Fatal(err)
	}
	r, err := h.as(erin).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "erin, in the group", r, err, 200)
	ms, err := alice.ListTeamMembersWithResponse(ctx, "acme", "eng", nil)
	want(t, "members", ms, err, 200)
	if len(ms.JSON200.Items) != 1 || ms.JSON200.Items[0].Login != "erin" {
		t.Fatalf("members %+v", ms.JSON200.Items)
	}

	// The group deleted (SCIM): the team has no members.
	if _, err := su.Exec(ctx, `UPDATE idp_groups SET deleted_at = now() WHERE id = $1`, group); err != nil {
		t.Fatal(err)
	}
	r, err = h.as(erin).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "erin, group deleted", r, err, 404)

	u, err := alice.UnlinkTeamIdpGroupWithResponse(ctx, "acme", "eng")
	want(t, "unlink", u, err, 200)
	if u.JSON200.IdpGroup != nil || u.JSON200.MembersCount != 0 {
		t.Fatalf("unlinked %+v: dave's hand-added membership came back", u.JSON200)
	}
}

// TestTeamMaintainers: a maintainer manages the team's members, name and
// description, and nothing an owner keeps: deleting it, its repos, its
// IdP group. RLS holds that line too.
func TestTeamMaintainers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	addErin(t, h)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)

	c, err := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "Ops"})
	want(t, "create", c, err, 201)
	m, err := alice.AddTeamMemberWithResponse(ctx, "acme", "ops", "dave", client.SetTeamMember{Role: ptr(client.Maintainer)})
	want(t, "dave as maintainer", m, err, 204)
	m, err = alice.AddTeamMemberWithResponse(ctx, "acme", "ops", "bob", client.SetTeamMember{})
	want(t, "bob as member", m, err, 204)

	ms, err := dave.ListTeamMembersWithResponse(ctx, "acme", "ops", nil)
	want(t, "members", ms, err, 200)
	roles := map[string]client.TeamRole{}
	for _, x := range ms.JSON200.Items {
		roles[x.Login] = x.Role
	}
	if roles["dave"] != client.Maintainer || roles["bob"] != client.Member {
		t.Fatalf("roles %v", roles)
	}

	m, err = bob.AddTeamMemberWithResponse(ctx, "acme", "ops", "erin", client.SetTeamMember{})
	want(t, "a member adds", m, err, 403)
	m, err = dave.AddTeamMemberWithResponse(ctx, "acme", "ops", "erin", client.SetTeamMember{})
	want(t, "the maintainer adds", m, err, 204)
	rm, err := dave.RemoveTeamMemberWithResponse(ctx, "acme", "ops", "bob")
	want(t, "the maintainer removes", rm, err, 204)
	u, err := dave.UpdateTeamWithResponse(ctx, "acme", "ops", client.UpdateTeam{Description: ptr("on call")})
	want(t, "the maintainer describes", u, err, 200)
	if u.JSON200.Description != "on call" {
		t.Fatalf("updated %+v", u.JSON200)
	}
	if a := h.srv.Last(t); a.Event != "team.updated" || a.Actor != "dave" {
		t.Fatalf("audit %+v", a)
	}

	d, err := dave.DeleteTeamWithResponse(ctx, "acme", "ops")
	want(t, "the maintainer deletes", d, err, 403)
	sr, err := dave.SetTeamRepositoryWithResponse(ctx, "acme", "ops", "handbook", client.SetTeamRepository{Role: "admin"})
	want(t, "the maintainer grants a repo", sr, err, 403)
	o, err := dave.AddTeamMemberWithResponse(ctx, "acme", "other", "erin", client.SetTeamMember{})
	want(t, "no such team", o, err, 404)
	cr, err := h.as(fixture.TokenCarol).AddTeamMemberWithResponse(ctx, "acme", "ops", "erin", client.SetTeamMember{})
	want(t, "another enterprise", cr, err, 404)

	// Under RLS, a maintainer can't delete or relink the team either.
	tx, err := h.srv.DB.App.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('hagane.principal_id', $1, true)`, fixture.Dave); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE teams SET deleted_at = now() WHERE slug = 'ops'`); err == nil ||
		!strings.Contains(err.Error(), "org.teams.write") {
		t.Fatalf("a maintainer soft-deletes the team in SQL: %v", err)
	}

	// No body at all is a member.
	req, _ := http.NewRequest(http.MethodPut, h.ts.URL+"/api/v1/orgs/acme/teams/ops/members/bob", nil)
	req.Header.Set("Authorization", "Bearer "+fixture.TokenDave)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != 204 {
		t.Fatalf("add with no body: %d", res.StatusCode)
	}

	// Demoted, dave is a plain member.
	m, err = alice.AddTeamMemberWithResponse(ctx, "acme", "ops", "dave", client.SetTeamMember{Role: ptr(client.Member)})
	want(t, "demote dave", m, err, 204)
	m, err = dave.AddTeamMemberWithResponse(ctx, "acme", "ops", "bob", client.SetTeamMember{})
	want(t, "demoted dave adds", m, err, 403)
	// An owner token narrowed to reading teams can't manage them.
	m, err = h.as(fixture.TokenBobReadOnly).AddTeamMemberWithResponse(ctx, "acme", "ops", "bob", client.SetTeamMember{})
	want(t, "read-only token", m, err, 403)
}

// TestNestedTeams: a team's members hold the repo roles of the teams above
// it, without being their members; the tree stays a tree, at most 8 deep,
// and only owners move teams in it.
func TestNestedTeams(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, erin := addErin(t, h)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	create := func(name, parent string) {
		t.Helper()
		body := client.CreateTeam{Name: name}
		if parent != "" {
			body.Parent = &parent
		}
		c, err := alice.CreateTeamWithResponse(ctx, "acme", body)
		want(t, "create "+name, c, err, 201)
		if c.JSON201.Parent == nil && parent != "" || c.JSON201.Parent != nil && *c.JSON201.Parent != parent {
			t.Fatalf("%s's parent %v, want %q", name, c.JSON201.Parent, parent)
		}
	}
	np, err := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "x", Parent: ptr("nope")})
	want(t, "an unknown parent", np, err, 400)
	create("eng", "")
	create("backend", "eng")
	create("db", "backend")

	m, err := alice.AddTeamMemberWithResponse(ctx, "acme", "db", "erin", client.SetTeamMember{})
	want(t, "erin on db", m, err, 204)
	m, err = alice.AddTeamMemberWithResponse(ctx, "acme", "db", "dave", client.SetTeamMember{Role: ptr(client.Maintainer)})
	want(t, "dave maintains db", m, err, 204)
	sr, err := alice.SetTeamRepositoryWithResponse(ctx, "acme", "eng", "widgets", client.SetTeamRepository{Role: "read"})
	want(t, "eng reads widgets", sr, err, 200)

	r, err := h.as(erin).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "erin reads through eng", r, err, 200)
	b, err := h.as(erin).CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "e", From: "main"})
	want(t, "erin, read only", b, err, 403)
	sr, err = alice.SetTeamRepositoryWithResponse(ctx, "acme", "backend", "widgets", client.SetTeamRepository{Role: "write"})
	want(t, "backend writes widgets", sr, err, 200)
	b, err = h.as(erin).CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "e", From: "main"})
	want(t, "erin writes through backend", b, err, 201)
	ms, err := alice.ListTeamMembersWithResponse(ctx, "acme", "eng", nil)
	want(t, "eng's members", ms, err, 200)
	if len(ms.JSON200.Items) != 0 {
		t.Fatalf("eng lists its children's members: %+v", ms.JSON200.Items)
	}

	u, err := alice.UpdateTeamWithResponse(ctx, "acme", "eng", client.UpdateTeam{Parent: ptr("db")})
	want(t, "eng under its own grandchild", u, err, 409)
	u, err = alice.UpdateTeamWithResponse(ctx, "acme", "eng", client.UpdateTeam{Parent: ptr("eng")})
	want(t, "eng under itself", u, err, 409)
	u, err = dave.UpdateTeamWithResponse(ctx, "acme", "db", client.UpdateTeam{Parent: ptr("")})
	want(t, "a maintainer moves the team", u, err, 403)
	u, err = dave.UpdateTeamWithResponse(ctx, "acme", "db", client.UpdateTeam{Name: ptr("Databases")})
	want(t, "a maintainer renames it", u, err, 200)
	d, err := alice.DeleteTeamWithResponse(ctx, "acme", "backend")
	want(t, "delete a team with children", d, err, 409)

	// 3 deep now; 5 more make 8, and a ninth is refused.
	parent := "db"
	for _, n := range []string{"l4", "l5", "l6", "l7", "l8"} {
		create(n, parent)
		parent = n
	}
	c, err := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "l9", Parent: ptr("l8")})
	want(t, "a ninth level", c, err, 409)
	// Moving a subtree counts its depth too: l4..l8 under l8 would be 13.
	create("side", "")
	u, err = alice.UpdateTeamWithResponse(ctx, "acme", "side", client.UpdateTeam{Parent: ptr("l8")})
	want(t, "side under l8, 9 deep", u, err, 409)
	u, err = alice.UpdateTeamWithResponse(ctx, "acme", "side", client.UpdateTeam{Parent: ptr("l7")})
	want(t, "side under l7, 8 deep", u, err, 200)
	if u.JSON200.Parent == nil || *u.JSON200.Parent != "l7" {
		t.Fatalf("moved %+v", u.JSON200)
	}

	// db to the root: erin keeps nothing on widgets.
	u, err = alice.UpdateTeamWithResponse(ctx, "acme", "db", client.UpdateTeam{Parent: ptr("")})
	want(t, "db to the root", u, err, 200)
	r, err = h.as(erin).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "erin, db at the root", r, err, 404)
	d, err = alice.DeleteTeamWithResponse(ctx, "acme", "backend")
	want(t, "delete backend, now childless", d, err, 204)
}
