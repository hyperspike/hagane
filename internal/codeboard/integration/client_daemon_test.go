package integration

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/shim"
)

// daemonEnv is a client daemon run in process for a test, with its own
// socket directory, config file and cache.
type daemonEnv struct {
	t      *testing.T
	paths  shim.DaemonPaths
	build  shim.Build
	done   chan error
	cancel context.CancelFunc
	logs   *syncBuffer
	d      *client.Daemon
}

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

func startDaemon(t *testing.T, defaults map[string]string) *daemonEnv {
	t.Helper()
	// Sessions keep agents, inboxes and sync state in the user cache.
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	// Socket paths are short (104 bytes on macOS): not under t.TempDir().
	dir, err := os.MkdirTemp("", "cbd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	e := &daemonEnv{t: t, paths: shim.DaemonPathsIn(filepath.Join(dir, "run"), filepath.Join(dir, "daemon.log"),
		filepath.Join(dir, "client.json")), build: shim.Build{Version: "test", Exe: "/test/codeboard", Size: 1, ModTime: 100},
		done: make(chan error, 1), logs: &syncBuffer{}}
	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	e.d = &client.Daemon{Paths: e.paths, Linger: 0, Build: e.build, Version: "test", UserAgent: "codeboard-client/test",
		Logger: slog.New(slog.NewTextHandler(e.logs, nil)), Env: defaults}
	go func() { e.done <- e.d.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-e.done:
			if err != nil {
				t.Errorf("daemon: %v", err)
			}
		case <-time.After(30 * time.Second):
			t.Error("the daemon did not stop")
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		if c, err := net.Dial("unix", e.paths.Socket); err == nil {
			_ = c.Close()
			return e
		}
		if time.Now().After(deadline) {
			t.Fatalf("the daemon did not listen:\n%s", e.logs)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (e *daemonEnv) shimConfig(dir string, env map[string]string) shim.Config {
	return shim.Config{Paths: e.paths, Build: e.build, Dir: dir, Mode: "run", Env: env,
		// Never start a daemon from a test: the one under test is running.
		Exe: "/nonexistent", StartTimeout: time.Second, DrainTimeout: 30 * time.Second}
}

// attach runs a shim for dir in process, as codeboard-shim would, and
// returns an MCP client session through it.
func (e *daemonEnv) attach(dir string, env map[string]string) (*mcp.ClientSession, <-chan error) {
	e.t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := e.shimConfig(dir, env)
	c.Stdin, c.Stdout = inR, outW
	res := make(chan error, 1)
	go func() {
		err := shim.Run(context.Background(), c)
		_ = outW.Close()
		res <- err
	}()
	cl := mcp.NewClient(&mcp.Implementation{Name: "test-host", Version: "0"}, nil)
	s, err := cl.Connect(context.Background(), &mcp.IOTransport{Reader: outR, Writer: inW}, nil)
	if err != nil {
		select {
		case serr := <-res:
			e.t.Fatalf("connect through the shim: %v (shim: %v)\n%s", err, serr, e.logs)
		default:
		}
		e.t.Fatalf("connect through the shim: %v\n%s", err, e.logs)
	}
	return s, res
}

func (e *daemonEnv) status() client.DaemonStatus {
	e.t.Helper()
	raw, err := shim.Control(e.shimConfig("", nil), "status", false)
	if err != nil {
		e.t.Fatal(err)
	}
	var st client.DaemonStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		e.t.Fatal(err)
	}
	return st
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func toolNames(t *testing.T, s *mcp.ClientSession) []string {
	t.Helper()
	var names []string
	for tool, err := range s.Tools(context.Background(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, tool.Name)
	}
	return names
}

func sessionEnv(e *graphEnv, host string) map[string]string {
	return map[string]string{"CODEBOARD_SERVER": e.url, "CODEBOARD_TOKEN": e.writer, "CODEBOARD_SCOPE": "acme/platform/payments",
		"CODEBOARD_REPO": "shop", "CODEBOARD_CLIENT_SOURCE": "off", "CLAUDE_CODE_SESSION_ID": host}
}

// TestClientDaemonServesSessions: shims in one worktree share one watcher
// and the cached tool lists, each with its own agent session; commits sync
// once; the last shim leaving stops the watcher; the watch list keeps a
// worktree in sync with no session open.
func TestClientDaemonServesSessions(t *testing.T) {
	e := newGraphEnv(t, 0)
	g := newGitRepo(t)
	g.write("cart/cart.go", "package cart\n\nfunc New() int { return 1 }\n")
	g.commit("first")
	d := startDaemon(t, nil)

	s1, res1 := d.attach(g.dir, sessionEnv(e, "host-1"))
	if names := toolNames(t, s1); !slices.Contains(names, "codeboard_sync_status") || !slices.Contains(names, "graph_find") {
		t.Fatalf("tools through the daemon: %v", names)
	}
	s2, res2 := d.attach(g.dir, sessionEnv(e, "host-2"))
	if len(toolNames(t, s2)) == 0 {
		t.Fatal("the second session serves no tools")
	}
	eventually(t, "the first sync", func() bool { return slices.Contains(e.graphKeys(t), "cart::New") })
	st := d.status()
	if len(st.Sessions) != 2 || len(st.Watchers) != 1 || st.Watchers[0].Sessions != 2 || st.ToolLists != 1 {
		t.Fatalf("two sessions in one worktree: %+v", st)
	}
	agents := map[string]bool{}
	for _, s := range st.Sessions {
		agents[s.Agent] = true
		if s.Worktree != g.dir && !strings.HasSuffix(g.dir, s.Worktree) && s.Worktree == "" {
			t.Errorf("session worktree %q", s.Worktree)
		}
	}
	if len(agents) != 1 || agents[""] {
		t.Fatalf("sessions of one worktree act as one agent: %v", agents)
	}
	// The second session started from the cache, without listing.
	if !strings.Contains(d.logs.String(), "cached=true") {
		t.Errorf("no session served cached tool lists:\n%s", d.logs)
	}

	// One commit, one sync, whichever sessions are open.
	g.write("cart/more.go", "package cart\n\nfunc More() {}\n")
	g.commit("more")
	eventually(t, "the commit's sync", func() bool { return slices.Contains(e.graphKeys(t), "cart::More") })
	time.Sleep(time.Second)
	syncs := 0
	for line := range strings.Lines(d.logs.String()) {
		if strings.Contains(line, "msg=sync ") && strings.Contains(line, "reason=git") {
			syncs++
		}
	}
	if syncs != 1 {
		t.Errorf("%d syncs for one commit, want 1:\n%s", syncs, d.logs)
	}
	res, err := s1.CallTool(context.Background(), &mcp.CallToolParams{Name: "codeboard_sync_status", Arguments: map[string]any{}})
	if err != nil || res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, `"up_to_date": true`) {
		t.Fatalf("sync status: %+v %v", res, err)
	}

	// Sessions leave: the shims exit, and so does the watcher.
	_ = s1.Close()
	_ = s2.Close()
	for _, r := range []<-chan error{res1, res2} {
		if err := <-r; err != nil {
			t.Errorf("shim: %v", err)
		}
	}
	eventually(t, "the sessions to end", func() bool { st := d.status(); return len(st.Sessions) == 0 && len(st.Watchers) == 0 })
	// A host disconnecting is a normal end, not an error.
	for line := range strings.Lines(d.logs.String()) {
		if strings.Contains(line, "level=ERROR") {
			t.Errorf("sessions that ended normally logged an error: %s", line)
		}
	}

	// The watch list syncs with no session open, and survives in the
	// config file, which holds the token, so 0600.
	add := d.shimConfig(g.dir, sessionEnv(e, "host-ignored"))
	if _, err := shim.Control(add, "add", false); err != nil {
		t.Fatal(err)
	}
	g.write("cart/watched.go", "package cart\n\nfunc Watched() {}\n")
	g.commit("watched")
	eventually(t, "the watched commit's sync", func() bool { return slices.Contains(e.graphKeys(t), "cart::Watched") })
	st = d.status()
	if len(st.Watch) != 1 || !st.Watch[0].Running || st.Watch[0].Scope != "acme/platform/payments" {
		t.Fatalf("watch list: %+v", st.Watch)
	}
	fi, err := os.Stat(d.paths.Config)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("config file: %v %v", fi, err)
	}
	cfg, err := client.LoadDaemonConfig(d.paths.Config)
	if err != nil || len(cfg.Watch) != 1 || cfg.Watch[0].Env["CLAUDE_CODE_SESSION_ID"] != "" {
		t.Fatalf("saved watch entry: %+v %v", cfg, err)
	}
	// Tokens stay in memory and the 0600 file: never in the log or in
	// status, which any of the user's processes can ask for.
	raw, err := shim.Control(d.shimConfig("", nil), "status", false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), e.writer) || strings.Contains(d.logs.String(), e.writer) {
		t.Fatal("the user's token reached the daemon's status or log")
	}
	if _, err := shim.Control(d.shimConfig(g.dir, nil), "remove", false); err != nil {
		t.Fatal(err)
	}
	if st := d.status(); len(st.Watch) != 0 || len(st.Watchers) != 0 {
		t.Fatalf("after remove: %+v", st)
	}

	// Stop drains and exits.
	if _, err := shim.Control(d.shimConfig("", nil), "stop", false); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-d.done:
		if err != nil {
			t.Fatal(err)
		}
		d.done <- nil // for cleanup
	case <-time.After(30 * time.Second):
		t.Fatal("stop did not stop the daemon")
	}
}

