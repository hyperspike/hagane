package authz_test

import (
	"context"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestFullOrgRefusesPushes: with gitdb running Hagane's policy hook, a
// push to a repo of an org at its storage limit is refused with the org's
// message, and goes through once there's room.
func TestFullOrgRefusesPushes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := newStackOpts(t, stackOptions{hook: true})
	g, su := st.g, st.db.Super

	dave := g.CreateUser(t, "dave", "acme", "read")
	if _, err := su.Exec(ctx, `UPDATE principals SET gitdb_id = $1 WHERE id = $2`, g.PrincipalID(t, "dave"), fixture.Dave); err != nil {
		t.Fatal(err)
	}
	alice := st.client(t, fixture.TokenAlice)
	c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
		Name: "gadgets", AutoInit: ptr(true), Visibility: ptr(client.Private)})
	if c.StatusCode() != 201 {
		t.Fatalf("create: %d %s", c.StatusCode(), c.Body)
	}
	if r, _ := alice.SetCollaboratorWithResponse(ctx, "acme", "gadgets", "dave", client.SetCollaborator{Role: "write"}); r.StatusCode() != 200 {
		t.Fatalf("dave writes: %d %s", r.StatusCode(), r.Body)
	}
	waitFor(t, "a watcher", func() bool { return st.prov.Watchers() > 0 })
	push := func(branch, content string) error {
		_, err := g.PushAs(t, dave, "acme/gadgets", branch, map[string]string{"f": content})
		return err
	}
	waitFor(t, "dave's write", func() bool { return push("one", "1\n") == nil })

	// acme stores 10 bytes against its own limit of 10.
	if _, err := su.Exec(ctx, `INSERT INTO org_storage_usage (org_id, category, bytes) VALUES ($1, 'attachments', 10)
		ON CONFLICT (org_id, category) DO UPDATE SET bytes = 10`, fixture.OrgAcme); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `INSERT INTO org_storage (org_id, quota) VALUES ($1, 10) ON CONFLICT (org_id) DO UPDATE SET quota = 10`, fixture.OrgAcme); err != nil {
		t.Fatal(err)
	}
	err := push("two", "2\n")
	if err == nil || !strings.Contains(err.Error(), "organization's storage is full") {
		t.Fatalf("dave pushes to a full org: %v", err)
	}
	if _, err := su.Exec(ctx, `UPDATE org_storage SET quota = 0 WHERE org_id = $1`, fixture.OrgAcme); err != nil {
		t.Fatal(err)
	}
	if err := push("two", "2\n"); err != nil {
		t.Errorf("dave pushes with no limit: %v", err)
	}
}
