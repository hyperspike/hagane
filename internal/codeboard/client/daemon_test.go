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
	get := LayerEnv(map[string]string{"HAGANE_CA_FILE": "/mine.pem", "HAGANE_TOKEN": ""},
		map[string]string{"HAGANE_URL": "https://hagane", "HAGANE_CA_FILE": "/default.pem", "HAGANE_TOKEN": "hg_default",
			"HAGANE_REPO": "acme/other", "CLAUDE_CODE_SESSION_ID": "theirs"})
	for k, want := range map[string]string{
		"HAGANE_URL":     "https://hagane", // defaulted
		"HAGANE_CA_FILE": "/mine.pem",      // the shim's own wins
		"HAGANE_TOKEN":   "",               // set, even empty, is the shim's
		// Never another session's repository or host session.
		"HAGANE_REPO": "", "CLAUDE_CODE_SESSION_ID": "",
	} {
		if got := get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if f := FilterEnv(map[string]string{"HAGANE_TOKEN": "x", "LD_PRELOAD": "/evil.so", "PATH": "/tmp"}); len(f) != 1 {
		t.Errorf("FilterEnv kept %v", f)
	}
}

func TestDaemonConfigRefusesReadableTokens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "client.json")
	if c, err := LoadDaemonConfig(path); err != nil || len(c.Watch) != 0 {
		t.Fatalf("missing file: %+v %v", c, err)
	}
	cfg := DaemonConfig{Env: map[string]string{"HAGANE_URL": "https://hagane"},
		Watch: []WatchEntry{{Dir: "/src/a", Env: map[string]string{"HAGANE_TOKEN": "hg_secret"}}}}
	if err := SaveDaemonConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("saved with mode %v", fi.Mode().Perm())
	}
	if got, err := LoadDaemonConfig(path); err != nil || got.Watch[0].Env["HAGANE_TOKEN"] != "hg_secret" {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDaemonConfig(path); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("a world-readable token was accepted: %v", err)
	}
	// Without a token, a readable file is fine.
	if err := os.WriteFile(path, []byte(`{"env":{"HAGANE_URL":"https://hagane"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDaemonConfig(path); err != nil {
		t.Fatalf("a file without tokens: %v", err)
	}
}

func TestWatchVarsKeepNoSessionIdentity(t *testing.T) {
	got := watchVars(map[string]string{"HAGANE_URL": "s", "HAGANE_REPO": "acme/r", "HAGANE_TOKEN": "t",
		"CLAUDE_CODE_SESSION_ID": "x"})
	keys := make([]string, 0, len(got))
	for k := range got {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if want := []string{"HAGANE_REPO", "HAGANE_TOKEN", "HAGANE_URL"}; !slices.Equal(keys, want) {
		t.Errorf("watch entry keeps %v, want %v", keys, want)
	}
}

// One watcher per key however many sessions hold it, and a pin; it stops
// with the last release.
func TestWatcherPoolShares(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	repo := emptyRepo(t)
	pool := NewWatcherPool(ctx, nil)
	key := WatchKey{GitDir: repo.GitDir, URL: "https://hagane", Owner: "acme", Repo: "x"}
	started := 0
	newIndexer := func() *Indexer {
		started++
		return &Indexer{Repo: repo}
	}
	x1, release1 := pool.Acquire(key, false, newIndexer)
	x2, release2 := pool.Acquire(key, false, newIndexer)
	_, unpin := pool.Acquire(key, true, newIndexer)
	if x1 != x2 || started != 1 || pool.Len() != 1 {
		t.Fatalf("two sessions and a pin started %d watchers", started)
	}
	release2()
	release2() // idempotent
	if st := pool.Status(); len(st) != 1 || st[0].Sessions != 1 || !st[0].Pinned || st[0].Repo != "acme/x" {
		t.Fatalf("status %+v", st)
	}
	release1()
	if pool.Len() != 1 {
		t.Fatal("the pin no longer holds the watcher")
	}
	unpin()
	if pool.Len() != 0 {
		t.Fatal("the last release left the watcher running")
	}
	// Draining stops watchers still held; their holders' releases after it
	// are harmless, and new watchers do not start.
	_, held := pool.Acquire(key, false, newIndexer)
	pool.Drain(time.Second)
	held()
	_, release := pool.Acquire(key, true, newIndexer)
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
