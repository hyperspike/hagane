package hags_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/attest"
	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/shim"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/hags"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

type runner struct {
	t   *testing.T
	env map[string]string
	dir string
	set map[string]string
}

func (r *runner) run(stdin string, args ...string) (string, string, int) {
	r.t.Helper()
	var out, errb bytes.Buffer
	code := hags.Run(context.Background(), client.CommandCall{Dir: r.dir, Args: args, Getenv: func(k string) string { return r.env[k] },
		Stdin: []byte(stdin), Stdout: &out, Stderr: &errb, SetDefaults: func(m map[string]string) error {
			for k, v := range m {
				r.set[k] = v
			}
			return nil
		}}, "hags/test")
	return out.String(), errb.String(), code
}

func (r *runner) ok(stdin string, args ...string) string {
	r.t.Helper()
	out, errs, code := r.run(stdin, args...)
	if code != 0 {
		r.t.Fatalf("hags %s: exit %d: %s%s", strings.Join(args, " "), code, errs, out)
	}
	return out
}

func lastNumber(t *testing.T, url string) string {
	t.Helper()
	m := regexp.MustCompile(`/(\d+)\s*$`).FindStringSubmatch(url)
	if m == nil {
		t.Fatalf("no number in %q", url)
	}
	return m[1]
}

// TestCommands: hags' commands against a seeded Hagane, as bob, who writes
// acme/widgets.
func TestCommands(t *testing.T) {
	t.Parallel()
	s := servertest.New(t)
	ts := httptest.NewServer(server.New(s.Server))
	t.Cleanup(ts.Close)
	r := &runner{t: t, dir: t.TempDir(), set: map[string]string{},
		env: map[string]string{"HAGANE_URL": ts.URL, "HAGANE_TOKEN": fixture.TokenBob, "HAGANE_REPO": "acme/widgets"}}

	if out := r.ok("", "auth", "status"); !strings.Contains(out, "as bob") {
		t.Errorf("auth status: %q", out)
	}
	if out := r.ok("", "repo", "view"); !strings.Contains(out, "acme/widgets") || !strings.Contains(out, "Default branch: main") {
		t.Errorf("repo view: %q", out)
	}

	// Issues.
	url := r.ok("The body, from stdin.\n", "issue", "create", "--title", "From hags", "--body-file", "-")
	if !strings.HasPrefix(url, ts.URL+"/acme/widgets/issues/") {
		t.Fatalf("issue create printed %q", url)
	}
	n := lastNumber(t, url)
	if out := r.ok("", "issue", "list"); !strings.Contains(out, "#"+n) || !strings.Contains(out, "From hags") {
		t.Errorf("issue list: %q", out)
	}
	r.ok("", "issue", "comment", n, "--body", "A comment.")
	if out := r.ok("", "issue", "view", "--comments", n); !strings.Contains(out, "The body, from stdin.") || !strings.Contains(out, "— bob") ||
		!strings.Contains(out, "A comment.") {
		t.Errorf("issue view: %q", out)
	}
	if out := r.ok("", "issue", "close", n, "--reason", "completed"); !strings.Contains(out, "closed") {
		t.Errorf("issue close: %q", out)
	}
	var closed []map[string]any
	if err := json.Unmarshal([]byte(r.ok("", "issue", "list", "--state", "closed", "--json")), &closed); err != nil || len(closed) == 0 {
		t.Errorf("issue list --json: %v %v", closed, err)
	}
	r.ok("", "issue", "reopen", n)

	// The API, and a branch for a pull request.
	if out := r.ok("", "api", "-X", "POST", "/repos/{owner}/{repo}/branches", "-f", "name=hags-feature", "-f", "from=main"); !strings.Contains(out, "hags-feature") {
		t.Errorf("api POST: %q", out)
	}
	s.Git.PushAs(fixture.RepoWidgets, "hags-feature", "a change", map[string]string{"hags.txt": "hi"}, 0)
	if out, _, code := r.run("", "api", "/repos/acme/nope"); code != 1 || !strings.Contains(out, "not_found") {
		t.Errorf("api 404: %d %q", code, out)
	}
	if out := r.ok("", "api", "/user"); !strings.Contains(out, `"login": "bob"`) {
		t.Errorf("api /user: %q", out)
	}

	// Pull requests.
	pr := lastNumber(t, r.ok("", "pr", "create", "--title", "From hags too", "--head", "hags-feature"))
	if out := r.ok("", "pr", "list"); !strings.Contains(out, "#"+pr) || !strings.Contains(out, "hags-feature → main") {
		t.Errorf("pr list: %q", out)
	}
	if out := r.ok("", "pr", "view", pr); !strings.Contains(out, "From hags too") || !strings.Contains(out, "into main from hags-feature") {
		t.Errorf("pr view: %q", out)
	}
	if out := r.ok("", "pr", "merge", pr, "--method", "squash"); !strings.Contains(out, "#"+pr) {
		t.Errorf("pr merge: %q", out)
	}

	// Releases, and runs (none).
	if out := r.ok("Notes.", "release", "create", "v9.9.9", "--notes", "-", "--target", "main"); !strings.HasSuffix(strings.TrimSpace(out), "/releases/tag/v9.9.9") {
		t.Errorf("release create: %q", out)
	}
	if out := r.ok("", "release", "list"); !strings.Contains(out, "v9.9.9") {
		t.Errorf("release list: %q", out)
	}
	if out := r.ok("", "release", "view", "v9.9.9"); !strings.Contains(out, "Notes.") {
		t.Errorf("release view: %q", out)
	}
	if _, errs, code := r.run("", "run", "list"); code != 0 || !strings.Contains(errs, "No runs.") {
		t.Errorf("run list: %d %q", code, errs)
	}

	// Signing in keeps the URL and token, once the token works.
	if _, errs, code := r.run("not-a-token", "auth", "login", "--url", ts.URL); code != 1 || !strings.Contains(errs, "didn't sign in") {
		t.Errorf("a bad token: %d %q", code, errs)
	}
	if out := r.ok(fixture.TokenDave+"\n", "auth", "login", "--url", ts.URL+"/"); !strings.Contains(out, "as dave") ||
		r.set["HAGANE_TOKEN"] != fixture.TokenDave || r.set["HAGANE_URL"] != ts.URL {
		t.Errorf("auth login: %q %v", out, r.set)
	}
	if _, errs, code := r.run("", "issue", "frobnicate"); code != 2 || !strings.Contains(errs, "usage: hags") {
		t.Errorf("an unknown command: %d %q", code, errs)
	}
}

