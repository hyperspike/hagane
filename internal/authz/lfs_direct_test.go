package authz_test

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/blobstore/miniotest"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// TestLFSToTheStore: a stock git-lfs sends its files to S3 and fetches
// them there, and Hagane sees none of their bytes: with an API token, with
// the header actions/checkout sets, and over SSH with a user's key and a
// deploy key.
func TestLFSToTheStore(t *testing.T) {
	t.Parallel()
	for _, c := range []string{"ssh", "git-lfs"} {
		if _, err := exec.LookPath(c); err != nil {
			t.Skip("no " + c)
		}
	}
	ctx := context.Background()
	o, _ := miniotest.Start(t)
	s3, err := blobstore.NewS3(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	seen := map[string]int{}
	st := newStackOpts(t, stackOptions{hook: true, blobs: s3, seen: func(r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_, what, _ := strings.Cut(r.URL.Path, "/info/lfs/")
		seen[r.Method+" "+what]++
	}})
	st.srv.CheckLFSUploads(ctx, time.Hour)
	st.g.Admin(t, "issuer", "add", "--oidc", st.ts.URL, "--audience", server.GitdbAudience, "--user-tokens")
	if _, err := st.git.SyncPrincipals(ctx, st.db.Super, st.ts.URL); err != nil {
		t.Fatal(err)
	}
	alice := st.client(t, fixture.TokenAlice)
	if c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
		Name: "gadgets", AutoInit: ptr(true), Visibility: ptr(client.Private)}); c.StatusCode() != 201 {
		t.Fatalf("create: %d %s", c.StatusCode(), c.Body)
	}
	waitFor(t, "a watcher", func() bool { return st.prov.Watchers() > 0 })
	ak, rw := newSSHKey(t), newSSHKey(t)
	if r, err := st.ui(t, fixture.SessionAlice).AddSSHKeyWithResponse(ctx, client.AddSSHKey{Key: ak.public}); err != nil || r.StatusCode() != 201 {
		t.Fatalf("add a key: %v %s", err, r.Body)
	}
	if r, _ := alice.AddDeployKeyWithResponse(ctx, "acme", "gadgets", client.AddDeployKey{Title: "ci", Key: rw.public, Write: ptr(true)}); r.StatusCode() != 201 {
		t.Fatalf("deploy key: %d %s", r.StatusCode(), r.Body)
	}

	u, _ := url.Parse(st.ts.URL)
	u.User = url.UserPassword("alice", fixture.TokenAlice)
	header := "http." + st.ts.URL + "/.extraheader=AUTHORIZATION: basic " +
		base64.StdEncoding.EncodeToString([]byte("x-access-token:"+fixture.TokenAlice))
	big := strings.Repeat("0123456789abcdef", 1<<20) // 16 MiB
	for _, c := range []struct {
		name, remote string
		key          sshKey
		args         []string
	}{
		{"token", u.String() + "/acme/gadgets.git", ak, nil},
		{"checkout", st.ts.URL + "/acme/gadgets.git", ak, []string{"-c", header}},
		{"ssh", st.g.SSHURL() + "/acme/gadgets.git", ak, nil},
		{"deploy-key", st.g.SSHURL() + "/acme/gadgets.git", rw, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := func(dir string, args ...string) {
				t.Helper()
				if out, err := sshGit(t, c.key, dir, append(c.args, args...)...); err != nil {
					t.Fatalf("git %v: %v %s", args, err, out)
				}
			}
			clone := func() string {
				t.Helper()
				dir := t.TempDir()
				run(dir, "clone", "-q", c.remote, "r")
				dir = filepath.Join(dir, "r")
				run(dir, "lfs", "install", "--local")
				return dir
			}
			dir, content := clone(), c.name+big
			run(dir, "lfs", "track", "*.bin")
			for name, body := range map[string]string{"big.bin": content, "small.bin": "a small one, " + c.name} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			run(dir, "add", "-A")
			run(dir, "commit", "-q", "-m", "files")
			run(dir, "push", "-q", "origin", "HEAD:refs/heads/"+c.name)
			dir = clone()
			run(dir, "checkout", "-q", c.name)
			run(dir, "lfs", "pull")
			if b, err := os.ReadFile(filepath.Join(dir, "big.bin")); err != nil || string(b) != content {
				t.Fatalf("%d bytes back, %v", len(b), err)
			}
		})
	}
	mu.Lock()
	defer mu.Unlock()
	for what := range seen {
		if strings.HasPrefix(what, "PUT ") || strings.HasPrefix(what, "GET objects/") {
			t.Errorf("a file went through Hagane: %s", what)
		}
	}
	if seen["POST objects/verify"] != 8 {
		t.Errorf("%d uploads finished, want 8: %v", seen["POST objects/verify"], seen)
	}
	var n int
	if err := st.db.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event = 'lfs.object.uploaded'`).Scan(&n); err != nil || n != 8 {
		t.Errorf("%d uploads audited, %v", n, err)
	}
}
