package actions_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// syncBuffer is a daemon's output, read while it runs.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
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

// TestRealRunners: stock forgejo-runner and gitea-runner register with a
// repo's token and run a one-step job on the host; its log is Hagane's.
// They're built by `make runners`, and found by HAGANE_FORGEJO_RUNNER and
// HAGANE_GITEA_RUNNER; without one, its case is skipped.
func TestRealRunners(t *testing.T) {
	for _, c := range []struct{ name, env string }{
		{"forgejo-runner", "HAGANE_FORGEJO_RUNNER"},
		{"gitea-runner", "HAGANE_GITEA_RUNNER"},
	} {
		t.Run(c.name, func(t *testing.T) {
			bin := os.Getenv(c.env)
			if bin == "" {
				t.Skipf("%s is unset (make runners)", c.env)
			}
			e := newEnv(t)
			widgets := uuid.MustParse(fixture.RepoWidgets)
			tok, err := e.token(fixture.Alice, nil, &widgets, "standard")
			if err != nil {
				t.Fatal(err)
			}
			out := startRunner(t, e, bin, c.name, tok, "")

			// A push, then a pull request: forgejo-runner's cache (on by
			// default) write-isolates a pull_request job by its ref, and
			// fails one whose ref isn't refs/pull/N/head before it starts.
			for _, ev := range []struct{ event, ref string }{{"push", "refs/heads/main"}, {"pull_request", "refs/pull/1/head"}} {
				marker := "hello from " + c.name + " on " + ev.event
				r := actions.Run{Repo: widgets, Workflow: ".github/workflows/hello.yml", Name: "hello",
					Event: ev.event, Ref: ev.ref, Sha: strings.Repeat("a", 40), Source: strings.Repeat("a", 40), Trust: "trusted",
					Jobs: []actions.Job{{Key: "hello", Name: "hello", Class: "standard", RunsOn: []string{"hagane-test"}, Payload: []byte(
						"name: hello\non: [push, pull_request]\njobs:\n  hello:\n    name: hello\n    runs-on: hagane-test\n    steps:\n      - run: echo \"" + marker + "\"\n")}}}
				if ev.event == "pull_request" {
					r.Payload = map[string]any{"action": "opened", "number": 1, "pull_request": map[string]any{"number": 1,
						"head": map[string]any{"ref": "feature/x", "sha": strings.Repeat("a", 40)}, "base": map[string]any{"ref": "main"}}}
				}
				run, _, err := e.svc.Enqueue(ctx, r)
				if err != nil {
					t.Fatal(err)
				}
				text := e.awaitLog(t, run, marker, out)
				t.Logf("%s log:\n%s", ev.event, text)
			}
		})
	}
}

// startRunner registers a runner at e with tok, labelled hagane-test:host,
// with config (YAML) if it's not "", and runs its daemon for the test.
func startRunner(t *testing.T, e *env, bin, name, tok, config string) *syncBuffer {
	t.Helper()
	// Without symlinks (macOS's /var is /private/var): actions/cache
	// climbs out of the workspace with "..", which a symlink miscounts.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var cfg []string
	if config != "" {
		if err := os.WriteFile(dir+"/config.yaml", []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg = []string{"--config", dir + "/config.yaml"}
	}
	cmd := func(ctx context.Context, args ...string) *exec.Cmd {
		x := exec.CommandContext(ctx, bin, append(cfg, args...)...)
		x.Dir = dir
		x.Env = append(os.Environ(), "HOME="+dir)
		return x
	}
	if out, err := cmd(ctx, "register", "--no-interactive", "--instance", e.url, "--token", tok,
		"--name", name, "--labels", "hagane-test:host").CombinedOutput(); err != nil {
		t.Fatalf("register: %v\n%s", err, out)
	}
	dctx, stop := context.WithCancel(ctx)
	out := &syncBuffer{}
	d := cmd(dctx, "daemon")
	d.Stdout, d.Stderr = out, out
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); _ = d.Wait() })
	return out
}

