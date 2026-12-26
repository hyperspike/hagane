package authz_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/actions"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/actions/gen/runner/v1/runnerv1connect"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// TestActionsGit (S4 A3): git over HTTPS at Hagane's URL, by proxy to
// gitdb, with a job's token: within its task's repo and permissions, and
// only while the task runs.
func TestActionsGit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := newStack(t)
	var iss struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal([]byte(st.g.Admin(t, "issuer", "add", "--oidc", st.ts.URL, "--audience", server.GitdbAudience,
		"--user-tokens")), &iss); err != nil {
		t.Fatal(err)
	}
	if _, err := st.git.SyncPrincipals(ctx, st.db.Super, st.ts.URL); err != nil {
		t.Fatal(err)
	}
	alice := st.client(t, fixture.TokenAlice)
	ids := map[string]uuid.UUID{}
	for _, name := range []string{"gadgets", "gizmos"} {
		c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
			Name: name, AutoInit: ptr(true), Visibility: ptr(client.Private)})
		if c.StatusCode() != 201 {
			t.Fatalf("create %s: %d %s", name, c.StatusCode(), c.Body)
		}
		ids[name] = c.JSON201.Id
	}
	branch := func(name string) (string, int) {
		t.Helper()
		b, err := alice.GetBranchWithResponse(ctx, "acme", "gadgets", name)
		if err != nil {
			t.Fatal(err)
		}
		if b.JSON200 == nil {
			return "", b.StatusCode()
		}
		return b.JSON200.Commit, 200
	}
	tip, code := branch("main")
	if code != 200 {
		t.Fatalf("main: %d", code)
	}

	// A run with a job that may push and one that may only read.
	actor := uuid.MustParse(fixture.Alice)
	if _, _, err := st.runs.Enqueue(ctx, actions.Run{Repo: ids["gadgets"], Workflow: "ci.yml", Name: "CI", Event: "push",
		Ref: "refs/heads/main", Sha: tip, Source: tip, Actor: &actor, Trust: "trusted", Jobs: []actions.Job{
			{Key: "writer", Name: "writer", Payload: []byte("{}"), RunsOn: []string{"linux"}, Class: "standard",
				Permissions: []string{"repo.branches.write", "repo.contents.read", "repo.metadata.read"}},
			{Key: "reader", Name: "reader", Payload: []byte("{}"), RunsOn: []string{"linux"}, Class: "standard"},
		}}); err != nil {
		t.Fatal(err)
	}
	rt, err := alice.CreateRepoRunnerTokenWithResponse(ctx, "acme", "gadgets", client.CreateRunnerToken{})
	if err != nil || rt.JSON201 == nil {
		t.Fatalf("a runner token: %v %s", err, rt.Body)
	}
	rc := runnerv1connect.NewRunnerServiceClient(st.ts.Client(), st.ts.URL+actions.Prefix)
	reg, err := rc.Register(ctx, connect.NewRequest(&runnerv1.RegisterRequest{Name: "r", Token: rt.JSON201.Token, Labels: []string{"linux:host"}}))
	if err != nil {
		t.Fatal(err)
	}
	auth := func(r connect.AnyRequest) {
		r.Header().Set("x-runner-uuid", reg.Msg.Runner.Uuid)
		r.Header().Set("x-runner-token", reg.Msg.Runner.Token)
	}
	tasks := map[string]*runnerv1.Task{}
	for range 2 {
		req := connect.NewRequest(&runnerv1.FetchTaskRequest{})
		auth(req)
		res, err := rc.FetchTask(ctx, req)
		if err != nil || res.Msg.Task == nil {
			t.Fatalf("fetch: %v %v", res, err)
		}
		tasks[res.Msg.Task.Context.Fields["job"].GetStringValue()] = res.Msg.Task
	}
	token := func(job string) string { return tasks[job].Context.Fields["token"].GetStringValue() }
	// The repository's clone_url, with the token.
	remote := func(job, repo string) string {
		t.Helper()
		g, err := alice.GetRepositoryWithResponse(ctx, "acme", repo)
		if err != nil || g.JSON200 == nil || g.JSON200.CloneUrl == nil || *g.JSON200.CloneUrl != st.ts.URL+"/acme/"+repo+".git" {
			t.Fatalf("clone_url: %v %+v", err, g.JSON200)
		}
		u, _ := url.Parse(*g.JSON200.CloneUrl)
		u.User = url.UserPassword("x-access-token", token(job))
		return u.String()
	}
	git := func(dir string, args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@acme.test", "GIT_COMMITTER_NAME=a",
			"GIT_COMMITTER_EMAIL=a@acme.test", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	clone := func(job, repo string) (string, error) {
		dir := t.TempDir()
		out, err := git(dir, "clone", "-q", remote(job, repo), ".")
		return dir, wrap(err, out)
	}

	rd, err := clone("reader", "gadgets")
	if err != nil {
		t.Fatalf("the reader clones: %v", err)
	}
	if out, err := git(rd, "log", "-1", "--format=%H"); err != nil || strings.TrimSpace(out) != tip {
		t.Fatalf("the reader's checkout: %s %v", out, err)
	}
	if _, err := clone("reader", "gizmos"); err == nil {
		t.Error("the reader clones another repo")
	}
	commit := func(dir, file string) {
		t.Helper()
		if out, err := git(dir, "commit", "-q", "--allow-empty", "-m", file); err != nil {
			t.Fatalf("commit: %v %s", err, out)
		}
	}
	commit(rd, "r")
	if out, err := git(rd, "push", "-q", "origin", "HEAD:refs/heads/from-reader"); err == nil {
		t.Errorf("the reader pushed: %s", out)
	}
	wd, err := clone("writer", "gadgets")
	if err != nil {
		t.Fatalf("the writer clones: %v", err)
	}
	commit(wd, "w")
	if out, err := git(wd, "push", "-q", "origin", "HEAD:refs/heads/from-writer"); err != nil {
		t.Fatalf("the writer pushes: %v %s", err, out)
	}
	if _, code := branch("from-writer"); code != 200 {
		t.Fatal("the writer's branch isn't there")
	}

	// Git LFS, by the real client and the same tokens.
	if _, err := exec.LookPath("git-lfs"); err != nil {
		t.Log("no git-lfs here: not tested")
	} else {
		content := strings.Repeat("big\x00", 1<<20)
		lfs := func(dir string, args ...string) {
			t.Helper()
			if out, err := git(dir, args...); err != nil {
				t.Fatalf("git %v: %v %s", args, err, out)
			}
		}
		put := func(dir string) {
			t.Helper()
			lfs(dir, "lfs", "install", "--local")
			lfs(dir, "lfs", "track", "*.bin")
			if err := os.WriteFile(filepath.Join(dir, "a.bin"), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			lfs(dir, "add", ".")
			commit(dir, "lfs")
		}
		put(rd)
		if out, err := git(rd, "lfs", "push", "origin", "HEAD"); err == nil {
			t.Errorf("the reader uploaded: %s", out)
		}
		put(wd)
		lfs(wd, "push", "-q", "origin", "HEAD:refs/heads/with-lfs")
		dir, err := clone("reader", "gadgets")
		if err != nil {
			t.Fatal(err)
		}
		lfs(dir, "checkout", "-q", "with-lfs")
		if b, _ := os.ReadFile(filepath.Join(dir, "a.bin")); !strings.HasPrefix(string(b), "version https://git-lfs") {
			t.Fatalf("a pointer's in git, not the file: %d bytes", len(b))
		}
		lfs(dir, "lfs", "install", "--local")
		lfs(dir, "lfs", "pull")
		if b, _ := os.ReadFile(filepath.Join(dir, "a.bin")); string(b) != content {
			t.Fatalf("pulled %d bytes, want %d", len(b), len(content))
		}
		lfs(wd, "lfs", "lock", "a.bin")
		lfs(wd, "lfs", "unlock", "a.bin")

		// A git token Hagane signed, held to one repo and to reading.
		batch := func(token, repo, op string) int {
			t.Helper()
			r, _ := http.NewRequest(http.MethodPost, st.ts.URL+"/acme/"+repo+".git/info/lfs/objects/batch", strings.NewReader(`{"operation":"`+op+`"}`))
			r.SetBasicAuth("x", token)
			res, err := http.DefaultClient.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			return res.StatusCode
		}
		access := client.CreateGitTokenAccess("read")
		gt, err := alice.CreateGitTokenWithResponse(ctx, client.CreateGitToken{Access: &access, Repositories: &[]uuid.UUID{ids["gadgets"]}})
		if err != nil || gt.JSON201 == nil {
			t.Fatalf("a git token: %v %s", err, gt.Body)
		}
		all, err := alice.CreateGitTokenWithResponse(ctx, client.CreateGitToken{})
		if err != nil || all.JSON201 == nil {
			t.Fatalf("a git token: %v %s", err, all.Body)
		}
		for _, c := range []struct {
			token, repo, op string
			code            int
		}{
			{gt.JSON201.Token, "gadgets", "download", 200},
			{gt.JSON201.Token, "gadgets", "upload", 403},
			{gt.JSON201.Token, "gizmos", "download", 404},
			{all.JSON201.Token, "gizmos", "upload", 200},
			{all.JSON201.Token + "x", "gizmos", "download", 401},
			{token("reader"), "gizmos", "download", 404},
		} {
			if got := batch(c.token, c.repo, c.op); got != c.code {
				t.Errorf("%s of %s: %d, want %d", c.op, c.repo, got, c.code)
			}
		}
	}

	// The writer's task ends: its token no longer clones or pushes; the
	// reader's still clones.
	up := connect.NewRequest(&runnerv1.UpdateTaskRequest{State: &runnerv1.TaskState{Id: tasks["writer"].Id, Result: runnerv1.Result_RESULT_SUCCESS}})
	auth(up)
	if _, err := rc.UpdateTask(ctx, up); err != nil {
		t.Fatal(err)
	}
	commit(wd, "w2")
	if out, err := git(wd, "push", "-q", "origin", "HEAD:refs/heads/from-writer"); err == nil {
		t.Errorf("the finished writer pushed: %s", out)
	}
	if _, err := clone("writer", "gadgets"); err == nil {
		t.Error("the finished writer cloned")
	}
	if _, err := clone("reader", "gadgets"); err != nil {
		t.Errorf("the reader, after: %v", err)
	}
}

type gitErr struct {
	err error
	out string
}

func (e gitErr) Error() string { return e.err.Error() + ": " + e.out }

func wrap(err error, out string) error {
	if err == nil {
		return nil
	}
	return gitErr{err, out}
}

// TestRealCheckout (S4 A3): stock forgejo-runner and gitea-runner, in host
// mode, run actions/checkout against Hagane and gitdb with their job's
// token. The runners fetch actions/checkout from GitHub, so this runs only
// with HAGANE_TEST_NETWORK=1 (and the runners, from make runners).
func TestRealCheckout(t *testing.T) {
	t.Parallel()
	for _, env := range []string{"HAGANE_FORGEJO_RUNNER", "HAGANE_GITEA_RUNNER"} {
		t.Run(env, func(t *testing.T) {
			bin := os.Getenv(env)
			if bin == "" || os.Getenv("HAGANE_TEST_NETWORK") != "1" {
				t.Skipf("needs %s and HAGANE_TEST_NETWORK=1", env)
			}
			realCheckout(t, bin)
		})
	}
}

func realCheckout(t *testing.T, bin string) {
	ctx := context.Background()
	st := newStack(t)
	st.g.Admin(t, "issuer", "add", "--oidc", st.ts.URL, "--audience", server.GitdbAudience, "--user-tokens")
	if _, err := st.git.SyncPrincipals(ctx, st.db.Super, st.ts.URL); err != nil {
		t.Fatal(err)
	}
	alice := st.client(t, fixture.TokenAlice)
	c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
		Name: "gadgets", AutoInit: ptr(true), Visibility: ptr(client.Private)})
	if c.StatusCode() != 201 {
		t.Fatalf("create: %d %s", c.StatusCode(), c.Body)
	}
	b, err := alice.GetBranchWithResponse(ctx, "acme", "gadgets", "main")
	if err != nil || b.JSON200 == nil {
		t.Fatalf("main: %v", err)
	}
	tip := b.JSON200.Commit
	rt, err := alice.CreateRepoRunnerTokenWithResponse(ctx, "acme", "gadgets", client.CreateRunnerToken{})
	if err != nil || rt.JSON201 == nil {
		t.Fatalf("a runner token: %v", err)
	}

	dir := t.TempDir()
	cmd := func(ctx context.Context, args ...string) *exec.Cmd {
		x := exec.CommandContext(ctx, bin, args...)
		x.Dir = dir
		x.Env = append(os.Environ(), "HOME="+dir)
		return x
	}
	if out, err := cmd(ctx, "register", "--no-interactive", "--instance", st.ts.URL, "--token", rt.JSON201.Token,
		"--name", "checkout", "--labels", "hagane-test:host").CombinedOutput(); err != nil {
		t.Fatalf("register: %v\n%s", err, out)
	}
	dctx, stop := context.WithCancel(ctx)
	var out syncBuffer
	d := cmd(dctx, "daemon")
	d.Stdout, d.Stderr = &out, &out
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); _ = d.Wait() })

	actor := uuid.MustParse(fixture.Alice)
	payload := "name: checkout\non: push\njobs:\n  checkout:\n    name: checkout\n    runs-on: hagane-test\n    steps:\n" +
		"      - uses: actions/checkout@v4\n" +
		"      - run: echo \"checked out $(git rev-parse HEAD)\" && test -f README.md\n" +
		// The runner hands the step what core.getIDToken asks with (A6).
		"      - run: |\n" +
		"          test -n \"$ACTIONS_ID_TOKEN_REQUEST_URL\"\n" +
		"          curl -sf -H \"Authorization: Bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN\" \"$ACTIONS_ID_TOKEN_REQUEST_URL&audience=hagane-test\" | grep -q '\"value\"'\n" +
		"          echo got an OIDC token\n" +
		// An artifact, up and back down (A6).
		"      - run: mkdir -p out && echo artifact-body > out/a.txt\n" +
		"      - uses: https://code.forgejo.org/forgejo/upload-artifact@v4\n" +
		"        with: {name: out, path: out}\n" +
		"      - uses: https://code.forgejo.org/forgejo/download-artifact@v4\n" +
		"        with: {name: out, path: back}\n" +
		"      - run: grep -q artifact-body back/a.txt && echo got the artifact back\n"
	run, _, err := st.runs.Enqueue(ctx, actions.Run{Repo: c.JSON201.Id, Workflow: ".github/workflows/checkout.yml", Name: "checkout",
		Event: "push", Ref: "refs/heads/main", Sha: tip, Source: tip, Actor: &actor, Trust: "trusted",
		Jobs: []actions.Job{{Key: "checkout", Name: "checkout", Class: "standard", RunsOn: []string{"hagane-test"}, Payload: []byte(payload),
			IDToken: true}}})
	if err != nil {
		t.Fatal(err)
	}
	status := func() string {
		var s string
		if err := st.db.Super.QueryRow(ctx, `SELECT status FROM workflow_runs WHERE id = $1`, run).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	deadline := time.Now().Add(3 * time.Minute)
	for s := status(); s == "queued" || s == "running"; s = status() {
		if time.Now().After(deadline) {
			t.Fatalf("the run is still %s\n%s", s, out.String())
		}
		time.Sleep(500 * time.Millisecond)
	}
	var task int64
	if err := st.db.Super.QueryRow(ctx, `SELECT t.id FROM job_tasks t JOIN workflow_jobs j ON j.id = t.job_id WHERE j.run_id = $1`,
		run).Scan(&task); err != nil {
		t.Fatal(err)
	}
	var text string
	logDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(logDeadline) {
		lines, err := st.runs.Log(ctx, task, 0, 10000)
		if err != nil {
			t.Fatal(err)
		}
		var sb strings.Builder
		for _, l := range lines {
			sb.WriteString(l.Content + "\n")
		}
		if text = sb.String(); strings.Contains(text, "checked out "+tip) || strings.Contains(text, "::error::") {
			time.Sleep(time.Second)
			continue
		}
		time.Sleep(300 * time.Millisecond)
	}
	if s := status(); s != "success" || !strings.Contains(text, "checked out "+tip) || !strings.Contains(text, "got an OIDC token") ||
		!strings.Contains(text, "got the artifact back") {
		t.Fatalf("the run is %s; log:\n%s\n--- runner:\n%s", s, text, out.String())
	}
}

// syncBuffer is a daemon's output, read while it runs.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
