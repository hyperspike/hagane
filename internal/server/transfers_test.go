package server_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// newOrg makes an org in acme's enterprise (or another), owned by owner.
func newOrg(t *testing.T, h *harness, login string, enterprise, owner string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO orgs (id, enterprise_id, login, name, gitdb_org) VALUES ($1, $2, $3, $3, $3)`,
		id, enterprise, login); err != nil {
		t.Fatal(err)
	}
	if owner != "" {
		if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO org_members (org_id, principal_id, role_id)
			SELECT $1, $2, id FROM roles WHERE enterprise_id IS NULL AND level = 'org' AND name = 'owner'`, id, owner); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func TestTransferAcceptedByTheNewOrg(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	newOrg(t, h, "beta", fixture.EnterpriseAcme, fixture.Dave)
	alice, dave, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenDave), h.as(fixture.TokenBob)

	// An acme team with a role on widgets: it stays behind.
	c, err := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "Widgeteers"})
	want(t, "acme team", c, err, 201)
	sr, err := alice.SetTeamRepositoryWithResponse(ctx, "acme", "widgeteers", "widgets", client.SetTeamRepository{Role: "read"})
	want(t, "acme team grant", sr, err, 200)
	// A beta team bob is on, to receive widgets.
	c, err = dave.CreateTeamWithResponse(ctx, "beta", client.CreateTeam{Name: "Core"})
	want(t, "beta team", c, err, 201)
	m, err := dave.AddTeamMemberWithResponse(ctx, "beta", "core", "bob", client.SetTeamMember{})
	want(t, "bob on core", m, err, 204)

	tw, err := alice.TransferRepositoryWithResponse(ctx, "acme", "widgets", nil, client.CreateTransfer{NewOwner: "beta",
		Teams: &[]client.TransferTeam{{Team: "core", Role: "write"}}})
	want(t, "naming the new org's teams without accepting for it", tw, err, 400)
	ag, err := h.as(fixture.TokenAgentBob).TransferRepositoryWithResponse(ctx, "acme", "widgets", nil, client.CreateTransfer{NewOwner: "beta"})
	want(t, "an agent transfers", ag, err, 403)

	tr, err := alice.TransferRepositoryWithResponse(ctx, "acme", "widgets", nil, client.CreateTransfer{NewOwner: "beta"})
	want(t, "offer", tr, err, 202)
	if tr.JSON202.State != client.TransferStatePending || tr.JSON202.To.Login != "beta" || tr.JSON202.Name != "widgets" {
		t.Fatalf("offer %+v", tr.JSON202)
	}
	if a := h.srv.Last(t); a.Event != "repo.transfer.started" || a.Resource != "repo:"+fixture.RepoWidgets {
		t.Fatalf("audit %+v", a)
	}
	again, err := alice.TransferRepositoryWithResponse(ctx, "acme", "widgets", nil, client.CreateTransfer{NewOwner: "beta"})
	want(t, "a second offer", again, err, 409)
	b, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "x", From: "main"})
	want(t, "a write while on offer", b, err, 409)

	l, err := dave.ListOrgTransfersWithResponse(ctx, "beta", nil)
	want(t, "beta's offers", l, err, 200)
	if len(l.JSON200.Items) != 1 || l.JSON200.Items[0].Id != tr.JSON202.Id {
		t.Fatalf("offers %+v", l.JSON200.Items)
	}
	bl, err := bob.ListOrgTransfersWithResponse(ctx, "beta", nil)
	want(t, "a beta member lists offers", bl, err, 403)
	g, err := dave.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "dave, before accepting", g, err, 404)
	wa, err := dave.AcceptRepositoryTransferWithResponse(ctx, "acme", tr.JSON202.Id, client.AcceptTransfer{})
	want(t, "accept for the wrong org", wa, err, 403)

	ac, err := dave.AcceptRepositoryTransferWithResponse(ctx, "beta", tr.JSON202.Id, client.AcceptTransfer{
		Teams: &[]client.TransferTeam{{Team: "nope", Role: "write"}}})
	want(t, "accept with an unknown team", ac, err, 400)
	ac, err = dave.AcceptRepositoryTransferWithResponse(ctx, "beta", tr.JSON202.Id, client.AcceptTransfer{
		Teams: &[]client.TransferTeam{{Team: "core", Role: "write"}}})
	want(t, "accept", ac, err, 200)
	if ac.JSON200.State != client.TransferStateCompleted || len(ac.JSON200.Teams) != 1 {
		t.Fatalf("accepted %+v", ac.JSON200)
	}
	if a := h.srv.Last(t); a.Event != "repo.transfer.accepted" || a.Actor != "dave" {
		t.Fatalf("audit %+v", a)
	}
	if p := h.srv.Git.Path(fixture.RepoWidgets); !strings.HasPrefix(p, "beta/") {
		t.Fatalf("gitdb path %q", p)
	}

	g, err = dave.GetRepositoryWithResponse(ctx, "beta", "widgets")
	want(t, "the new owner reads it", g, err, 200)
	g, err = alice.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "the old path", g, err, 404)
	b, err = bob.CreateBranchWithResponse(ctx, "beta", "widgets", client.CreateBranch{Name: "x", From: "main"})
	want(t, "bob writes through beta's team", b, err, 201)
	r, err := alice.ListTeamRepositoriesWithResponse(ctx, "acme", "widgeteers", nil)
	want(t, "acme team repos", r, err, 200)
	if len(r.JSON200.Items) != 0 {
		t.Fatalf("acme's team kept %+v", r.JSON200.Items)
	}
	ac, err = dave.AcceptRepositoryTransferWithResponse(ctx, "beta", tr.JSON202.Id, client.AcceptTransfer{})
	want(t, "accept again", ac, err, 409)
}

func TestTransferRejectWithdrawAndAtOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	newOrg(t, h, "beta", fixture.EnterpriseAcme, fixture.Dave)
	gamma := newOrg(t, h, "gamma", fixture.EnterpriseAcme, fixture.Alice)
	newOrg(t, h, "elsewhere", fixture.EnterpriseOther, "")
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)

	x, err := alice.TransferRepositoryWithResponse(ctx, "acme", "site", nil, client.CreateTransfer{NewOwner: "elsewhere"})
	want(t, "to another enterprise", x, err, 400)
	x, err = alice.TransferRepositoryWithResponse(ctx, "acme", "site", nil, client.CreateTransfer{NewOwner: "acme"})
	want(t, "to its own org", x, err, 400)
	x, err = alice.TransferRepositoryWithResponse(ctx, "acme", "site", nil, client.CreateTransfer{NewOwner: "nobody"})
	want(t, "to no org", x, err, 404)
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO repos (id, enterprise_id, org_id, name, visibility, default_branch, object_format, created_at, updated_at)
		VALUES (gen_random_uuid(), $1, $2, 'Handbook', 'private', 'main', 'sha1', now(), now())`, fixture.EnterpriseAcme, gamma); err != nil {
		t.Fatal(err)
	}
	x, err = alice.TransferRepositoryWithResponse(ctx, "acme", "handbook", nil, client.CreateTransfer{NewOwner: "gamma"})
	want(t, "onto a taken name", x, err, 409)

	// Declined by the new org: writable again.
	tr, err := alice.TransferRepositoryWithResponse(ctx, "acme", "site", nil, client.CreateTransfer{NewOwner: "beta"})
	want(t, "offer site", tr, err, 202)
	rj, err := dave.RejectRepositoryTransferWithResponse(ctx, "beta", tr.JSON202.Id)
	want(t, "decline", rj, err, 204)
	b, err := alice.CreateBranchWithResponse(ctx, "acme", "site", client.CreateBranch{Name: "after", From: "main"})
	want(t, "a write after the decline", b, err, 201)
	rj, err = dave.RejectRepositoryTransferWithResponse(ctx, "beta", tr.JSON202.Id)
	want(t, "decline again", rj, err, 409)

	// Withdrawn by the old.
	tr, err = alice.TransferRepositoryWithResponse(ctx, "acme", "site", nil, client.CreateTransfer{NewOwner: "beta"})
	want(t, "offer site again", tr, err, 202)
	cn, err := alice.CancelRepositoryTransferWithResponse(ctx, "acme", "site")
	want(t, "withdraw", cn, err, 204)
	cn, err = alice.CancelRepositoryTransferWithResponse(ctx, "acme", "site")
	want(t, "withdraw again", cn, err, 404)
	l, err := dave.ListOrgTransfersWithResponse(ctx, "beta", nil)
	want(t, "beta's offers", l, err, 200)
	if len(l.JSON200.Items) != 0 {
		t.Fatalf("offers %+v", l.JSON200.Items)
	}

	// alice owns gamma too: the transfer completes at once, with her team.
	c, err := alice.CreateTeamWithResponse(ctx, "gamma", client.CreateTeam{Name: "Web"})
	want(t, "gamma team", c, err, 201)
	at, err := alice.TransferRepositoryWithResponse(ctx, "acme", "site", nil, client.CreateTransfer{NewOwner: "gamma",
		Teams: &[]client.TransferTeam{{Team: "web", Role: "maintain"}}})
	want(t, "at once", at, err, 202)
	if at.JSON202.State != client.TransferStateCompleted {
		t.Fatalf("at once %+v", at.JSON202)
	}
	r, err := alice.ListTeamRepositoriesWithResponse(ctx, "gamma", "web", nil)
	want(t, "gamma's team repos", r, err, 200)
	if len(r.JSON200.Items) != 1 || r.JSON200.Items[0] != (client.TeamRepository{Repository: "site", Role: "maintain"}) {
		t.Fatalf("team repos %+v", r.JSON200.Items)
	}
	want(t, "site in gamma", must(alice.GetRepositoryWithResponse(ctx, "gamma", "site")), nil, 200)
	site := fixture.RepoSite
	if got := h.srv.Git.Transfers; !slices.Equal(got, []string{"offer " + site + " -> beta", "cancel " + site, "offer " + site + " -> beta",
		"cancel " + site, "offer " + site + " -> gamma", "accept " + site + " -> gamma"}) {
		t.Fatalf("gitdb transfers %q", got)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