// TestClientDaemonUpgrades: a newer shim replaces an idle daemon; with a
// session attached, it runs in process and the daemon exits when its last
// session ends.
func TestClientDaemonUpgrades(t *testing.T) {
	e := newGraphEnv(t, 0)
	g := newGitRepo(t)
	g.write("cart/cart.go", "package cart\n\nfunc New() int { return 1 }\n")
	g.commit("first")

	t.Run("busy", func(t *testing.T) {
		d := startDaemon(t, nil)
		s1, res1 := d.attach(g.dir, sessionEnv(e, "old"))
		newer := d.shimConfig(g.dir, sessionEnv(e, "new"))
		newer.Build.ModTime, newer.Build.Size = 200, 2
		newer.Stdin, newer.Stdout = strings.NewReader(""), io.Discard
		var fb *shim.FallbackError
		if err := shim.Run(context.Background(), newer); !errors.As(err, &fb) {
			t.Fatalf("a newer shim with a session attached: %v, want to run in process", err)
		}
		// Draining: no new sessions, even from the old binary.
		same := d.shimConfig(g.dir, sessionEnv(e, "late"))
		same.Stdin, same.Stdout = strings.NewReader(""), io.Discard
		if err := shim.Run(context.Background(), same); !errors.As(err, &fb) || !strings.Contains(fb.Reason, "upgrade") {
			t.Fatalf("a session while draining: %v", err)
		}
		_ = s1.Close()
		if err := <-res1; err != nil {
			t.Errorf("old shim: %v", err)
		}
		select {
		case err := <-d.done:
			d.done <- err
		case <-time.After(30 * time.Second):
			t.Fatal("the daemon did not exit after its last session")
		}
	})

	t.Run("idle", func(t *testing.T) {
		d := startDaemon(t, nil)
		conn, err := net.Dial("unix", d.paths.Socket)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		b := d.build
		b.ModTime, b.Size = 200, 2
		if err := shim.WriteLine(conn, shim.Preamble{Protocol: shim.Protocol, Kind: "session", Build: b, Dir: g.dir,
			Env: sessionEnv(e, "new")}); err != nil {
			t.Fatal(err)
		}
		var reply shim.Reply
		if err := shim.ReadLine(bufio.NewReader(conn), &reply); err != nil {
			t.Fatal(err)
		}
		if reply.OK || reply.Code != shim.ReplyUpgrade || !reply.Idle {
			t.Fatalf("reply %+v", reply)
		}
		select {
		case err := <-d.done:
			d.done <- err
		case <-time.After(30 * time.Second):
			t.Fatal("an idle daemon did not exit for a newer shim")
		}
		// Its run lock is free for the new daemon.
		unlock, err := shim.TryLock(d.paths.RunLock)
		if err != nil {
			t.Fatal(err)
		}
		unlock()
	})
}

