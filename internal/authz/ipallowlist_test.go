package authz_test

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestIPAllowlistGit: over SSH, an address outside the org's IP allowlist
// pushes nothing and reads only a public repo, told why; changing the list
// drops gitdb's cached answers at once.
func TestIPAllowlistGit(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh client")
	}
	ctx := context.Background()
	st := newStackOpts(t, stackOptions{hook: true})
	g, su := st.g, st.db.Super
	g.CreateUser(t, "alice", "acme", "read")
	if _, err := su.Exec(ctx, `UPDATE principals SET gitdb_id = $1 WHERE id = $2`, g.PrincipalID(t, "alice"), fixture.Alice); err != nil {
		t.Fatal(err)
	}
	alice := st.client(t, fixture.TokenAlice)
	for _, v := range []client.Visibility{client.Private, client.Public} {
		if c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
			Name: "gadgets-" + string(v), AutoInit: ptr(true), Visibility: ptr(v)}); c.StatusCode() != 201 {
			t.Fatalf("create: %d %s", c.StatusCode(), c.Body)
		}
	}
	url := func(name string) string {
		r, _ := alice.GetRepositoryWithResponse(ctx, "acme", name)
		return *r.JSON200.SshUrl
	}
	private, public := url("gadgets-private"), url("gadgets-public")
	waitFor(t, "a watcher", func() bool { return st.prov.Watchers() > 0 })
	ui := st.ui(t, fixture.SessionAlice)
	ak := newSSHKey(t)
	if r, err := ui.AddSSHKeyWithResponse(ctx, client.AddSSHKey{Key: ak.public}); err != nil || r.StatusCode() != 201 {
		t.Fatalf("alice adds a key: %v %d %s", err, r.StatusCode(), r.Body)
	}
	if out, err := pushFile(t, ak, private, "main", "a.txt", "1\n"); err != nil {
		t.Fatalf("a push with no list: %v %s", err, out)
	}

	// On, with only another network.
	if _, err := su.Exec(ctx, `INSERT INTO ip_allowlist_entries (enterprise_id, org_id, cidr)
		SELECT enterprise_id, id, '10.0.0.0/8' FROM orgs WHERE id = $1`, fixture.OrgAcme); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `UPDATE orgs SET ip_allowlist = true WHERE id = $1`, fixture.OrgAcme); err != nil {
		t.Fatal(err)
	}
	// A private repo is as missing as to anyone; a public one is read-only.
	if out, err := pushFile(t, ak, private, "main", "a.txt", "2\n"); err == nil || !strings.Contains(out, "repository not found") {
		t.Fatalf("a push to a private repo from outside: %v %s", err, out)
	}
	out, err := pushFile(t, ak, public, "main", "a.txt", "2\n")
	if err == nil || !strings.Contains(out, "permission denied") {
		t.Fatalf("a push to a public repo from outside: %v %s", err, out)
	}
	if out, err := sshGit(t, ak, t.TempDir(), "ls-remote", private); err == nil {
		t.Fatalf("reading a private repo from outside: %s", out)
	}
	if out, err := sshGit(t, ak, t.TempDir(), "ls-remote", public); err != nil || !strings.Contains(out, "refs/heads/main") {
		t.Fatalf("reading a public repo from outside: %v %s", err, out)
	}

	// Her address added, she's inside it.
	if _, err := su.Exec(ctx, `INSERT INTO ip_allowlist_entries (enterprise_id, org_id, cidr)
		SELECT enterprise_id, id, '127.0.0.0/8' FROM orgs WHERE id = $1`, fixture.OrgAcme); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the push to get in", func() bool {
		_, err := pushFile(t, ak, private, "main", "a.txt", "3\n")
		return err == nil
	})
}
