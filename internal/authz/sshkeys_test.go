package authz_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hyperspike/gitdb/gitdbtest"
	"golang.org/x/crypto/ssh"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// sshKey is a private key file for git's ssh, its authorized_keys line,
// and a certificate for it (sshcerts_test.go), if any.
type sshKey struct{ file, public, cert string }

func newSSHKey(t *testing.T) sshKey {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(f, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return sshKey{file: f, public: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))}
}

// sshGit runs git in dir, over SSH with key.
func sshGit(t *testing.T, key sshKey, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "core.sshCommand=" + gitdbtest.SSHCommand(key.file),
		"-c", "user.name=t", "-c", "user.email=t@example.test", "-c", "init.defaultBranch=main"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "HOME="+dir)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// pushOver commits a file onto branch (from what the repo has there, if
// anything) and pushes it to url over SSH with key, with extra push args.
func pushOver(t *testing.T, key sshKey, url, branch string, extra ...string) error {
	t.Helper()
	dir := t.TempDir()
	if out, err := sshGit(t, key, dir, "init", "-q"); err != nil {
		t.Fatalf("init: %v %s", err, out)
	}
	_, _ = sshGit(t, key, dir, "fetch", "-q", url, "refs/heads/"+branch)
	_, _ = sshGit(t, key, dir, "reset", "-q", "--hard", "FETCH_HEAD")
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte(rand.Text()), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", "c"}} {
		if out, err := sshGit(t, key, dir, args...); err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
	}
	if out, err := sshGit(t, key, dir, append([]string{"push", "-q", url, "HEAD:refs/heads/" + branch}, extra...)...); err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	return nil
}

func lsRemote(t *testing.T, key sshKey, url string) error {
	t.Helper()
	if out, err := sshGit(t, key, t.TempDir(), "ls-remote", url); err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	return nil
}

