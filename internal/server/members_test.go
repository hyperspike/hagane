package server_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

func memberLogins(t *testing.T, h *harness, token string) map[string]client.OrgMember {
	t.Helper()
	r, err := h.as(token).ListOrgMembersWithResponse(ctx, "acme", nil)
	want(t, "list members", r, err, 200)
	out := map[string]client.OrgMember{}
	for _, m := range r.JSON200.Items {
		out[m.Login] = m
	}
	return out
}

func TestOrgMembers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	erinID, erin := addErin(t, h)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)

	ms := memberLogins(t, h, fixture.TokenDave)
	if len(ms) != 4 || ms["alice"].Role != "owner" || ms["dave"].Role != "member" || !ms["dave"].Direct ||
		ms["agent-bob"].Kind != client.OrgMemberKindAgent {
		t.Fatalf("members %+v", ms)
	}
	cl, err := h.as(fixture.TokenCarol).ListOrgMembersWithResponse(ctx, "acme", nil)
	want(t, "other enterprise lists members", cl, err, 403)
	el, err := h.as(erin).ListOrgMembersWithResponse(ctx, "acme", nil)
	want(t, "non-member lists members", el, err, 403)

	dm, err := dave.SetOrgMemberWithResponse(ctx, "acme", "erin", client.SetOrgMember{})
	want(t, "member adds", dm, err, 403)
	am, err := h.as(fixture.TokenAgentBob).SetOrgMemberWithResponse(ctx, "acme", "erin", client.SetOrgMember{})
	want(t, "agent adds", am, err, 403)
	cm, err := alice.SetOrgMemberWithResponse(ctx, "acme", "carol", client.SetOrgMember{})
	want(t, "add another enterprise's user", cm, err, 404)
	bad, err := alice.SetOrgMemberWithResponse(ctx, "acme", "erin", client.SetOrgMember{Role: ptr("bogus")})
	want(t, "unknown role", bad, err, 400)
	bad, err = alice.SetOrgMemberWithResponse(ctx, "acme", "erin", client.SetOrgMember{Role: ptr("viewer")})
	want(t, "viewer", bad, err, 400)

	m, err := alice.SetOrgMemberWithResponse(ctx, "acme", "erin", client.SetOrgMember{})
	want(t, "add erin", m, err, 200)
	if m.JSON200.Role != "member" || !m.JSON200.Direct {
		t.Fatalf("erin %+v", m.JSON200)
	}
	if a := h.srv.Last(t); a.Event != "org.member.set" || a.Resource != "principal:"+erinID.String() {
		t.Fatalf("audit %+v", a)
	}
	el, err = h.as(erin).ListOrgMembersWithResponse(ctx, "acme", nil)
	want(t, "erin lists members", el, err, 200)
	// A member sees internal repos, not private ones.
	r, err := h.as(erin).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "erin, a member, private repo", r, err, 404)

	// The org keeps an owner.
	self, err := alice.SetOrgMemberWithResponse(ctx, "acme", "alice", client.SetOrgMember{Role: ptr("member")})
	want(t, "the last owner demotes herself", self, err, 409)
	rm, err := alice.RemoveOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "the last owner leaves", rm, err, 409)
	m, err = alice.SetOrgMemberWithResponse(ctx, "acme", "bob", client.SetOrgMember{Role: ptr("owner")})
	want(t, "make bob an owner", m, err, 200)
	self, err = alice.SetOrgMemberWithResponse(ctx, "acme", "alice", client.SetOrgMember{Role: ptr("member")})
	want(t, "alice steps down", self, err, 200)
	again, err := alice.SetOrgMemberWithResponse(ctx, "acme", "erin", client.SetOrgMember{Role: ptr("owner")})
	want(t, "alice, no longer an owner", again, err, 403)
	back, err := h.as(fixture.TokenBob).SetOrgMemberWithResponse(ctx, "acme", "alice", client.SetOrgMember{Role: ptr("owner")})
	want(t, "bob makes alice an owner again", back, err, 200)

	// A team's member is a member too, not a direct one.
	c, err := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "Ops"})
	want(t, "create team", c, err, 201)
	rm, err = alice.RemoveOrgMemberWithResponse(ctx, "acme", "erin")
	want(t, "remove erin", rm, err, 204)
	if a := h.srv.Last(t); a.Event != "org.member.removed" {
		t.Fatalf("audit %+v", a)
	}
	n := len(h.srv.Audit(t))
	rm, err = alice.RemoveOrgMemberWithResponse(ctx, "acme", "erin")
	want(t, "remove erin again", rm, err, 204)
	if len(h.srv.Audit(t)) != n {
		t.Fatal("a removal that changed nothing was audited")
	}
	tm, err := alice.AddTeamMemberWithResponse(ctx, "acme", "ops", "erin", client.SetTeamMember{})
	want(t, "erin joins a team", tm, err, 204)
	if e := memberLogins(t, h, fixture.TokenAlice)["erin"]; e.Direct || e.Role != "member" {
		t.Fatalf("erin through a team %+v", e)
	}
	g, err := alice.GetOrgMemberWithResponse(ctx, "acme", "erin")
	want(t, "get erin", g, err, 200)
	g, err = alice.GetOrgMemberWithResponse(ctx, "acme", "carol")
	want(t, "get a non-member", g, err, 404)
}

