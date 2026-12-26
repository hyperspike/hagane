package authz_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestTransferOverGit: a repo offered through Hagane is read-only in gitdb;
// accepted, it is the new org's in Hagane at once, gitdb's reconciler moves
// it, and git access follows Hagane's grants in the new org.
func TestTransferOverGit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := newStackWith(t, true)
	g, su := st.g, st.db.Super

	g.CreateOrg(t, "beta")
	if _, err := su.Exec(ctx, `INSERT INTO orgs (id, enterprise_id, login, name, gitdb_org) VALUES ($1, $2, 'beta', 'Beta', 'beta')`,
		uuid.New(), fixture.EnterpriseAcme); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `INSERT INTO org_members (org_id, principal_id, role_id)
		SELECT o.id, $1, r.id FROM orgs o, roles r WHERE o.login = 'beta' AND r.enterprise_id IS NULL AND r.level = 'org' AND r.name = 'owner'`,
		fixture.Dave); err != nil {
		t.Fatal(err)
	}
	tokens := map[string]string{}
	for login, id := range map[string]string{"alice": fixture.Alice, "dave": fixture.Dave} {
		tokens[login] = g.CreateUser(t, login, "acme", "read")
		if _, err := su.Exec(ctx, `UPDATE principals SET gitdb_id = $1 WHERE id = $2`, g.PrincipalID(t, login), id); err != nil {
			t.Fatal(err)
		}
	}

	alice, dave := st.client(t, fixture.TokenAlice), st.client(t, fixture.TokenDave)
	c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
		Name: "gadgets", AutoInit: ptr(true), Visibility: ptr(client.Private)})
	if c.StatusCode() != 201 {
		t.Fatalf("create: %d %s", c.StatusCode(), c.Body)
	}
	waitFor(t, "a watcher", func() bool { return st.prov.Watchers() > 0 })
	if _, err := g.LsRemote(t, tokens["dave"], "acme/gadgets"); err == nil {
		t.Fatal("dave reads before the transfer")
	}

	tr, _ := alice.TransferRepositoryWithResponse(ctx, "acme", "gadgets", nil, client.CreateTransfer{NewOwner: "beta"})
	if tr.StatusCode() != 202 || tr.JSON202.State != client.TransferStatePending {
		t.Fatalf("offer: %d %s", tr.StatusCode(), tr.Body)
	}
	if _, err := g.PushAs(t, tokens["alice"], "acme/gadgets", "main", map[string]string{"a": "1\n"}); err == nil {
		t.Error("a push while on offer")
	}

	ac, _ := dave.AcceptRepositoryTransferWithResponse(ctx, "beta", tr.JSON202.Id, client.AcceptTransfer{})
	if ac.StatusCode() != 200 {
		t.Fatalf("accept: %d %s", ac.StatusCode(), ac.Body)
	}
	if r, _ := dave.GetRepositoryWithResponse(ctx, "beta", "gadgets"); r.StatusCode() != 200 {
		t.Fatalf("beta/gadgets in Hagane: %d %s", r.StatusCode(), r.Body)
	}
	// The reconciler's transfer loop runs every 10s.
	waitForLong(t, "gitdb to move it", func() bool { _, err := g.LsRemote(t, tokens["dave"], "beta/gadgets"); return err == nil })
	if _, err := g.PushAs(t, tokens["dave"], "beta/gadgets", "dave", map[string]string{"d": "1\n"}); err != nil {
		t.Errorf("the new owner pushes: %v", err)
	}
	if _, err := g.LsRemote(t, tokens["alice"], "beta/gadgets"); err == nil {
		t.Error("the old org's owner still reads it")
	}
}