// ui is a client of the UI's mount, signed in with a session.
func (s *stack) ui(t *testing.T, session string) *client.ClientWithResponses {
	t.Helper()
	c, err := client.NewClientWithResponses(s.ts.URL+"/api/ui", client.WithRequestEditorFn(func(_ context.Context, r *http.Request) error {
		r.AddCookie(&http.Cookie{Name: "__Host-session", Value: session})
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestSSHKeysOverGit: over gitdb's SSH door, a user's key acts as the
// user; a deploy key reads its repo alone, pushes only when it may, never
// rewrites the default branch and bypasses no ruleset; a key gitdb has and
// Hagane doesn't does nothing; and a removed key stops at once.
func TestSSHKeysOverGit(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh client")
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
		c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
			Name: name, AutoInit: ptr(true), Visibility: ptr(client.Private)})
		if c.StatusCode() != 201 {
			t.Fatalf("create %s: %d %s", name, c.StatusCode(), c.Body)
		}
	}
	if r, _ := alice.SetCollaboratorWithResponse(ctx, "acme", "gadgets", "bob", client.SetCollaborator{Role: "read"}); r.StatusCode() != 200 {
		t.Fatalf("bob reads: %d %s", r.StatusCode(), r.Body)
	}
	repo, _ := alice.GetRepositoryWithResponse(ctx, "acme", "gadgets")
	url := *repo.JSON200.SshUrl
	if url != g.SSHURL()+"/acme/gadgets.git" {
		t.Fatalf("ssh_url %q", url)
	}
	waitFor(t, "a watcher", func() bool { return st.prov.Watchers() > 0 })

	// Users' keys act as their users.
	ak, bk := newSSHKey(t), newSSHKey(t)
	for who, k := range map[string]sshKey{fixture.SessionAlice: ak, fixture.SessionBob: bk} {
		if r, err := st.ui(t, who).AddSSHKeyWithResponse(ctx, client.AddSSHKey{Key: k.public}); err != nil || r.StatusCode() != 201 {
			t.Fatalf("%s adds a key: %v %d %s", who, err, r.StatusCode(), r.Body)
		}
	}
	if err := pushOver(t, ak, url, "alice"); err != nil {
		t.Fatalf("alice pushes over SSH: %v", err)
	}
	if err := lsRemote(t, bk, url); err != nil {
		t.Fatalf("bob reads over SSH: %v", err)
	}
	if err := pushOver(t, bk, url, "bob"); err == nil {
		t.Fatal("bob, a reader, pushed")
	}
	if err := lsRemote(t, bk, g.SSHURL()+"/acme/gizmos.git"); err == nil {
		t.Fatal("bob read gizmos, with no role on it")
	}

	// A read-only deploy key reads its repo and nothing else.
	ro := newSSHKey(t)
	if r, _ := alice.AddDeployKeyWithResponse(ctx, "acme", "gadgets", client.AddDeployKey{Title: "mirror", Key: ro.public}); r.StatusCode() != 201 {
		t.Fatalf("deploy key: %d %s", r.StatusCode(), r.Body)
	}
	if err := lsRemote(t, ro, url); err != nil {
		t.Fatalf("a deploy key reads: %v", err)
	}
	if err := pushOver(t, ro, url, "ro"); err == nil {
		t.Fatal("a read-only deploy key pushed")
	}
	if err := lsRemote(t, ro, g.SSHURL()+"/acme/gizmos.git"); err == nil {
		t.Fatal("a deploy key read another repo")
	}

	// A write deploy key pushes, under the repo's rulesets with no bypass,
	// and can't rewrite the default branch.
	rw := newSSHKey(t)
	add, _ := alice.AddDeployKeyWithResponse(ctx, "acme", "gadgets", client.AddDeployKey{Title: "ci", Key: rw.public, Write: ptr(true)})
	if add.StatusCode() != 201 {
		t.Fatalf("write deploy key: %d %s", add.StatusCode(), add.Body)
	}
	if err := pushOver(t, rw, url, "release"); err != nil {
		t.Fatalf("a write deploy key pushes: %v", err)
	}
	if err := pushOver(t, rw, url, "main", "--force"); err != nil {
		t.Fatalf("a deploy key fast-forwards main: %v", err)
	}
	rewrite := t.TempDir()
	_, _ = sshGit(t, rw, rewrite, "init", "-q")
	_ = os.WriteFile(filepath.Join(rewrite, "x"), []byte("x"), 0o600)
	_, _ = sshGit(t, rw, rewrite, "add", "-A")
	_, _ = sshGit(t, rw, rewrite, "commit", "-q", "-m", "unrelated")
	if out, err := sshGit(t, rw, rewrite, "push", "-q", "--force", url, "HEAD:refs/heads/main"); err == nil {
		t.Fatalf("a deploy key rewrote main: %s", out)
	}
	rs, _ := alice.CreateOrgRulesetWithResponse(ctx, "acme", client.CreateRuleset{Name: "no locked",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"locked/*"}},
			RepositoryName: &client.PatternCondition{Include: []string{"~ALL"}}},
		Rules:        []client.RulesetRule{{Type: client.Creation}},
		BypassActors: &[]client.BypassActor{{Kind: client.BypassActorKindUser, Name: "alice"}}})
	if rs.StatusCode() != 201 {
		t.Fatalf("ruleset: %d %s", rs.StatusCode(), rs.Body)
	}
	waitFor(t, "the ruleset on a deploy key", func() bool { return pushOver(t, rw, url, "locked/a") != nil })
	if err := pushOver(t, ak, url, "locked/b"); err != nil {
		t.Fatalf("alice bypasses: %v", err)
	}

	// A key gitdb has and Hagane doesn't does nothing.
	stray := newSSHKey(t)
	if _, err := st.git.AddSSHKey(ctx, "alice", stray.public, "not Hagane's", server.SSHKeyScope{}); err != nil {
		t.Fatal(err)
	}
	if err := lsRemote(t, stray, url); err == nil {
		t.Fatal("a key Hagane doesn't have read")
	}

	// Removed keys stop.
	if r, _ := alice.DeleteDeployKeyWithResponse(ctx, "acme", "gadgets", add.JSON201.Id); r.StatusCode() != 204 {
		t.Fatalf("delete: %d %s", r.StatusCode(), r.Body)
	}
	if err := lsRemote(t, rw, url); err == nil {
		t.Fatal("a removed deploy key reads")
	}
	keys, _ := alice.ListSSHKeysWithResponse(ctx)
	if r, _ := alice.DeleteSSHKeyWithResponse(ctx, keys.JSON200.Items[0].Id); r.StatusCode() != 204 {
		t.Fatalf("delete alice's: %d %s", r.StatusCode(), r.Body)
	}
	if err := lsRemote(t, ak, url); err == nil {
		t.Fatal("alice's removed key reads")
	}
}
