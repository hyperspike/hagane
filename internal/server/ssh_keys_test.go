package server_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// newSSHKey is a fresh Ed25519 public key, as an authorized_keys line
// with comment, and its fingerprint.
func newSSHKey(t *testing.T, comment string) (string, string) {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
	if comment != "" {
		line += " " + comment
	}
	return line, ssh.FingerprintSHA256(k)
}

// TestSSHKeys: users add SSH keys from a session, each registered in
// gitdb as theirs; repo admins add deploy keys, registered for the
// deploy-keys user and scoped to the repo; a key is one person's or one
// repo's; removing one revokes it in gitdb, and it may be added again.
func TestSSHKeys(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const widgetsGitdb = 77
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = CASE id WHEN $1::uuid THEN 11 WHEN $2::uuid THEN 12 END
		WHERE id IN ($1, $2)`, fixture.Alice, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE repos SET gitdb_id = $2 WHERE id = $1`, fixture.RepoWidgets, widgetsGitdb); err != nil {
		t.Fatal(err)
	}
	git := h.srv.Git
	alice, bob := h.ui(fixture.SessionAlice), h.ui(fixture.SessionBob)
	key, fp := newSSHKey(t, "alice@laptop")

	// Only a session adds one; a bad line is refused.
	tok, err := h.as(fixture.TokenAlice).AddSSHKeyWithResponse(ctx, client.AddSSHKey{Key: key})
	want(t, "a token adds a key", tok, err, 404)
	for what, line := range map[string]string{
		"not a key":      "ssh-ed25519 nope",
		"two lines":      key + "\n" + key,
		"with options":   `command="sh" ` + key,
		"an unknown alg": "ssh-dss AAAAB3NzaC1kc3MAAACBAP",
	} {
		r, err := alice.AddSSHKeyWithResponse(ctx, client.AddSSHKey{Key: line})
		want(t, what, r, err, 400)
	}
	add, err := alice.AddSSHKeyWithResponse(ctx, client.AddSSHKey{Key: key})
	want(t, "add", add, err, 201)
	if a := add.JSON201; a.Title != "alice@laptop" || a.Fingerprint != fp || strings.Contains(a.PublicKey, "alice@laptop") {
		t.Fatalf("added %+v", a)
	}
	if len(git.SSHKeys) != 1 {
		t.Fatalf("gitdb has %+v", git.SSHKeys)
	}
	for _, k := range git.SSHKeys {
		if k.Owner != "alice" || k.Scope != (server.SSHKeyScope{}) || k.Fingerprint != fp {
			t.Fatalf("gitdb's key %+v", k)
		}
	}
	taken, err := bob.AddSSHKeyWithResponse(ctx, client.AddSSHKey{Key: key, Title: ptr("mine")})
	want(t, "bob adds alice's key", taken, err, 409)
	ls, err := h.as(fixture.TokenAlice).ListSSHKeysWithResponse(ctx)
	want(t, "alice lists", ls, err, 200)
	if len(ls.JSON200.Items) != 1 {
		t.Fatalf("alice's keys %+v", ls.JSON200.Items)
	}
	if ls, err := bob.ListSSHKeysWithResponse(ctx); err != nil || len(ls.JSON200.Items) != 0 {
		t.Fatalf("bob's keys %+v %v", ls.JSON200, err)
	}

	// Deploy keys: the repo's admins', registered for the deploy-keys user.
	dkey, dfp := newSSHKey(t, "")
	writer, err := h.as(fixture.TokenBob).AddDeployKeyWithResponse(ctx, "acme", "widgets", client.AddDeployKey{Title: "ci", Key: dkey})
	want(t, "a writer adds a deploy key", writer, err, 403)
	used, err := h.as(fixture.TokenAlice).AddDeployKeyWithResponse(ctx, "acme", "widgets", client.AddDeployKey{Title: "ci", Key: key})
	want(t, "alice's own key as a deploy key", used, err, 409)
	dk, err := h.as(fixture.TokenAlice).AddDeployKeyWithResponse(ctx, "acme", "widgets", client.AddDeployKey{Title: "ci", Key: dkey, Write: ptr(true)})
	want(t, "add a deploy key", dk, err, 201)
	if d := dk.JSON201; !d.Write || d.CreatedBy != "alice" || d.Fingerprint != dfp {
		t.Fatalf("deploy key %+v", d)
	}
	found := false
	for _, k := range git.SSHKeys {
		if k.Fingerprint == dfp {
			found = k.Owner == server.DeployKeysUser && k.Scope == server.SSHKeyScope{Repo: widgetsGitdb, Write: true}
		}
	}
	if !found {
		t.Fatalf("gitdb's deploy key: %+v", git.SSHKeys)
	}
	dl, err := h.as(fixture.TokenAlice).ListDeployKeysWithResponse(ctx, "acme", "widgets")
	want(t, "list deploy keys", dl, err, 200)
	if len(dl.JSON200.Items) != 1 || dl.JSON200.Items[0].Title != "ci" {
		t.Fatalf("deploy keys %+v", dl.JSON200.Items)
	}
	bl, err := h.as(fixture.TokenBob).ListDeployKeysWithResponse(ctx, "acme", "widgets")
	want(t, "a writer lists deploy keys", bl, err, 403)

	// A key gitdb has for the owner and Hagane doesn't is replaced; one it
	// has for someone else is theirs.
	stale, sfp := newSSHKey(t, "")
	staleID, err := git.AddSSHKey(ctx, "alice", stale, "left behind", server.SSHKeyScope{Repo: 5})
	if err != nil {
		t.Fatal(err)
	}
	re, err := alice.AddSSHKeyWithResponse(ctx, client.AddSSHKey{Key: stale, Title: ptr("desktop")})
	want(t, "a key gitdb kept", re, err, 201)
	if _, ok := git.SSHKeys[staleID]; ok {
		t.Fatal("the stale key is still in gitdb")
	}
	for _, k := range git.SSHKeys {
		if k.Fingerprint == sfp && k.Scope != (server.SSHKeyScope{}) {
			t.Fatalf("re-added with the old scope: %+v", k)
		}
	}
	other, _ := newSSHKey(t, "")
	if _, err := git.AddSSHKey(ctx, "eve", other, "", server.SSHKeyScope{}); err != nil {
		t.Fatal(err)
	}
	ok, err := alice.AddSSHKeyWithResponse(ctx, client.AddSSHKey{Key: other})
	want(t, "eve's key in gitdb", ok, err, 409)

	// Removing one revokes it in gitdb; it may then be added again.
	del, err := h.as(fixture.TokenAlice).DeleteDeployKeyWithResponse(ctx, "acme", "widgets", dk.JSON201.Id)
	want(t, "delete a deploy key", del, err, 204)
	del, err = h.as(fixture.TokenAlice).DeleteDeployKeyWithResponse(ctx, "acme", "widgets", dk.JSON201.Id)
	want(t, "delete it again", del, err, 404)
	bd, err := h.as(fixture.TokenBob).DeleteSSHKeyWithResponse(ctx, add.JSON201.Id)
	want(t, "bob deletes alice's key", bd, err, 404)
	ad, err := h.as(fixture.TokenAlice).DeleteSSHKeyWithResponse(ctx, add.JSON201.Id)
	want(t, "alice deletes hers", ad, err, 204)
	for _, k := range git.SSHKeys {
		if k.Fingerprint == fp || k.Fingerprint == dfp {
			t.Fatalf("still in gitdb: %+v", k)
		}
	}
	again, err := bob.AddSSHKeyWithResponse(ctx, client.AddSSHKey{Key: key})
	want(t, "bob adds the freed key", again, err, 201)
	var audited int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log
		WHERE event IN ('user.sshkey.added', 'user.sshkey.deleted', 'repo.deploykey.added', 'repo.deploykey.deleted')`).Scan(&audited); err != nil || audited != 6 {
		t.Fatalf("audited %d, %v", audited, err)
	}
}