// TestThroughDaemon: a command sent over the daemon's socket runs there,
// with the shim's settings over the daemon's defaults, its output streamed
// back, and 'auth login' saving the token in the daemon's config file.
func TestThroughDaemon(t *testing.T) {
	t.Parallel()
	s := servertest.New(t)
	ts := httptest.NewServer(server.New(s.Server))
	t.Cleanup(ts.Close)
	dir, err := os.MkdirTemp("", "hgs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	paths := shim.DaemonPathsIn(filepath.Join(dir, "run"), filepath.Join(dir, "d.log"), filepath.Join(dir, "client.json"))
	d := &client.Daemon{Paths: paths, Build: shim.Build{Version: "test", ModTime: 2}, Version: "test", Logger: slog.New(slog.DiscardHandler),
		Command: func(ctx context.Context, call client.CommandCall) int { return hags.Run(ctx, call, "hags/test") }}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("daemon: %v", err)
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(paths.Socket); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the daemon didn't listen")
		}
		time.Sleep(20 * time.Millisecond)
	}
	send := func(env map[string]string, stdin string, args ...string) (string, string, int) {
		t.Helper()
		var out, errb bytes.Buffer
		code, err := shim.Command(shim.Config{Paths: paths, Build: shim.Build{Version: "test", ModTime: 1}, Dir: dir, Env: env, Stdout: &out},
			args, []byte(stdin), &errb)
		if err != nil {
			t.Fatalf("hags %v: %v", args, err)
		}
		return out.String(), errb.String(), code
	}
	if _, errs, code := send(map[string]string{"HAGANE_URL": ts.URL}, "", "auth", "status"); code != 1 || !strings.Contains(errs, "no token") {
		t.Fatalf("before signing in: %d %q", code, errs)
	}
	if out, errs, code := send(nil, fixture.TokenBob, "auth", "login", "--url", ts.URL); code != 0 || !strings.Contains(out, "as bob") {
		t.Fatalf("auth login: %d %q %q", code, out, errs)
	}
	cfg, err := client.LoadDaemonConfig(paths.Config)
	if err != nil || cfg.Env["HAGANE_TOKEN"] != fixture.TokenBob || cfg.Env["HAGANE_URL"] != ts.URL {
		t.Fatalf("config %+v %v", cfg, err)
	}
	// The kept token answers; one the shim brings wins over it.
	if out, errs, code := send(map[string]string{"HAGANE_REPO": "acme/widgets"}, "", "issue", "list", "--state", "all"); code != 0 {
		t.Fatalf("issue list: %d %q %q", code, out, errs)
	}
	if out, _, code := send(map[string]string{"HAGANE_TOKEN": fixture.TokenDave}, "", "api", "/user"); code != 0 || !strings.Contains(out, `"dave"`) {
		t.Fatalf("api /user as dave: %d %q", code, out)
	}
	// Big output arrives whole, in many frames.
	body, _ := json.Marshal(map[string]string{"title": "Big", "body": strings.Repeat("x", 60000)})
	repo := map[string]string{"HAGANE_REPO": "acme/widgets"}
	for range 3 {
		if out, errs, code := send(repo, string(body), "api", "/repos/{owner}/{repo}/issues", "--input", "-"); code != 0 {
			t.Fatalf("api --input: %d %q %q", code, out, errs)
		}
	}
	out, _, code := send(repo, "", "issue", "list", "--json")
	var items []map[string]any
	if err := json.Unmarshal([]byte(out), &items); code != 0 || err != nil || len(items) < 3 || len(out) < 180000 {
		t.Fatalf("a big answer: %d, %d bytes, %v", code, len(out), err)
	}
	if out, _, code := send(nil, "", "auth", "logout"); code != 0 || !strings.Contains(out, "Signed out") {
		t.Fatalf("logout: %d %q", code, out)
	}
	if cfg, _ := client.LoadDaemonConfig(paths.Config); cfg.Env["HAGANE_TOKEN"] != "" || cfg.Env["HAGANE_URL"] != ts.URL {
		t.Fatalf("after logout %+v", cfg)
	}
}

