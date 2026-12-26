package authz_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/cgi" // #nosec G504 -- git http-backend, in a test
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/importer"
	"github.com/hyperspike/hagane/internal/importer/githubtest"
	"github.com/hyperspike/hagane/internal/server"
)

// TestImportOverGit: a private repo's old, unsigned history, with a leaked
// key in it and pull request heads, comes into an org that requires
// signatures; only while the repo is being imported, and what is written
// afterwards is held to every rule again.
func TestImportOverGit(t *testing.T) {
	t.Parallel()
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

// TestImportFromGitHub is M1 whole: an admin connects a GitHub App, an org
// owner imports a private repo through it, the first worker is stopped in
// the middle of the fetch, another goes on, and the repo opens with its
// branches and tags, and as many events as that is: one.
func TestImportFromGitHub(t *testing.T) {
	t.Parallel()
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
	if err := os.MkdirAll(filepath.Join(root, "old-acme"), 0o700); err != nil {
		t.Fatal(err)
	}
	up := filepath.Join(root, "old-acme", "Tools.git")
	git(root, "init", "-q", "--bare", up)
	git(src, "init", "-q", "-b", "trunk")
	// Git LFS files: one deleted since, and below one only the fork has.
	kept := map[string]string{}
	pointer := func(name, body string) {
		t.Helper()
		oid := fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
		kept[oid] = body
		p := fmt.Sprintf("version https://git-lfs.github.com/spec/v1\noid sha256:%s\nsize %d\n", oid, len(body))
		if err := os.WriteFile(filepath.Join(src, name), []byte(p), 0o600); err != nil {
			t.Fatal(err)
		}
		git(src, "add", name)
	}
	pointer("old.psd", "an old picture")
	git(src, "commit", "-q", "-m", "years ago")
	git(src, "rm", "-q", "old.psd")
	git(src, "commit", "-q", "-m", "later")
	tip := git(src, "rev-parse", "HEAD")
	git(src, "push", "-q", up, "trunk", "HEAD~1:refs/heads/v/1.x", "HEAD~1:refs/tags/v1.0", "trunk:refs/pull/1/head")
	// Someone's fork has a commit more, that only its pull request holds.
	git(src, "checkout", "-q", "-b", "fork")
	if err := os.WriteFile(filepath.Join(src, "fix.txt"), []byte("fixed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(src, "add", "fix.txt")
	pointer("fix.psd", "the fork's picture")
	git(src, "commit", "-q", "-m", "Fix it")
	theirs := git(src, "rev-parse", "HEAD")
	git(src, "push", "-q", up, "fork:refs/pull/2/head", "fork:refs/pull/2/merge")
	zoe := githubtest.Account{ID: 502, Login: "zoe"}
	day := time.Date(2019, 3, 1, 12, 0, 0, 0, time.UTC)

	gh := githubtest.New(t, time.Now, &githubtest.Repo{ID: 7, FullName: "old-acme/Tools", Private: true, LFS: kept, DefaultBranch: "trunk",
		Branches: []string{"trunk", "v/1.x"}, Tags: []string{"v1.0"}, Issues: []*githubtest.Issue{
			{ID: 101, Number: 1, Title: "An issue", By: zoe, At: day, Updated: day},
			{ID: 102, Number: 2, Title: "Fix it", By: zoe, At: day, Updated: day, Pull: &githubtest.Pull{HeadRef: "trunk", HeadRepo: "zoe/Tools", BaseRef: "trunk",
				HeadSHA: theirs, BaseSHA: tip, Reviews: []*githubtest.Review{{ID: "R1", State: "APPROVED", Commit: theirs, By: zoe, At: day}}}}}})
	backend := &cgi.Handler{Path: filepath.Join(git(root, "--exec-path"), "git-http-backend"), Root: "/",
		Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1", "HOME=" + t.TempDir()}}
	var fetches atomic.Int32
	began := make(chan struct{})
	gh.With(func() {
		gh.Git = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, tok, _ := r.BasicAuth()
			if user != "x-access-token" || !gh.TokenFor(tok, "old-acme/Tools") {
				w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
				http.Error(w, "no", http.StatusUnauthorized)
				return
			}
			// The first fetch hangs until its caller goes away.
			if fetches.Add(1) == 1 {
				close(began)
				select {
				case <-r.Context().Done():
				case <-time.After(20 * time.Second):
				}
				return
			}
			backend.ServeHTTP(w, r)
		})
	})
	u, err := url.Parse(gh.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())
	secretDir := t.TempDir()
	st := newStackOpts(t, stackOptions{hook: true, reconciler: true, mirrorPort: port, secretDir: secretDir})
	alice := st.client(t, fixture.TokenAlice)

	c, _ := alice.CreateImportConnectionWithResponse(ctx, "acme", client.CreateImportConnection{Name: "GitHub", Host: &gh.URL,
		Auth: client.ImportAuthApp, AppId: ptr(int64(githubtest.AppID)), PrivateKey: &gh.Key, Orgs: &[]string{"acme"}})
	if c.StatusCode() != 201 {
		t.Fatalf("connect: %d %s", c.StatusCode(), c.Body)
	}
	i, _ := alice.CreateImportWithResponse(ctx, "acme", client.CreateImport{ConnectionId: c.JSON201.Id,
		Repos: []client.CreateImportRepo{{Source: "old-acme/tools", Name: ptr("Tools")}}})
	if i.StatusCode() != 201 {
		t.Fatalf("plan: %d %s", i.StatusCode(), i.Body)
	}
	id := i.JSON201.Id
	if _, err := st.srv.Import(ctx); err != nil {
		t.Fatal(err)
	}
	if s, _ := alice.StartImportWithResponse(ctx, "acme", id); s.StatusCode() != 200 {
		t.Fatalf("start: %d %s", s.StatusCode(), s.Body)
	}

	wctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _, _ = st.srv.Import(wctx) }()
	select {
	case <-began:
	case <-time.After(30 * time.Second):
		t.Fatal("the fetch never came")
	}
	stop()
	<-done
	if left, _ := os.ReadDir(filepath.Join(secretDir, "mirrors")); len(left) != 0 {
		t.Errorf("a stopped worker left %v in the secret store", left)
	}

	run, end := context.WithCancel(ctx)
	defer end()
	st.srv.RunImports(run, 1, 200*time.Millisecond)
	var got *client.Import
	waitForLong(t, "the repo to arrive", func() bool {
		g, err := alice.GetImportWithResponse(ctx, "acme", id)
		if err != nil || g.StatusCode() != 200 {
			return false
		}
		got = g.JSON200
		if r := (*got.Repos)[0]; r.State == client.ImportRepoStateFailed {
			t.Fatalf("failed: %s", r.Problem)
		}
		return got.State == client.ImportStateImported
	})
	if l := (*got.Repos)[0].Report.Lfs; l == nil || l.Source != 2 || l.Arrived != 2 {
		t.Errorf("Git LFS files: %+v", l)
	}
	// The source renames its default branch, and a sync follows.
	git(up, "branch", "-m", "trunk", "main")
	gh.With(func() {
		gh.Repos[0].DefaultBranch, gh.Repos[0].Branches, gh.Repos[0].Issues[1].Pull.BaseRef = "main", []string{"main", "v/1.x"}, "main"
	})
	if s, _ := alice.SyncImportWithResponse(ctx, "acme", id); s.StatusCode() != 200 {
		t.Fatalf("sync: %d %s", s.StatusCode(), s.Body)
	}
	waitForLong(t, "the sync", func() bool {
		g, err := alice.GetImportWithResponse(ctx, "acme", id)
		if err != nil || g.StatusCode() != 200 {
			return false
		}
		if r := (*g.JSON200.Repos)[0]; r.State == client.ImportRepoStateFailed {
			t.Fatalf("sync failed: %s", r.Problem)
		}
		return g.JSON200.State == client.ImportStateImported
	})
	if b, _ := alice.GetBranchWithResponse(ctx, "acme", "Tools", "trunk"); b.StatusCode() != 404 {
		t.Errorf("trunk is still here: %d", b.StatusCode())
	}
	if r, _ := alice.GetRepositoryWithResponse(ctx, "acme", "Tools"); r.StatusCode() != 200 || r.JSON200.DefaultBranch != "main" {
		t.Errorf("default branch: %d %s", r.StatusCode(), r.Body)
	}
	if f, _ := alice.FinishImportWithResponse(ctx, "acme", id); f.StatusCode() != 200 {
		t.Fatalf("finish: %d %s", f.StatusCode(), f.Body)
	}
	b, _ := alice.GetBranchWithResponse(ctx, "acme", "Tools", "main")
	if b.StatusCode() != 200 || !strings.Contains(string(b.Body), tip) {
		t.Errorf("main = %d %s, want %s", b.StatusCode(), b.Body, tip)
	}
	ts, _ := alice.ListTagsWithResponse(ctx, "acme", "Tools", nil)
	if ts.StatusCode() != 200 || len(ts.JSON200.Items) != 1 || ts.JSON200.Items[0].Name != "v1.0" {
		t.Errorf("tags %d %s", ts.StatusCode(), ts.Body)
	}
	var gid, upTo int64
	if err := st.db.Super.QueryRow(ctx, `SELECT gitdb_id, import_generation FROM repos WHERE name = 'Tools'`).Scan(&gid, &upTo); err != nil {
		t.Fatal(err)
	}
	if now, err := st.git.Generation(ctx, server.RepoKey{GitdbID: gid}); err != nil || now != upTo || upTo == 0 {
		t.Errorf("the import ended at generation %d, and gitdb is at %d (%v)", upTo, now, err)
	}
	if refs := st.g.RemoteURL("acme/tools", st.g.ForgeToken); refs != "" {
		if out := git(src, "ls-remote", refs); strings.Contains(out, "/merge") || !strings.Contains(out, theirs+"\trefs/pull/2/head") || !strings.Contains(out, "refs/heads/v/1.x") {
			t.Errorf("refs here:\n%s", out)
		}
	}
	var events []string
	if err := st.db.Super.QueryRow(ctx, `SELECT array_agg(type) FROM events WHERE repo_id = (SELECT id FROM repos WHERE name = 'Tools')`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0] != "repo.imported" {
		t.Errorf("events %v", events)
	}

	// The fork's pull request came with its commit, and is merged here.
	p, _ := alice.GetPullWithResponse(ctx, "acme", "Tools", 2)
	if p.StatusCode() != 200 || p.JSON200.Head.Sha != theirs || p.JSON200.Mergeable == nil || !*p.JSON200.Mergeable || p.JSON200.ReviewDecision != "none" {
		t.Fatalf("the pull request: %d %s", p.StatusCode(), p.Body)
	}
	if f, _ := alice.ListCompareFilesWithResponse(ctx, "acme", "Tools", &client.ListCompareFilesParams{BaseId: tip, HeadId: theirs}); f.StatusCode() != 200 || !strings.Contains(string(f.Body), "fix.txt") {
		t.Errorf("its files: %d %s", f.StatusCode(), f.Body)
	}
	if a, _ := alice.CreatePullReviewWithResponse(ctx, "acme", "Tools", 2, client.CreatePullReview{Event: "approve"}); a.StatusCode() != 201 {
		t.Errorf("approve: %d %s", a.StatusCode(), a.Body)
	}
	m, _ := alice.MergePullWithResponse(ctx, "acme", "Tools", 2, nil, client.MergePull{})
	if m.StatusCode() != 200 || !m.JSON200.Merged {
		t.Fatalf("merge: %d %s", m.StatusCode(), m.Body)
	}
	if c, _ := alice.GetBlobWithResponse(ctx, "acme", "Tools", &client.GetBlobParams{Path: "fix.txt"}); c.StatusCode() != 200 {
		t.Errorf("fix.txt isn't on main: %d %s", c.StatusCode(), c.Body)
	}
}
