package actions_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/fixture"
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
			dir := t.TempDir()
			cmd := func(ctx context.Context, args ...string) *exec.Cmd {
				x := exec.CommandContext(ctx, bin, args...)
				x.Dir = dir
				x.Env = append(os.Environ(), "HOME="+dir)
				return x
			}
			if out, err := cmd(ctx, "register", "--no-interactive", "--instance", e.url, "--token", tok,
				"--name", c.name, "--labels", "hagane-test:host").CombinedOutput(); err != nil {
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
				text := e.awaitLog(t, run, marker, &out)
				t.Logf("%s log:\n%s", ev.event, text)
			}
		})
	}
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
	if s := e.runStatus(run); s != "success" {
		t.Fatalf("the run is %s\n%s", s, out.String())
	}
	var task int64
	if err := e.d.Super.QueryRow(ctx, `SELECT t.id FROM job_tasks t JOIN workflow_jobs j ON j.id = t.job_id WHERE j.run_id = $1`,
		run).Scan(&task); err != nil {
		t.Fatal(err)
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