func TestOrgMemberRemovalTakesAccess(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)

	c, err := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "Ops"})
	want(t, "create team", c, err, 201)
	tm, err := alice.AddTeamMemberWithResponse(ctx, "acme", "ops", "dave", client.SetTeamMember{})
	want(t, "dave joins", tm, err, 204)
	sc, err := alice.SetCollaboratorWithResponse(ctx, "acme", "widgets", "dave", client.SetCollaborator{Role: "write"})
	want(t, "dave collaborates", sc, err, 200)
	r, err := dave.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "dave reads widgets", r, err, 200)

	rm, err := alice.RemoveOrgMemberWithResponse(ctx, "acme", "dave")
	want(t, "remove dave", rm, err, 204)
	r, err = dave.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "dave, removed", r, err, 404)
	tl, err := alice.ListTeamMembersWithResponse(ctx, "acme", "ops", nil)
	want(t, "team members", tl, err, 200)
	if len(tl.JSON200.Items) != 0 {
		t.Fatalf("dave is still on the team: %+v", tl.JSON200.Items)
	}
	// Coming back restores nothing.
	m, err := alice.SetOrgMemberWithResponse(ctx, "acme", "dave", client.SetOrgMember{})
	want(t, "dave back", m, err, 200)
	r, err = dave.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "dave, back", r, err, 404)

	// One on a team linked to an IdP group leaves through the IdP.
	erinID, _ := addErin(t, h)
	su := h.srv.DB.Super
	var idp, group uuid.UUID
	if err := su.QueryRow(ctx, `INSERT INTO identity_providers (enterprise_id, slug, issuer, client_id)
		VALUES ($1, 'corp', 'https://idp.example', 'hagane') RETURNING id`, fixture.EnterpriseAcme).Scan(&idp); err != nil {
		t.Fatal(err)
	}
	if err := su.QueryRow(ctx, `INSERT INTO idp_groups (enterprise_id, provider_id, display_name, created_at, updated_at)
		VALUES ($1, $2, 'eng', now(), now()) RETURNING id`, fixture.EnterpriseAcme, idp).Scan(&group); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `INSERT INTO idp_group_members (group_id, principal_id) VALUES ($1, $2)`, group, erinID); err != nil {
		t.Fatal(err)
	}
	l, err := alice.LinkTeamIdpGroupWithResponse(ctx, "acme", "ops", client.LinkIdpGroup{GroupId: group})
	want(t, "link", l, err, 200)
	rm, err = alice.RemoveOrgMemberWithResponse(ctx, "acme", "erin")
	want(t, "remove erin, IdP-managed", rm, err, 409)
}

func TestCollaborators(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, erin := addErin(t, h)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)

	nm, err := alice.SetCollaboratorWithResponse(ctx, "acme", "widgets", "erin", client.SetCollaborator{Role: "write"})
	want(t, "a non-member", nm, err, 409)
	m, err := alice.SetOrgMemberWithResponse(ctx, "acme", "erin", client.SetOrgMember{})
	want(t, "erin joins acme", m, err, 200)

	bad, err := alice.SetCollaboratorWithResponse(ctx, "acme", "widgets", "erin", client.SetCollaborator{Role: "owner"})
	want(t, "an org role", bad, err, 400)
	bc, err := bob.SetCollaboratorWithResponse(ctx, "acme", "widgets", "erin", client.SetCollaborator{Role: "read"})
	want(t, "a writer gives a role", bc, err, 403)
	sc, err := h.as(fixture.TokenAliceWidgetsOnly).SetCollaboratorWithResponse(ctx, "acme", "widgets", "erin",
		client.SetCollaborator{Role: "read"})
	want(t, "a token without repo:admin", sc, err, 403)
	if code(t, sc.Body) != "insufficient_scope" {
		t.Fatalf("code %s", sc.Body)
	}

	sc, err = alice.SetCollaboratorWithResponse(ctx, "acme", "widgets", "erin", client.SetCollaborator{Role: "write"})
	want(t, "erin writes", sc, err, 200)
	if *sc.JSON200 != (client.Collaborator{Login: "erin", Kind: client.CollaboratorKindUser, Role: "write", Active: true}) {
		t.Fatalf("collaborator %+v", sc.JSON200)
	}
	if a := h.srv.Last(t); a.Event != "repo.collaborator.set" || a.Resource != "repo:"+fixture.RepoWidgets {
		t.Fatalf("audit %+v", a)
	}
	b, err := h.as(erin).CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "erin", From: "main"})
	want(t, "erin creates a branch", b, err, 201)

	l, err := bob.ListCollaboratorsWithResponse(ctx, "acme", "widgets", nil)
	want(t, "a writer lists", l, err, 200)
	var logins []string
	for _, c := range l.JSON200.Items {
		logins = append(logins, c.Login)
	}
	if len(logins) != 3 || logins[0] != "agent-bob" || logins[1] != "bob" || logins[2] != "erin" {
		t.Fatalf("collaborators %v", logins)
	}
	dl, err := h.as(fixture.TokenDave).ListCollaboratorsWithResponse(ctx, "acme", "widgets", nil)
	want(t, "one who can't see the repo", dl, err, 404)
	sl, err := h.as(fixture.TokenDave).ListCollaboratorsWithResponse(ctx, "acme", "site", nil)
	want(t, "a reader of a public repo", sl, err, 403)

	rc, err := alice.RemoveCollaboratorWithResponse(ctx, "acme", "widgets", "erin")
	want(t, "remove erin", rc, err, 204)
	r, err := h.as(erin).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "erin, removed", r, err, 404)
	rc, err = alice.RemoveCollaboratorWithResponse(ctx, "acme", "widgets", "nobody")
	want(t, "remove an unknown login", rc, err, 404)
}
