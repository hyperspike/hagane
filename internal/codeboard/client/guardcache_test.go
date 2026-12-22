package client

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// guardRepo is a committed repository with a synced graph status, its
// guard state under a private cache directory.
type guardRepo struct {
	t    *testing.T
	dir  string
	git  *git.Repository
	repo *Repo
}

func newGuardRepo(t *testing.T) *guardRepo {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	dir := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	r, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	g := &guardRepo{t: t, dir: dir, git: r}
	g.write("a/b.go", "package a\n")
	g.commit()
	if g.repo, err = OpenRepo(dir); err != nil {
		t.Fatal(err)
	}
	g.sync()
	return g
}

func (g *guardRepo) write(rel, body string) {
	g.t.Helper()
	p := filepath.Join(g.dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		g.t.Fatal(err)
	}
}

func (g *guardRepo) commit() {
	g.t.Helper()
	wt, err := g.git.Worktree()
	if err != nil {
		g.t.Fatal(err)
	}
	if err := wt.AddGlob("a"); err != nil {
		g.t.Fatal(err)
	}
	sig := &object.Signature{Name: "t", Email: "t@example.com", When: time.Now()}
	if _, err := wt.Commit("c", &git.CommitOptions{Author: sig}); err != nil {
		g.t.Fatal(err)
	}
}

// sync records HEAD as synced, as the syncer does.
func (g *guardRepo) sync() {
	g.t.Helper()
	head, err := g.repo.Head()
	if err != nil {
		g.t.Fatal(err)
	}
	guard, err := DefaultGuard(g.repo.GitDir)
	if err != nil {
		g.t.Fatal(err)
	}
	if err := guard.SaveStatus(GraphStatus{Ref: head.Ref, Commit: head.Commit, Files: []string{"a/b.go"}}); err != nil {
		g.t.Fatal(err)
	}
}

// inProcess is what `codeboard client hook-guard` answers.
func (g *guardRepo) inProcess(in GuardInput, strict bool) string {
	g.t.Helper()
	repo, err := OpenRepo(in.Cwd)
	if err != nil {
		return ""
	}
	guard, err := DefaultGuard(repo.GitDir)
	if err != nil {
		g.t.Fatal(err)
	}
	head, _ := repo.Head()
	return guard.Decide(in, GuardOptions{Strict: strict, Root: repo.Root, Head: head, Unchanged: repo.Unchanged})
}

func (g *guardRepo) call(session, tool string, input map[string]any) GuardInput {
	b, _ := json.Marshal(input)
	return GuardInput{SessionID: session, Cwd: g.dir, HookEventName: "PreToolUse", ToolName: tool, ToolInput: b}
}

func TestGuardCacheAnswersAsTheHookDoes(t *testing.T) {
	g := newGuardRepo(t)
	c := newGuardCache()
	sed := func(session string) GuardInput {
		return g.call(session, "Bash", map[string]any{"command": "sed -n '1,2p' a/b.go"})
	}
	denied := func(out string) bool { return strings.Contains(out, `"permissionDecision":"deny"`) }
	check := func(what string, wantDeny bool, session string) {
		t.Helper()
		got, want := c.Decide(sed(session), true), g.inProcess(sed(session+"-ref"), true)
		if denied(got) != wantDeny || denied(want) != wantDeny {
			t.Fatalf("%s: daemon %q, in process %q, want deny=%v", what, got, want, wantDeny)
		}
		if got != want {
			t.Fatalf("%s: daemon and in-process answers differ:\n%s\n%s", what, got, want)
		}
	}
	check("committed file", true, "s1")
	check("asked again", true, "s1")

	// Edits to the working copy go through at once.
	g.write("a/b.go", "package a // edited\n")
	check("edited file", false, "s2")

	// A commit moves HEAD past the graph: nothing is refused while it lags.
	g.commit()
	check("graph behind HEAD", false, "s3")

	// Once the syncer catches up, the new status is picked up and HEAD's
	// new blob is compared.
	g.sync()
	check("after sync", true, "s4")

	// Not strict: no denial, the same nudge either way.
	if got, want := c.Decide(sed("s5"), false), g.inProcess(sed("s5-ref"), false); denied(got) || got != want {
		t.Fatalf("not strict: daemon %q, in process %q", got, want)
	}
}

func TestGuardCacheIgnoresUnusablePayloads(t *testing.T) {
	g := newGuardRepo(t)
	c := newGuardCache()
	in := g.call("s1", "Bash", map[string]any{"command": "cat a/b.go"})
	for name, mutate := range map[string]func(*GuardInput){
		"no cwd":          func(in *GuardInput) { in.Cwd = "" },
		"relative cwd":    func(in *GuardInput) { in.Cwd = "a" },
		"no session":      func(in *GuardInput) { in.SessionID = "" },
		"not a repo":      func(in *GuardInput) { in.Cwd = t.TempDir() },
		"cwd escapes":     func(in *GuardInput) { in.Cwd = g.dir + "/../" },
		"unknown tool":    func(in *GuardInput) { in.ToolName = "Write" },
		"garbage command": func(in *GuardInput) { in.ToolInput = json.RawMessage(`"x"`) },
	} {
		bad := in
		mutate(&bad)
		if out := c.Decide(bad, true); out != "" {
			t.Errorf("%s: %s", name, out)
		}
	}
	// No graph synced: silent.
	guard, _ := DefaultGuard(g.repo.GitDir)
	if err := os.Remove(filepath.Join(guard.Dir, "graph.json")); err != nil {
		t.Fatal(err)
	}
	if out := c.Decide(in, true); out != "" {
		t.Errorf("without a graph: %s", out)
	}
}

func TestGuardCacheDropsUnusedEntries(t *testing.T) {
	g := newGuardRepo(t)
	c := newGuardCache()
	now := time.Now()
	c.now = func() time.Time { return now }
	in := g.call("s1", "Bash", map[string]any{"command": "cat a/b.go"})
	c.Decide(in, true)
	if len(c.entries) != 1 || len(c.dirs) != 1 {
		t.Fatalf("entries %d, dirs %d", len(c.entries), len(c.dirs))
	}
	now = now.Add(guardEntryTTL + 2*time.Minute)
	c.Decide(GuardInput{SessionID: "s1", Cwd: t.TempDir()}, true) // a sweep, outside any repository
	if len(c.entries) != 0 || len(c.dirs) != 0 {
		t.Fatalf("after the TTL: entries %d, dirs %d", len(c.entries), len(c.dirs))
	}
}
