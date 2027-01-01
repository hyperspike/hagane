package hags_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/hyperspike/hagane/internal/actions"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/actions/gen/runner/v1/runnerv1connect"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
	"github.com/hyperspike/hagane/internal/store"
)

// TestPullRequestWork: what a session does on its own pull request with
// gh, with hags: checks (required ones, waited for), a comment, reviews,
// labels, a title and the diff, finding the pull request by the
// checkout's branch.
func TestPullRequestWork(t *testing.T) {
	t.Parallel()
	s := servertest.New(t)
	ts := httptest.NewServer(server.New(s.Server))
	t.Cleanup(ts.Close)
	dir := t.TempDir()
	env := func(token string) map[string]string {
		return map[string]string{"HAGANE_URL": ts.URL, "HAGANE_TOKEN": token, "HAGANE_REPO": "acme/widgets"}
	}
	bob := &runner{t: t, dir: dir, set: map[string]string{}, env: env(fixture.TokenBob)}
	alice := &runner{t: t, dir: dir, set: map[string]string{}, env: env(fixture.TokenAlice)}

	// main needs lint; bob's branch has a pull request, and is checked out.
	alice.ok(`{"name":"ci","target":"branch","enforcement":"active","conditions":{"ref_name":{"include":["~DEFAULT_BRANCH"],"exclude":[]}},
		"rules":[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"lint"}]}}]}`,
		"api", "/repos/{owner}/{repo}/rulesets", "--input", "-")
	alice.ok("", "api", "-X", "POST", "/repos/{owner}/{repo}/labels", "-f", "name=ready", "-f", "color=00aa00")
	alice.ok("", "api", "-X", "POST", "/repos/{owner}/{repo}/labels", "-f", "name=wip", "-f", "color=aaaa00")
	bob.ok("", "api", "-X", "POST", "/repos/{owner}/{repo}/branches", "-f", "name=session", "-f", "from=main")
	s.Git.PushAs(fixture.RepoWidgets, "session", "a change", map[string]string{"session.txt": "hello\n"}, 0)
	pr := lastNumber(t, bob.ok("", "pr", "create", "--title", "A session's work", "--head", "session"))
	if out, err := exec.Command("git", "init", "-q", "-b", "session", dir).CombinedOutput(); err != nil { //nolint:gosec // G204: the test's own checkout
		t.Fatalf("git init: %v %s", err, out)
	}
	if out := bob.ok("", "pr", "view"); !strings.Contains(out, "A session's work #"+pr) {
		t.Fatalf("pr view on the branch: %q", out)
	}
	var p struct {
		Head struct{ Sha string } `json:"head"`
	}
	if err := json.Unmarshal([]byte(bob.ok("", "pr", "view", "--json")), &p); err != nil || p.Head.Sha == "" {
		t.Fatalf("pr view --json: %v %+v", err, p)
	}
	status := func(context, state string) {
		t.Helper()
		bob.ok("", "api", "-X", "POST", "/repos/{owner}/{repo}/statuses/"+p.Head.Sha, "-f", "context="+context, "-f", "state="+state)
	}

	// Nothing has reported lint: pending (8), and merging is blocked.
	out, errs, code := bob.run("", "pr", "checks")
	if code != 8 || !strings.Contains(out, "lint") || !strings.Contains(out, "expected") || !strings.Contains(out, "required") ||
		!strings.Contains(out, "Blocked:") {
		t.Errorf("no checks yet: %d %q %q", code, out, errs)
	}
	status("lint", "failure")
	status("docs", "pending")
	if out, _, code := bob.run("", "pr", "checks", pr); code != 1 || !strings.Contains(out, "fail") {
		t.Errorf("lint failed: %d %q", code, out)
	}
	status("lint", "success")
	if out, _, code := bob.run("", "pr", "checks", "--required"); code != 0 || strings.Contains(out, "docs") {
		t.Errorf("--required, lint passed: %d %q", code, out)
	}
	var rep struct {
		Sha    string `json:"sha"`
		Checks []struct {
			Name, State string
			Required    bool
		} `json:"checks"`
	}
	out, _, code = bob.run("", "pr", "checks", "--json")
	if err := json.Unmarshal([]byte(out), &rep); err != nil || code != 8 || rep.Sha != p.Head.Sha || len(rep.Checks) != 2 ||
		rep.Checks[0].Name != "docs" || rep.Checks[0].State != "pending" || rep.Checks[1].State != "pass" || !rep.Checks[1].Required {
		t.Errorf("--json with docs pending: %d %v %s", code, err, out)
	}
	// --watch waits for docs.
	done := make(chan int, 1)
	var watched, waited string
	go func() {
		var c int
		watched, waited, c = bob.run("", "pr", "checks", "--watch", "--interval", "20ms")
		done <- c
	}()
	status("docs", "success")
	select {
	case code := <-done:
		if code != 0 || !strings.Contains(watched, "docs") || strings.Contains(watched, "pending") {
			t.Errorf("--watch: %d %q %q", code, watched, waited)
		}
	case <-time.After(2 * time.Minute):
		t.Fatal("--watch didn't finish")
	}

	// A comment, reviews, an edit and the diff.
	if out := bob.ok("", "pr", "comment", "--body", "Ready for a look."); !strings.Contains(out, "/pulls/"+pr+"#comment-") {
		t.Errorf("pr comment: %q", out)
	}
	if out := bob.ok("", "issue", "view", pr, "--comments"); !strings.Contains(out, "Ready for a look.") {
		t.Errorf("the comment: %q", out)
	}
	if _, errs, code := bob.run("", "pr", "review", pr, "--request-changes"); code != 1 || !strings.Contains(errs, "--body") {
		t.Errorf("asking for changes without saying which: %d %q", code, errs)
	}
	if _, errs, code := bob.run("", "pr", "review", pr, "--approve", "--comment"); code != 1 || !strings.Contains(errs, "one of") {
		t.Errorf("two events: %d %q", code, errs)
	}
	if out := bob.ok("", "pr", "review", pr, "--comment", "--body", "A note on my own."); !strings.Contains(out, "Reviewed #"+pr) {
		t.Errorf("bob reviews his own: %q", out)
	}
	if out := alice.ok("", "pr", "review", pr, "--approve"); !strings.Contains(out, "Approved #"+pr) {
		t.Errorf("alice approves: %q", out)
	}
	if out := bob.ok("", "pr", "view", pr); !strings.Contains(out, "Review: approved") {
		t.Errorf("after the approval: %q", out)
	}
	bob.ok("", "pr", "edit", "--title", "A session's work, done", "--add-label", "ready,wip")
	bob.ok("", "pr", "edit", pr, "--remove-label", "WIP")
	var edited struct {
		Issue struct {
			Title  string
			Labels []struct{ Name string }
		}
	}
	if err := json.Unmarshal([]byte(bob.ok("", "pr", "view", pr, "--json")), &edited); err != nil || edited.Issue.Title != "A session's work, done" ||
		len(edited.Issue.Labels) != 1 || edited.Issue.Labels[0].Name != "ready" {
		t.Errorf("pr edit: %v %+v", err, edited)
	}
	if _, errs, code := bob.run("", "pr", "edit", pr, "--remove-label", "nope"); code != 1 || !strings.Contains(errs, `no label "nope"`) {
		t.Errorf("removing a label it hasn't: %d %q", code, errs)
	}
	if _, _, code := bob.run("", "pr", "edit", pr); code != 1 {
		t.Errorf("an edit of nothing: %d", code)
	}
	diff := bob.ok("", "pr", "diff")
	if !strings.Contains(diff, "diff --git a/session.txt b/session.txt\nnew file mode 100644\n--- /dev/null\n+++ b/session.txt\n@@") ||
		!strings.Contains(diff, "+hello\n") {
		t.Errorf("pr diff: %q", diff)
	}
	if out := bob.ok("", "pr", "diff", pr, "--name-only"); strings.TrimSpace(out) != "session.txt" {
		t.Errorf("pr diff --name-only: %q", out)
	}
	// Another branch, with no pull request, has to name one.
	if out, err := exec.Command("git", "-C", dir, "checkout", "-q", "-b", "other").CombinedOutput(); err != nil { //nolint:gosec // G204: the test's own checkout
		t.Fatalf("git checkout: %v %s", err, out)
	}
	if _, errs, code := bob.run("", "pr", "checks"); code != 1 || !strings.Contains(errs, "no open pull request from other") {
		t.Errorf("a branch with none: %d %q", code, errs)
	}
	if out := bob.ok("", "pr", "view", ts.URL+"/acme/widgets/pulls/"+pr); !strings.Contains(out, "#"+pr) {
		t.Errorf("pr view URL: %q", out)
	}
}

