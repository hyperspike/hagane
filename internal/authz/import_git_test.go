package authz_test

import (
	"encoding/base64"
	"net/http"
	"net/http/cgi" // #nosec G504 -- git http-backend, in a test
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/importer"
)

// TestImportOverGit: a private repo's old, unsigned history, with a leaked
// key in it and pull request heads, comes into an org that requires
// signatures; only while the repo is being imported, and what is written
// afterwards is held to every rule again.
func TestImportOverGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	ctx := t.Context()
	root, src := t.TempDir(), t.TempDir()
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), "GIT_AUTHOR_NAME=d", "GIT_AUTHOR_EMAIL=d@old.test", "GIT_COMMITTER_NAME=d",
			"GIT_COMMITTER_EMAIL=d@old.test", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	up := filepath.Join(root, "old.git")
	git(root, "init", "-q", "--bare", up)
	git(src, "init", "-q", "-b", "main")
	// A made-up key, in two parts so that no scanner takes this file for a leak.
	if err := os.WriteFile(filepath.Join(src, "aws.txt"), []byte("aws_access_key_id = AKIA"+"Z7Q2XWJ5N4RTKLMB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(src, "add", "-A")
	git(src, "commit", "-q", "-m", "years ago")
	tip := git(src, "rev-parse", "HEAD")
	git(src, "commit", "-q", "--allow-empty", "-m", "a pull request's")
	pull := git(src, "rev-parse", "HEAD")
	git(src, "push", "-q", up, tip+":refs/heads/main", pull+":refs/pull/3/head", tip+":refs/tags/v1")

	backend := &cgi.Handler{Path: filepath.Join(git(root, "--exec-path"), "git-http-backend"), Root: "/",
		Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1", "HOME=" + t.TempDir()}}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:t0ken"))
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != wantAuth {
			w.Header().Set("WWW-Authenticate", `Basic realm="old"`)
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())
	secrets := t.TempDir()
	if err := os.MkdirAll(filepath.Join(secrets, "mirrors"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secrets, "mirrors", "x"), []byte(`{"token":"t0ken"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	st := newStackOpts(t, stackOptions{hook: true, reconciler: true, mirrorPort: port, secretDir: secrets})
	alice := st.client(t, fixture.TokenAlice)
	c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
		Name: "old", Visibility: ptr(client.Private)})
	if c.StatusCode() != 201 {
		t.Fatalf("create: %d %s", c.StatusCode(), c.Body)
	}
	rs, _ := alice.CreateOrgRulesetWithResponse(ctx, "acme", client.CreateRuleset{Name: "signed",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~ALL"}},
			RepositoryName: &client.PatternCondition{Include: []string{"~ALL"}}},
		Rules: []client.RulesetRule{{Type: client.RequiredSignatures}}})
	if rs.StatusCode() != 201 {
		t.Fatalf("ruleset: %d %s", rs.StatusCode(), rs.Body)
	}
	id := uuid.UUID(c.JSON201.Id)
	var gid int64
	if err := st.db.Super.QueryRow(ctx, `SELECT gitdb_id FROM repos WHERE id = $1`, id).Scan(&gid); err != nil {
		t.Fatal(err)
	}
	importing := func(on bool) {
		t.Helper()
		if _, err := st.db.Super.Exec(ctx, `UPDATE repos SET importing = $1 WHERE id = $2`, on, id); err != nil {
			t.Fatal(err)
		}
	}
	f := importer.Fetch{URL: ts.URL + "/old.git", Username: "x-access-token", SecretRef: "mirrors/x#token", Timeout: time.Hour,
		Refspecs: []string{"+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*", "+refs/pull/*:refs/pull/*"}}

	if _, err := st.git.ImportFetch(ctx, gid, f); err == nil {
		t.Fatal("history came into a repo that isn't being imported")
	}
	importing(true)
	got, err := st.git.ImportFetch(ctx, gid, f)
	if err != nil {
		t.Fatal(err)
	}
	if got.Changed != 3 || got.Generation == 0 {
		t.Fatalf("fetched %+v, want 3 refs", got)
	}
	var scan importer.Scan
	waitForLong(t, "the scan", func() bool {
		scan, err = st.git.ImportScan(ctx, gid)
		return err == nil && scan.Done
	})
	if scan.Findings != 1 || scan.LiveTokens != 0 || len(scan.Rules) != 1 {
		t.Errorf("scan = %+v, want the one key", scan)
	}
	// Run again: nothing to do.
	if again, err := st.git.ImportFetch(ctx, gid, f); err != nil || again.Changed != 0 {
		t.Errorf("a second fetch = %+v, %v", again, err)
	}

	importing(false)
	if _, err := st.git.ImportScan(ctx, gid); err == nil {
		t.Error("the scan was read after the import")
	}
	b, _ := alice.GetBranchWithResponse(ctx, "acme", "old", "main")
	if b.StatusCode() != 200 || !strings.Contains(string(b.Body), tip) {
		t.Errorf("main = %d %s, want %s", b.StatusCode(), b.Body, tip)
	}
	if r, _ := alice.CreateBranchWithResponse(ctx, "acme", "old", client.CreateBranch{Name: "next", From: pull}); r.StatusCode() < 400 {
		t.Errorf("a new branch with an unsigned commit after the import: %d %s", r.StatusCode(), r.Body)
	}
}
