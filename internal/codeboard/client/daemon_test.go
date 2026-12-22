package client

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLayerEnvDefaultsOnlyConnectionSettings(t *testing.T) {
	get := LayerEnv(map[string]string{"CODEBOARD_SCOPE": "acme/mine", "CODEBOARD_TOKEN": ""},
		map[string]string{"CODEBOARD_SERVER": "https://cb", "CODEBOARD_SCOPE": "acme/default", "CODEBOARD_TOKEN": "cb_default",
			"CODEBOARD_REPO": "other", "CLAUDE_CODE_SESSION_ID": "theirs", "CODEBOARD_AGENT_TOKEN": "theirs"})
	for k, want := range map[string]string{
		"CODEBOARD_SERVER": "https://cb", // defaulted
		"CODEBOARD_SCOPE":  "acme/mine",  // the shim's own wins
		"CODEBOARD_TOKEN":  "",           // set, even empty, is the shim's
		// Never another session's identity.
		"CODEBOARD_REPO": "", "CLAUDE_CODE_SESSION_ID": "", "CODEBOARD_AGENT_TOKEN": "",
	} {
		if got := get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if f := FilterEnv(map[string]string{"CODEBOARD_TOKEN": "x", "LD_PRELOAD": "/evil.so", "PATH": "/tmp"}); len(f) != 1 {
		t.Errorf("FilterEnv kept %v", f)
	}
}

func TestDaemonConfigRefusesReadableTokens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "client.json")
	if c, err := LoadDaemonConfig(path); err != nil || len(c.Watch) != 0 {
		t.Fatalf("missing file: %+v %v", c, err)
	}
	cfg := DaemonConfig{Env: map[string]string{"CODEBOARD_SERVER": "https://cb"},
		Watch: []WatchEntry{{Dir: "/src/a", Env: map[string]string{"CODEBOARD_TOKEN": "cb_secret"}}}}
	if err := SaveDaemonConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("saved with mode %v", fi.Mode().Perm())
	}
	if got, err := LoadDaemonConfig(path); err != nil || got.Watch[0].Env["CODEBOARD_TOKEN"] != "cb_secret" {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDaemonConfig(path); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("a world-readable token was accepted: %v", err)
	}
	// Without a token, a readable file is fine.
	if err := os.WriteFile(path, []byte(`{"env":{"CODEBOARD_SERVER":"https://cb"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDaemonConfig(path); err != nil {
		t.Fatalf("a file without tokens: %v", err)
	}
}

func TestWatchVarsKeepNoSessionIdentity(t *testing.T) {
	got := watchVars(map[string]string{"CODEBOARD_SERVER": "s", "CODEBOARD_REPO": "r", "CODEBOARD_TOKEN": "t",
		"CLAUDE_CODE_SESSION_ID": "x", "CODEBOARD_AGENT_TOKEN": "y", "CODEBOARD_AGENT_NAME": "z"})
	keys := make([]string, 0, len(got))
	for k := range got {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if want := []string{"CODEBOARD_REPO", "CODEBOARD_SERVER", "CODEBOARD_TOKEN"}; !slices.Equal(keys, want) {
		t.Errorf("watch entry keeps %v, want %v", keys, want)
	}
}

// One watcher per key however many sessions hold it; it follows the
// latest live session's identity, and stops with the last release.
func TestWatcherPoolSharesAndFollows(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	repo := emptyRepo(t)
	pool := NewWatcherPool(ctx, nil)
	key := WatchKey{GitDir: repo.GitDir, Server: "s", Scope: "acme/x", Repo: "x"}
	started := 0
	var own *Identity
	newSyncer := func(id *Identity) *Syncer {
		started++
		own = id
		return &Syncer{Repo: repo}
	}
	a, b := &Identity{}, &Identity{}
	a.set("tok-a", "sess-a", "@me/a")
	b.set("tok-b", "sess-b", "@me/b")
	s1, release1 := pool.Acquire(key, a, newSyncer)
	s2, release2 := pool.Acquire(key, b, newSyncer)
	if s1 != s2 || started != 1 || pool.Len() != 1 {
		t.Fatalf("two sessions started %d watchers", started)
	}
	if tok, sess := own.headers(); tok != "tok-b" || sess != "sess-b" {
		t.Fatalf("watcher acts as %s/%s, want the latest session", tok, sess)
	}
	release2()
	release2() // idempotent
	if tok, _ := own.headers(); tok != "tok-a" {
		t.Fatalf("after b left the watcher acts as %q", tok)
	}
	if st := pool.Status(); len(st) != 1 || st[0].Sessions != 1 {
		t.Fatalf("status %+v", st)
	}
	release1()
	if tok, _ := own.headers(); tok != "" {
		t.Fatalf("with no session the watcher still acts as %q", tok)
	}
	if pool.Len() != 0 {
		t.Fatal("the last release left the watcher running")
	}
	// Draining stops watchers still held; their holders' releases after it
	// are harmless, and new watchers do not start.
	_, held := pool.Acquire(key, a, newSyncer)
	pool.Drain(time.Second)
	held()
	_, release := pool.Acquire(key, nil, newSyncer)
	release()
}

// emptyRepo is a git repository with no commits, so a watcher's syncs
// skip without a server.
func emptyRepo(t *testing.T) *Repo {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".git", "refs", "heads"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"HEAD": "ref: refs/heads/main\n", "config": "[core]\n\trepositoryformatversion = 0\n"} {
		if err := os.WriteFile(filepath.Join(dir, ".git", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, ".git", "objects"), 0o755); err != nil {
		t.Fatal(err)
	}
	r, err := OpenRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