// TestRunsAndReleaseFiles: a failed run's log, and running its failed
// jobs again; a release made with generated notes and files, and a file
// added, then replaced.
func TestRunsAndReleaseFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := servertest.New(t)
	ts := httptest.NewServer(server.New(s.Server))
	t.Cleanup(ts.Close)
	dir := t.TempDir()
	env := func(token string) map[string]string {
		return map[string]string{"HAGANE_URL": ts.URL, "HAGANE_TOKEN": token, "HAGANE_REPO": "acme/widgets"}
	}
	bob := &runner{t: t, dir: dir, set: map[string]string{}, env: env(fixture.TokenBob)}
	alice := &runner{t: t, dir: dir, set: map[string]string{}, env: env(fixture.TokenAlice)}

	// A push runs a workflow of one job, which a runner fails.
	if _, err := s.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	s.Git.UserIDs = map[string]int64{"bob": 42}
	svc := actions.NewService(&store.Store{Pool: s.DB.App}, actions.Options{URL: ts.URL, Now: func() time.Time { return fixture.Now }, Secrets: s.Secrets})
	drain := func() {
		t.Helper()
		if err := s.Pushes(ctx); err != nil {
			t.Fatal(err)
		}
		if err := s.TriggerActions(ctx, svc); err != nil {
			t.Fatal(err)
		}
	}
	drain()
	s.Git.PushAs(fixture.RepoWidgets, "main", "CI", map[string]string{".github/workflows/ci.yml": "name: CI\non: push\njobs:\n  test:\n    runs-on: linux\n    steps: [{run: make test}]\n"}, 42)
	drain()
	var tok struct{ Token string }
	if err := json.Unmarshal([]byte(alice.ok("{}", "api", "-X", "POST", "/repos/{owner}/{repo}/actions/runners/registration-token", "--input", "-")), &tok); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle(actions.Prefix+"/", svc.Handler())
	rs := httptest.NewServer(mux)
	t.Cleanup(rs.Close)
	rc := runnerv1connect.NewRunnerServiceClient(rs.Client(), rs.URL+actions.Prefix)
	reg, err := rc.Register(ctx, connect.NewRequest(&runnerv1.RegisterRequest{Name: "r", Token: tok.Token, Labels: []string{"linux:host"}}))
	if err != nil {
		t.Fatal(err)
	}
	u, k := reg.Msg.Runner.Uuid, reg.Msg.Runner.Token
	task, err := rc.FetchTask(ctx, authed(connect.NewRequest(&runnerv1.FetchTaskRequest{}), u, k))
	if err != nil || task.Msg.Task == nil {
		t.Fatalf("fetch: %v %v", task, err)
	}
	id := task.Msg.Task.Id
	if _, err := rc.UpdateLog(ctx, authed(connect.NewRequest(&runnerv1.UpdateLogRequest{TaskId: id, Rows: []*runnerv1.LogRow{
		{Content: "go test ./..."}, {Content: "FAIL widgets 0.1s"}}, NoMore: true}), u, k)); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.UpdateTask(ctx, authed(connect.NewRequest(&runnerv1.UpdateTaskRequest{State: &runnerv1.TaskState{Id: id,
		Result: runnerv1.Result_RESULT_FAILURE}}), u, k)); err != nil {
		t.Fatal(err)
	}

	if out := bob.ok("", "run", "list"); !strings.Contains(out, "#1") || !strings.Contains(out, "failure") {
		t.Errorf("run list: %q", out)
	}
	if out, _, code := bob.run("", "run", "view", "1"); code != 1 || !strings.Contains(out, "test") {
		t.Errorf("run view: %d %q", code, out)
	}
	if out, _, code := bob.run("", "run", "view", "1", "--log-failed"); code != 1 || out != "test\tgo test ./...\ntest\tFAIL widgets 0.1s\n" {
		t.Errorf("run view --log-failed: %d %q", code, out)
	}
	if _, errs, code := bob.run("", "run", "view", "1", "--log", "--job", "999999"); code != 1 || !strings.Contains(errs, "no job 999999") {
		t.Errorf("--job of another run: %d %q", code, errs)
	}
	if out := bob.ok("", "run", "rerun", "1", "--failed"); !strings.Contains(out, "Run #1 runs again, attempt 2.") {
		t.Errorf("run rerun --failed: %q", out)
	}
	if _, errs, code := bob.run("", "run", "rerun", "1"); code != 1 || !strings.Contains(errs, "409") {
		t.Errorf("rerunning a run that runs: %d %q", code, errs)
	}

	// A release with its notes written from what merged, and two files.
	bob.ok("", "api", "-X", "POST", "/repos/{owner}/{repo}/branches", "-f", "name=feature", "-f", "from=main")
	s.Git.PushAs(fixture.RepoWidgets, "feature", "a feature", map[string]string{"f.txt": "f"}, 0)
	pr := lastNumber(t, bob.ok("", "pr", "create", "--title", "Add the feature", "--head", "feature"))
	bob.ok("", "pr", "merge", pr, "--method", "squash")
	for name, body := range map[string]string{"widgets.tar.gz": "tarball", "SHA256SUMS": "sums"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, code := bob.run("", "release", "create", "v1.0.0", "missing.zip"); code != 1 {
		t.Errorf("a missing file: %d", code)
	}
	if out, _, code := bob.run("", "release", "list"); code != 0 || strings.Contains(out, "v1.0.0") {
		t.Errorf("a missing file made a release: %q", out)
	}
	bob.ok("Highlights.", "release", "create", "v1.0.0", "--target", "main", "--notes", "-", "--generate-notes", "widgets.tar.gz", filepath.Join(dir, "SHA256SUMS"))
	var rel struct {
		Draft  bool
		Body   string
		Assets []struct {
			Name string
			Size int64
		}
	}
	if err := json.Unmarshal([]byte(bob.ok("", "release", "view", "v1.0.0", "--json")), &rel); err != nil || rel.Draft ||
		!strings.HasPrefix(rel.Body, "Highlights.\n\n") || !strings.Contains(rel.Body, "Add the feature") || len(rel.Assets) != 2 {
		t.Errorf("release create: %v %+v", err, rel)
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte("new sums"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, code := bob.run("", "release", "upload", "v1.0.0", "SHA256SUMS"); code != 1 {
		t.Errorf("a second file of a name: %d", code)
	}
	if out := bob.ok("", "release", "upload", "v1.0.0", "SHA256SUMS", "--clobber"); !strings.Contains(out, "SHA256SUMS\t8 bytes") {
		t.Errorf("release upload --clobber: %q", out)
	}
}

// authed is r with a registered runner's headers.
func authed[T any](r *connect.Request[T], uuid, token string) *connect.Request[T] {
	r.Header().Set("x-runner-uuid", uuid)
	r.Header().Set("x-runner-token", token)
	return r
}