// TestWorkflowLint: 'hags workflow lint' checks a checkout's workflows
// with the server's parser, its ./ calls read from the checkout.
func TestWorkflowLint(t *testing.T) {
	t.Parallel()
	s := servertest.New(t)
	ts := httptest.NewServer(server.New(s.Server))
	t.Cleanup(ts.Close)
	dir := t.TempDir()
	r := &runner{t: t, dir: dir, set: map[string]string{},
		env: map[string]string{"HAGANE_URL": ts.URL, "HAGANE_TOKEN": fixture.TokenBob, "HAGANE_REPO": "acme/widgets"}}
	wf := filepath.Join(dir, ".github", "workflows")
	if err := os.MkdirAll(wf, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(wf, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("reuse.yml", "on:\n  workflow_call:\n    inputs:\n      target: {type: string, required: true}\njobs:\n  b: {runs-on: x, steps: [{run: make}]}\n")
	write("ci.yml", "on: push\njobs:\n  a:\n    uses: ./.github/workflows/reuse.yml\n    with: {target: all}\n")
	if _, errs, code := r.run("", "workflow", "lint"); code != 0 || !strings.Contains(errs, "No problems in 2 files.") {
		t.Fatalf("a good checkout: exit %d, %s", code, errs)
	}
	write("ci.yml", "on: pusj\njobs:\n  a:\n    uses: ./.github/workflows/reuse.yml\n")
	out, errs, code := r.run("", "workflow", "lint", ".github/workflows/ci.yml")
	if code != 1 || !strings.Contains(out, ".github/workflows/ci.yml:1:5: error: pusj isn't an event; did you mean push? (on)") ||
		!strings.Contains(out, ".github/workflows/ci.yml:4:11: error: ./.github/workflows/reuse.yml needs input target (call)") ||
		!strings.Contains(errs, "2 errors and 0 warnings in 1 file.") {
		t.Errorf("a bad workflow: exit %d\n%s%s", code, out, errs)
	}
	out = r.ok("", "workflow", "lint", "--json", filepath.Join(wf, "reuse.yml"))
	var got map[string][]json.RawMessage
	if err := json.Unmarshal([]byte(out), &got); err != nil || len(got[".github/workflows/reuse.yml"]) != 0 {
		t.Errorf("--json: %v %s", err, out)
	}
}

// TestEvidence: hags issue evidence and hags pr evidence, as bob.
func TestEvidence(t *testing.T) {
	t.Parallel()
	s := servertest.New(t)
	ts := httptest.NewServer(server.New(s.Server))
	t.Cleanup(ts.Close)
	r := &runner{t: t, dir: t.TempDir(), set: map[string]string{},
		env: map[string]string{"HAGANE_URL": ts.URL, "HAGANE_TOKEN": fixture.TokenBob, "HAGANE_REPO": "acme/widgets"}}

	n := lastNumber(t, r.ok("", "issue", "create", "--title", "Has evidence", "--body", "b"))
	if out := r.ok("# Plan\n\n- [ ] one\n", "issue", "evidence", "publish", n, "Rollout plan", "--type", "plan", "--body-file", "-"); !strings.Contains(out, "Rollout plan version 1") {
		t.Errorf("publish: %q", out)
	}
	if out := r.ok("", "issue", "evidence", "publish", n, "Rollout plan", "--body", "# Plan\n\n- [x] one\n"); !strings.Contains(out, "version 2") {
		t.Errorf("publish again: %q", out)
	}
	r.ok("", "issue", "evidence", "publish", n, "Dashboard", "--url", "https://example.com/d")
	if out := r.ok("", "issue", "evidence", "list", n); !strings.Contains(out, "Rollout plan") || !strings.Contains(out, "v2") || !strings.Contains(out, "Dashboard") {
		t.Errorf("list: %q", out)
	}
	if out := r.ok("", "issue", "evidence", "view", n, "Rollout plan"); !strings.Contains(out, "version 2 of 2") || !strings.Contains(out, "- [x] one") {
		t.Errorf("view: %q", out)
	}
	if out := r.ok("", "issue", "evidence", "download", n, "Rollout plan", "--version", "1"); out != "# Plan\n\n- [ ] one\n" {
		t.Errorf("download v1: %q", out)
	}
	if out := r.ok("", "issue", "evidence", "download", n, "Dashboard"); strings.TrimSpace(out) != "https://example.com/d" {
		t.Errorf("download a link: %q", out)
	}
	r.ok("", "issue", "evidence", "delete", n, "Dashboard")
	if out := r.ok("", "issue", "evidence", "list", n); strings.Contains(out, "Dashboard") {
		t.Errorf("list after delete: %q", out)
	}

	// A pull request's evidence names its head; an issue isn't one.
	r.ok("", "api", "-X", "POST", "/repos/{owner}/{repo}/branches", "-f", "name=ev-feature", "-f", "from=main")
	s.Git.PushAs(fixture.RepoWidgets, "ev-feature", "a change", map[string]string{"ev.txt": "hi"}, 0)
	pr := lastNumber(t, r.ok("", "pr", "create", "--title", "With evidence", "--head", "ev-feature"))
	r.ok("Tests pass.", "pr", "evidence", "publish", pr, "Test report", "--body-file", "-")
	var got []map[string]any
	if err := json.Unmarshal([]byte(r.ok("", "pr", "evidence", "list", pr, "--json")), &got); err != nil || len(got) != 1 || got[0]["commit_oid"] == "" {
		t.Errorf("pr evidence list --json: %v %v", got, err)
	}
	if _, errs, code := r.run("", "pr", "evidence", "list", n); code != 1 || !strings.Contains(errs, "no pull request") {
		t.Errorf("an issue on the pulls path: %d %q", code, errs)
	}
}

// TestEvidenceVerify: hags evidence verify checks a signed version here,
// with the published keys or a key file, and finds a version that isn't
// signed, another key, a body changed behind Hagane's back, and a
// signature of another version.
func TestEvidenceVerify(t *testing.T) {
	t.Parallel()
	s := servertest.NewWithAttest(t, secrets.RandomKey())
	mux := http.NewServeMux()
	mux.Handle(server.AttestationKeysPath, s.Server.AttestationKeys())
	mux.Handle("/", server.New(s.Server))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	r := &runner{t: t, dir: t.TempDir(), set: map[string]string{},
		env: map[string]string{"HAGANE_URL": ts.URL, "HAGANE_TOKEN": fixture.TokenBob, "HAGANE_REPO": "acme/widgets"}}
	fails := func(want string, args ...string) {
		t.Helper()
		if out, errs, code := r.run("", args...); code != 1 || !strings.Contains(errs, want) {
			t.Errorf("%s: %d %q %q, want %q", strings.Join(args, " "), code, out, errs, want)
		}
	}

	n := lastNumber(t, r.ok("", "issue", "create", "--title", "Signed evidence", "--body", "b"))
	r.ok("", "issue", "evidence", "publish", n, "Review", "--body", "unsigned")
	fails("isn't signed (unsigned)", "issue", "evidence", "verify", n, "Review")
	r.ok("", "issue", "evidence", "publish", n, "Review", "--body", "# Review\n\nNothing found.\n", "--sign")
	if out := r.ok("", "issue", "evidence", "verify", n, "Review"); !strings.Contains(out, "Verified: Review version 2") ||
		!strings.Contains(out, "written by bob (user)") || !strings.Contains(out, "acme/widgets/issues/"+n+"/artifacts/1/versions/2") {
		t.Errorf("verify: %q", out)
	}
	var j map[string]any
	if err := json.Unmarshal([]byte(r.ok("", "issue", "evidence", "verify", n, "Review", "--json")), &j); err != nil || j["verified"] != true {
		t.Errorf("verify --json: %v %v", j, err)
	}
	r.ok("", "issue", "evidence", "publish", n, "Dashboard", "--url", "https://example.com/d", "--sign")
	r.ok("", "issue", "evidence", "verify", n, "Dashboard")

	// With a key file: the published key, then another.
	res, err := http.Get(ts.URL + "/.well-known/hagane/attestation.pub")
	if err != nil {
		t.Fatal(err)
	}
	pemBytes, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err := os.WriteFile(filepath.Join(r.dir, "hagane.pub"), pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	r.ok("", "issue", "evidence", "verify", n, "Review", "--key", "hagane.pub")
	other, err := attest.GenerateFile(filepath.Join(t.TempDir(), "other.key"))
	if err != nil {
		t.Fatal(err)
	}
	op, _ := attest.PublicPEM(&other.PublicKey)
	if err := os.WriteFile(filepath.Join(r.dir, "other.pub"), op, 0o600); err != nil {
		t.Fatal(err)
	}
	fails("doesn't verify with other.pub", "issue", "evidence", "verify", n, "Review", "--key", "other.pub")

	// v2's bundle, saved, isn't v3's.
	saved := r.ok("", "api", "/repos/{owner}/{repo}/issues/"+n+"/artifacts/Review/versions/2/signature")
	if err := os.WriteFile(filepath.Join(r.dir, "v2.json"), []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	r.ok("", "issue", "evidence", "verify", n, "Review", "--version", "2", "--bundle", "v2.json")
	r.ok("", "issue", "evidence", "publish", n, "Review", "--body", "v3", "--sign")
	fails("signed for version 2", "issue", "evidence", "verify", n, "Review", "--bundle", "v2.json")

	// The body changed in the store: the content isn't what was signed.
	if _, err := s.DB.Super.Exec(context.Background(), `UPDATE evidence_bodies SET content = 'tampered' WHERE content = 'v3'`); err != nil {
		t.Fatal(err)
	}
	fails("the content isn't what was signed", "issue", "evidence", "verify", n, "Review")

	// A pull request's names its head.
	r.ok("", "api", "-X", "POST", "/repos/{owner}/{repo}/branches", "-f", "name=signed", "-f", "from=main")
	s.Git.PushAs(fixture.RepoWidgets, "signed", "a change", map[string]string{"s.txt": "hi"}, 0)
	pr := lastNumber(t, r.ok("", "pr", "create", "--title", "Signed", "--head", "signed"))
	r.ok("Tests pass.", "pr", "evidence", "publish", pr, "Test report", "--body-file", "-", "--sign")
	if out := r.ok("", "pr", "evidence", "verify", pr, "Test report"); !strings.Contains(out, "about commit ") {
		t.Errorf("pr evidence verify: %q", out)
	}
}
