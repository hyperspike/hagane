package authz_test

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestLFSOverSSH: a stock git-lfs, in a repo cloned over SSH with nothing
// else configured, pushes and pulls files with a user's key and with a
// deploy key, within what each may do and only while the key is there.
func TestLFSOverSSH(t *testing.T) {
	t.Parallel()
	for _, c := range []string{"ssh", "git-lfs"} {
		if _, err := exec.LookPath(c); err != nil {
			t.Skip("no " + c)
		}
	}
	ctx := context.Background()
	st := newStackOpts(t, stackOptions{hook: true})
	g, su := st.g, st.db.Super
	for login, id := range map[string]string{"alice": fixture.Alice, "bob": fixture.Bob} {
		g.CreateUser(t, login, "acme", "read")
		if _, err := su.Exec(ctx, `UPDATE principals SET gitdb_id = $1 WHERE id = $2`, g.PrincipalID(t, login), id); err != nil {
			t.Fatal(err)
		}
	}
	alice := st.client(t, fixture.TokenAlice)
	for _, name := range []string{"gadgets", "gizmos"} {
		if c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
			Name: name, AutoInit: ptr(true), Visibility: ptr(client.Private)}); c.StatusCode() != 201 {
			t.Fatalf("create %s: %d %s", name, c.StatusCode(), c.Body)
		}
	}
	if r, _ := alice.SetCollaboratorWithResponse(ctx, "acme", "gadgets", "bob", client.SetCollaborator{Role: "read"}); r.StatusCode() != 200 {
		t.Fatalf("bob reads: %d %s", r.StatusCode(), r.Body)
	}
	waitFor(t, "a watcher", func() bool { return st.prov.Watchers() > 0 })
	url := g.SSHURL() + "/acme/gadgets.git"
	ak, bk, ro, rw := newSSHKey(t), newSSHKey(t), newSSHKey(t), newSSHKey(t)
	for who, k := range map[string]sshKey{fixture.SessionAlice: ak, fixture.SessionBob: bk} {
		if r, err := st.ui(t, who).AddSSHKeyWithResponse(ctx, client.AddSSHKey{Key: k.public}); err != nil || r.StatusCode() != 201 {
			t.Fatalf("add a key: %v %s", err, r.Body)
		}
	}
	addDeploy := func(k sshKey, title string, write bool) client.DeployKey {
		t.Helper()
		r, _ := alice.AddDeployKeyWithResponse(ctx, "acme", "gadgets", client.AddDeployKey{Title: title, Key: k.public, Write: &write})
		if r.StatusCode() != 201 {
			t.Fatalf("deploy key: %d %s", r.StatusCode(), r.Body)
		}
		return *r.JSON201
	}
	addDeploy(ro, "mirror", false)
	ci := addDeploy(rw, "ci", true)

	run := func(k sshKey, dir string, args ...string) string {
		t.Helper()
		out, err := sshGit(t, k, dir, args...)
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return out
	}
	clone := func(k sshKey) string {
		t.Helper()
		dir := t.TempDir()
		run(k, dir, "clone", "-q", url, "r")
		dir = filepath.Join(dir, "r")
		run(k, dir, "lfs", "install", "--local")
		return dir
	}
	// add commits a file kept in LFS.
	add := func(k sshKey, dir, name, content string) {
		t.Helper()
		run(k, dir, "lfs", "track", "*.bin")
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		run(k, dir, "add", "-A")
		run(k, dir, "commit", "-q", "-m", name)
	}
	has := func(k sshKey, branch, name, content string) {
		t.Helper()
		dir := clone(k)
		run(k, dir, "checkout", "-q", branch)
		run(k, dir, "lfs", "pull")
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != content {
			t.Fatalf("%s: %d bytes, %v", name, len(b), err)
		}
	}
	one, two := strings.Repeat("one", 1<<18), strings.Repeat("two", 1<<18)

	ad := clone(ak)
	add(ak, ad, "one.bin", one)
	run(ak, ad, "push", "-q", "origin", "HEAD:refs/heads/one")
	has(bk, "one", "one.bin", one)
	has(ro, "one", "one.bin", one)

	// A deploy key that may push. Its upload is audited in its own name.
	cd := clone(rw)
	add(rw, cd, "two.bin", two)
	run(rw, cd, "push", "-q", "origin", "HEAD:refs/heads/two")
	has(ak, "two", "two.bin", two)
	var kind, login string
	if err := su.QueryRow(ctx, `SELECT actor_kind, actor_login FROM audit_log WHERE event = 'lfs.object.uploaded' ORDER BY seq DESC LIMIT 1`).
		Scan(&kind, &login); err != nil || kind != "deploy_key" || login != "ci" {
		t.Errorf("audited as %s %q, %v", kind, login, err)
	}

	// Readers don't upload.
	for what, k := range map[string]sshKey{"bob": bk, "the read-only deploy key": ro} {
		dir := clone(k)
		add(k, dir, "three.bin", "three "+what)
		if out, err := sshGit(t, k, dir, "lfs", "push", "origin", "HEAD"); err == nil {
			t.Errorf("%s uploaded: %s", what, out)
		}
	}

	// Locks: alice's stops the deploy key's push of the file, and the key
	// takes none.
	run(ak, ad, "lfs", "lock", "two.bin")
	add(rw, cd, "two.bin", two+"!")
	run(rw, cd, "config", "lfs.locksverify", "true") // or git-lfs only warns
	if out, err := sshGit(t, rw, cd, "push", "-q", "origin", "HEAD:refs/heads/two"); err == nil || !strings.Contains(out, "locked files") {
		t.Errorf("pushed a file alice locked: %v %s", err, out)
	}
	if out, err := sshGit(t, rw, cd, "lfs", "lock", "one.bin"); err == nil {
		t.Errorf("a deploy key locked: %s", out)
	}

	// The tokens themselves: for their repo and operation, and only LFS;
	// and gone with the key.
	token := func(k sshKey, op string) string {
		t.Helper()
		gid := g.PrincipalID(t, "alice")
		var cred int64
		if err := su.QueryRow(ctx, `SELECT gitdb_id FROM user_ssh_keys WHERE public_key LIKE $1 || '%' AND deleted_at IS NULL`,
			strings.Join(strings.Fields(k.public)[:2], " ")).Scan(&cred); err != nil {
			if err := su.QueryRow(ctx, `SELECT gitdb_id FROM deploy_keys WHERE id = $1`, ci.Id).Scan(&cred); err != nil {
				t.Fatal(err)
			}
			gid = g.PrincipalID(t, "hagane-deploy-keys")
		}
		var repo int64
		if err := su.QueryRow(ctx, `SELECT gitdb_id FROM repos WHERE name = 'gadgets'`).Scan(&repo); err != nil {
			t.Fatal(err)
		}
		href, h, _, err := st.srv.LFSLogin(ctx, cred, gid, repo, op == "upload")
		if err != nil || href != st.ts.URL+"/acme/gadgets.git/info/lfs" {
			t.Fatalf("%s %v", href, err)
		}
		return h["Authorization"]
	}
	batch := func(auth, repo, op string, want int) {
		t.Helper()
		r, _ := http.NewRequest(http.MethodPost, st.ts.URL+"/acme/"+repo+".git/info/lfs/objects/batch", strings.NewReader(`{"operation":"`+op+`"}`))
		r.Header.Set("Authorization", auth)
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("%s of %s: %d, want %d", op, repo, res.StatusCode, want)
		}
	}
	for _, k := range []sshKey{ak, rw} {
		down, up := token(k, "download"), token(k, "upload")
		batch(up, "gadgets", "upload", 200)
		batch(down, "gadgets", "download", 200)
		batch(down, "gadgets", "upload", 403)
		batch(up, "gizmos", "download", 404)
		r, _ := http.NewRequest(http.MethodGet, st.ts.URL+"/api/v1/user", nil)
		r.Header.Set("Authorization", up)
		if res, err := http.DefaultClient.Do(r); err != nil || res.StatusCode != 401 {
			t.Errorf("the API took an LFS token: %v %v", res, err)
		}
	}
	at, dt := token(ak, "download"), token(rw, "download")
	// Off the org's IP allowlist, both stop.
	if _, err := su.Exec(ctx, `INSERT INTO ip_allowlist_entries (enterprise_id, org_id, cidr) VALUES ($1, $2, '203.0.113.0/24')`,
		fixture.EnterpriseAcme, fixture.OrgAcme); err != nil {
		t.Fatal(err)
	}
	allowlist := func(on bool) {
		t.Helper()
		if _, err := su.Exec(ctx, `UPDATE orgs SET ip_allowlist = $1 WHERE id = $2`, on, fixture.OrgAcme); err != nil {
			t.Fatal(err)
		}
	}
	allowlist(true)
	batch(at, "gadgets", "download", 404)
	batch(dt, "gadgets", "download", 403)
	allowlist(false)
	batch(at, "gadgets", "download", 200)
	batch(dt, "gadgets", "download", 200)
	if r, _ := alice.DeleteDeployKeyWithResponse(ctx, "acme", "gadgets", ci.Id); r.StatusCode() != 204 {
		t.Fatalf("delete: %d", r.StatusCode())
	}
	keys, _ := alice.ListSSHKeysWithResponse(ctx)
	if r, _ := alice.DeleteSSHKeyWithResponse(ctx, keys.JSON200.Items[0].Id); r.StatusCode() != 204 {
		t.Fatalf("delete alice's: %d", r.StatusCode())
	}
	batch(at, "gadgets", "download", 401)
	batch(dt, "gadgets", "download", 404)
}