// TestClientDaemonReportsSettings: a shim whose settings are incomplete
// gets the daemon's reason and fails, as `client run` would; daemon
// defaults fill in what the shim leaves out.
func TestClientDaemonReportsSettings(t *testing.T) {
	e := newGraphEnv(t, 0)
	g := newGitRepo(t)
	g.write("cart/cart.go", "package cart\n\nfunc New() int { return 1 }\n")
	g.commit("first")
	d := startDaemon(t, map[string]string{"CODEBOARD_SERVER": e.url})

	c := d.shimConfig(g.dir, map[string]string{"CODEBOARD_SCOPE": "acme/platform/payments"})
	c.Stdin, c.Stdout = strings.NewReader(""), io.Discard
	err := shim.Run(context.Background(), c)
	var fb *shim.FallbackError
	if err == nil || errors.As(err, &fb) || !strings.Contains(err.Error(), "CODEBOARD_TOKEN") {
		t.Fatalf("a shim without a token: %v", err)
	}
	// The daemon's default server, the shim's own token and scope.
	env := sessionEnv(e, "h")
	delete(env, "CODEBOARD_SERVER")
	s, _ := d.attach(g.dir, env)
	defer func() { _ = s.Close() }()
	if len(toolNames(t, s)) == 0 {
		t.Fatal("no tools with the daemon's default server")
	}
}