// awaitLog waits for run to succeed and its log to hold marker, and
// returns the log.
func (e *env) awaitLog(t *testing.T, run int64, marker string, out *syncBuffer) string {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for e.runStatus(run) == "queued" || e.runStatus(run) == "running" {
		if time.Now().After(deadline) {
			t.Fatalf("the run is still %s\n%s", e.runStatus(run), out.String())
		}
		time.Sleep(200 * time.Millisecond)
	}
	var task int64
	if err := e.d.Super.QueryRow(ctx, `SELECT t.id FROM job_tasks t JOIN workflow_jobs j ON j.id = t.job_id WHERE j.run_id = $1`,
		run).Scan(&task); err != nil {
		t.Fatalf("the run's task: %v\n%s", err, out.String())
	}
	if s := e.runStatus(run); s != "success" {
		var b strings.Builder
		if lines, err := e.svc.Log(ctx, task, 0, 10000); err == nil {
			for _, l := range lines {
				b.WriteString(l.Content + "\n")
			}
		}
		t.Fatalf("the run is %s\n--- its log:\n%s--- runner:\n%s", s, b.String(), out.String())
	}
	// The log's last lines may arrive just after the result.
	var text string
	for time.Now().Before(deadline) {
		lines, err := e.svc.Log(ctx, task, 0, 10000)
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		for _, l := range lines {
			b.WriteString(l.Content + "\n")
		}
		if text = b.String(); strings.Contains(text, marker) {
			return text
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("the log has no %q:\n%s\n--- runner:\n%s", marker, text, out.String())
	return ""
}

// cacheStep is a host step that speaks the cache API as @actions/cache
// does, with curl: it restores restore (printing "restored: " and the
// entry, or none), then saves data at save, if they're not "".
func cacheStep(restore, save, data string) string {
	var b strings.Builder
	b.WriteString(`c="${ACTIONS_CACHE_URL}_apis/artifactcache"; auth="Authorization: Bearer $ACTIONS_RUNTIME_TOKEN"` + "\n")
	if restore != "" {
		// A lookup's status is 200 or 204; anything else fails the step.
		b.WriteString(`r=$(curl -s -w '\n%{http_code}' -H "$auth" "$c/cache?keys=` + restore + `&version=v1"); code=${r##*$'\n'}` + "\n")
		b.WriteString(`[ "$code" = 200 ] || [ "$code" = 204 ] || { echo "lookup: $code"; exit 1; }` + "\n")
		b.WriteString(`loc=$(printf '%s' "${r%$'\n'*}" | sed -n 's/.*"archiveLocation":"\([^"]*\)".*/\1/p')` + "\n")
		b.WriteString(`if [ -n "$loc" ]; then echo "restored: $(curl -sf "$loc")"; else echo "restored: none"; fi` + "\n")
	}
	if save != "" {
		n := strconv.Itoa(len(data))
		b.WriteString(`id=$(curl -sf -H "$auth" -H 'Content-Type: application/json' -d '{"key":"` + save + `","version":"v1","cacheSize":` + n +
			`}' "$c/caches" | sed 's/.*"cacheId":\([0-9]*\).*/\1/')` + "\n")
		b.WriteString(`printf '` + data + `' | curl -sf -X PATCH -H "$auth" -H 'Content-Type: application/octet-stream' -H 'Content-Range: bytes 0-` +
			strconv.Itoa(len(data)-1) + `/*' --data-binary @- "$c/caches/$id"` + "\n")
		b.WriteString(`curl -sf -H "$auth" -H 'Content-Type: application/json' -d '{"size":` + n + `}' "$c/caches/$id" && echo "saved: ` + save + `"` + "\n")
	}
	return b.String()
}

// TestRealRunnersCache (S4 A9, design §8.1): both runners, configured to
// leave the cache to Hagane, give jobs Hagane's; a fork's pull request
// restores main's entry, and main's next run doesn't restore the fork's.
func TestRealRunnersCache(t *testing.T) {
	// The same for both: gitea-runner's external_server needs a secret,
	// and a cache server that takes its registrations, which Hagane's has
	// no use for (the runtime token is the job's credential).
	const config = "cache:\n  enabled: false\nrunner:\n  envs:\n    ACTIONS_CACHE_URL: %s\n"
	for _, c := range []struct{ name, env string }{
		{"forgejo-runner", "HAGANE_FORGEJO_RUNNER"},
		{"gitea-runner", "HAGANE_GITEA_RUNNER"},
	} {
		t.Run(c.name, func(t *testing.T) {
			bin := os.Getenv(c.env)
			if bin == "" {
				t.Skipf("%s is unset (make runners)", c.env)
			}
			blobs, err := blobstore.NewDir(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			e := newEnvWith(t, actions.Options{Blobs: blobs})
			widgets := uuid.MustParse(fixture.RepoWidgets)
			tok, err := e.token(fixture.Alice, nil, &widgets, "standard")
			if err != nil {
				t.Fatal(err)
			}
			out := startRunner(t, e, bin, c.name, tok, fmt.Sprintf(config, actions.CacheURL(e.url)))
			sha := strings.Repeat("a", 40)
			for _, s := range []struct{ event, ref, trust, script, want string }{
				{"push", "refs/heads/main", "trusted", cacheStep("", "deps", "main-built"), "saved: deps"},
				{"pull_request", "refs/pull/1/head", "fork", cacheStep("deps", "tools", "poison"), "restored: main-built"},
				{"push", "refs/heads/main", "trusted", cacheStep("tools", "", ""), "restored: none"},
			} {
				var step strings.Builder
				for l := range strings.SplitSeq(strings.TrimSpace(s.script), "\n") {
					step.WriteString("          " + l + "\n")
				}
				r := actions.Run{Repo: widgets, Workflow: ".github/workflows/cache.yml", Name: "cache", Event: s.event, Ref: s.ref,
					Sha: sha, Source: sha, Trust: s.trust, Jobs: []actions.Job{{Key: "cache", Name: "cache", Class: "standard",
						RunsOn: []string{"hagane-test"}, Payload: []byte("name: cache\non: [push, pull_request]\njobs:\n  cache:\n    name: cache\n" +
							"    runs-on: hagane-test\n    steps:\n      - run: |\n" + step.String())}}}
				if s.event == "pull_request" {
					r.Payload = map[string]any{"action": "opened", "number": 1, "pull_request": map[string]any{"number": 1,
						"head": map[string]any{"ref": "feature/x", "sha": sha}, "base": map[string]any{"ref": "main"}}}
				}
				run, _, err := e.svc.Enqueue(ctx, r)
				if err != nil {
					t.Fatal(err)
				}
				text := e.awaitLog(t, run, s.want, out)
				if s.event == "pull_request" && !strings.Contains(text, "saved: tools") {
					t.Errorf("the fork's save:\n%s", text)
				}
			}
		})
	}
}

// TestRealActionsCache is TestRealRunnersCache with GitHub's own
// actions/cache, fetched from github.com: it needs the network and node,
// so it runs only with HAGANE_ACTIONS_NETWORK=1.
func TestRealActionsCache(t *testing.T) {
	if os.Getenv("HAGANE_ACTIONS_NETWORK") != "1" {
		t.Skip("HAGANE_ACTIONS_NETWORK isn't 1")
	}
	const config = "cache:\n  enabled: false\nrunner:\n  envs:\n    ACTIONS_CACHE_URL: %s\n"
	for _, c := range []struct{ name, env string }{
		{"forgejo-runner", "HAGANE_FORGEJO_RUNNER"},
		{"gitea-runner", "HAGANE_GITEA_RUNNER"},
	} {
		t.Run(c.name, func(t *testing.T) {
			bin := os.Getenv(c.env)
			if bin == "" {
				t.Skipf("%s is unset (make runners)", c.env)
			}
			blobs, err := blobstore.NewDir(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			e := newEnvWith(t, actions.Options{Blobs: blobs})
			widgets := uuid.MustParse(fixture.RepoWidgets)
			tok, err := e.token(fixture.Alice, nil, &widgets, "standard")
			if err != nil {
				t.Fatal(err)
			}
			out := startRunner(t, e, bin, c.name, tok, fmt.Sprintf(config, actions.CacheURL(e.url)))
			sha := strings.Repeat("a", 40)
			// Each run's workspace is its own, so a hit is the cache's.
			for _, s := range []struct{ event, ref, trust, steps, want string }{
				{"push", "refs/heads/main", "trusted", `
      - run: mkdir -p deps && echo main-built > deps/f
      - uses: actions/cache/save@v4
        with: {path: deps, key: deps-1}
      - run: echo "saved deps"`, "saved deps"},
				{"pull_request", "refs/pull/1/head", "fork", `
      - uses: actions/cache/restore@v4
        with: {path: deps, key: deps-1}
      - run: |
          echo "restored: $(cat deps/f)"
      - run: mkdir -p tools && echo poison > tools/f
      - uses: actions/cache/save@v4
        with: {path: tools, key: tools-1}`, "restored: main-built"},
				{"push", "refs/heads/main", "trusted", `
      - uses: actions/cache/restore@v4
        with: {path: tools, key: tools-1}
      - run: |
          if [ -f tools/f ]; then echo "restored: $(cat tools/f)"; else echo "restored: none"; fi`, "restored: none"},
			} {
				r := actions.Run{Repo: widgets, Workflow: ".github/workflows/cache.yml", Name: "cache", Event: s.event, Ref: s.ref,
					Sha: sha, Source: sha, Trust: s.trust, Jobs: []actions.Job{{Key: "cache", Name: "cache", Class: "standard",
						RunsOn: []string{"hagane-test"}, Payload: []byte("name: cache\non: [push, pull_request]\njobs:\n  cache:\n    name: cache\n" +
							"    runs-on: hagane-test\n    steps:" + s.steps + "\n")}}}
				if s.event == "pull_request" {
					r.Payload = map[string]any{"action": "opened", "number": 1, "pull_request": map[string]any{"number": 1,
						"head": map[string]any{"ref": "feature/x", "sha": sha}, "base": map[string]any{"ref": "main"}}}
				}
				run, _, err := e.svc.Enqueue(ctx, r)
				if err != nil {
					t.Fatal(err)
				}
				text := e.awaitLog(t, run, s.want, out)
				t.Logf("%s (%s):\n%s", s.event, s.trust, text)
			}
		})
	}
}

// TestRealRunnersJit: a scaler's just-in-time runner, with no registration
// token, runs one job on each stock runner and exits: forgejo-runner's
// one-job with the credential as flags, gitea-runner's daemon from the
// .runner file in encoded_jit_config (docs/design/runner-autoscaling.md).
func TestRealRunnersJit(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, env string }{
		{"forgejo-runner", "HAGANE_FORGEJO_RUNNER"},
		{"gitea-runner", "HAGANE_GITEA_RUNNER"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			bin := os.Getenv(c.env)
			if bin == "" {
				t.Skipf("%s is unset (make runners)", c.env)
			}
			e := newEnv(t)
			org := uuid.MustParse(fixture.OrgAcme)
			tok, hash := actions.NewRunnerToken()
			tx, q, err := e.st.Tx(ctx, store.Caller{PrincipalID: fixture.Alice}, false)
			if err != nil {
				t.Fatal(err)
			}
			labels := []string{"hagane-jit:host"}
			r, err := q.CreateJitRunner(ctx, db.CreateJitRunnerParams{Org: &org, Class: "standard", Name: c.name, Labels: []string{"hagane-jit"},
				TokenHash: hash, Now: time.Now(), StartBy: time.Now().Add(10 * time.Minute)})
			if err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}

			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			var args []string
			switch c.name {
			case "forgejo-runner":
				if err := os.WriteFile(dir+"/token", []byte(tok), 0o600); err != nil {
					t.Fatal(err)
				}
				args = []string{"one-job", "--wait", "--url", e.url, "--uuid", r.Uuid.String(), "--token-url", "file://" + dir + "/token",
					"--label", labels[0]}
			default:
				raw, err := base64.StdEncoding.DecodeString(actions.JitConfig(r.ID, r.Uuid.String(), c.name, tok, e.url, labels))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(dir+"/.runner", raw, 0o600); err != nil {
					t.Fatal(err)
				}
				args = []string{"daemon"}
			}
			rctx, stop := context.WithTimeout(ctx, 3*time.Minute)
			defer stop()
			cmd := exec.CommandContext(rctx, bin, args...)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "HOME="+dir)
			out := &syncBuffer{}
			cmd.Stdout, cmd.Stderr = out, out
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()

			marker := "one job on " + c.name
			run, _, err := e.svc.Enqueue(ctx, actions.Run{Repo: uuid.MustParse(fixture.RepoWidgets), Workflow: ".github/workflows/jit.yml",
				Name: "jit", Event: "push", Ref: "refs/heads/main", Sha: strings.Repeat("a", 40), Source: strings.Repeat("a", 40), Trust: "trusted",
				Jobs: []actions.Job{{Key: "jit", Name: "jit", Class: "standard", RunsOn: []string{"hagane-jit"}, Payload: []byte(
					"name: jit\non: push\njobs:\n  jit:\n    name: jit\n    runs-on: hagane-jit\n    steps:\n      - run: echo \"" + marker + "\"\n")}}})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("log:\n%s", e.awaitLog(t, run, marker, out))
			// One job, then the runner exits by itself.
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("the runner exited with %v\n%s", err, out.String())
				}
			case <-time.After(time.Minute):
				t.Fatalf("the runner didn't exit after its one job\n%s", out.String())
			}
		})
	}
}
