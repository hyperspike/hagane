package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hyperspike/hagane/internal/codeboard/shim"
)

// Daemon is the per-user client daemon (docs/decisions/client-daemon.md):
// it serves every shim's session on one Unix socket, with one watcher per
// worktree, shared server connections and cached tool lists, and keeps the
// watch list's worktrees in sync with no session open.
type Daemon struct {
	Paths shim.DaemonPaths
	// Linger is how long the daemon stays with no shim attached and an
	// empty watch list; 0 means forever.
	Linger time.Duration
	// Supervised means a service manager restarts the daemon: after
	// draining for an upgrade it just exits, rather than starting the new
	// binary itself.
	Supervised bool
	Build      shim.Build
	Version    string
	UserAgent  string
	Logger     *slog.Logger
	// Env is the daemon's own SessionEnv settings: defaults for shims that
	// leave them out, over the config file's.
	Env map[string]string
	// LogPath is the log file a successor started after an upgrade writes
	// to ("" for stderr).
	LogPath string
	// Command runs a command preamble's command (hags, D13), with its
	// settings over the daemon's defaults; nil refuses commands.
	Command func(ctx context.Context, call CommandCall) int
	// PeerUID overrides the peer credential check (tests).
	PeerUID func(*net.UnixConn) (int, error)

	mu        sync.Mutex
	config    DaemonConfig
	pins      map[string]func()
	sessions  map[int64]*SessionStatus
	nextID    int64
	idleSince time.Time
	draining  bool
	started   time.Time
	shared    *Shared
	stopc     chan string
	guards    *guardCache
}

// SessionStatus describes one shim's session.
type SessionStatus struct {
	ID          int64     `json:"id"`
	HostSession string    `json:"host_session,omitempty"`
	Worktree    string    `json:"worktree,omitempty"`
	Mode        string    `json:"mode"`
	Since       time.Time `json:"since"`
}

// DaemonStatus is the answer to the status operation.
type DaemonStatus struct {
	PID        int             `json:"pid"`
	Build      shim.Build      `json:"build"`
	Started    time.Time       `json:"started"`
	Linger     string          `json:"linger"`
	Supervised bool            `json:"supervised"`
	Draining   bool            `json:"draining"`
	Sessions   []SessionStatus `json:"sessions"`
	Watchers   []WatcherStatus `json:"watchers"`
	Watch      []WatchStatus   `json:"watch"`
	ToolLists  int             `json:"cached_tool_lists"`
}

// WatchStatus is one watch list entry, without its credentials.
type WatchStatus struct {
	Dir       string   `json:"dir"`
	URL       string   `json:"url,omitempty"`
	Repo      string   `json:"repo,omitempty"`
	Running   bool     `json:"running"`
	LastIndex *Outcome `json:"last_index,omitempty"`
}

// ErrDaemonRunning means another daemon holds this user's run lock.
var ErrDaemonRunning = errors.New("a client daemon is already running for this user")

func (d *Daemon) logger() *slog.Logger {
	if d.Logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return d.Logger
}

// Run serves until ctx ends, the daemon idles out, drains for an upgrade
// or is told to stop.
func (d *Daemon) Run(ctx context.Context) error {
	logger := d.logger()
	if err := shim.EnsurePrivateDir(d.Paths.Dir); err != nil {
		return err
	}
	unlock, err := shim.TryLock(d.Paths.RunLock)
	if errors.Is(err, shim.ErrLocked) {
		return ErrDaemonRunning
	}
	if err != nil {
		return err
	}
	cfg, err := LoadDaemonConfig(d.Paths.Config)
	if err != nil {
		unlock()
		return err
	}
	d.config, d.pins, d.sessions, d.guards = cfg, map[string]func(){}, map[int64]*SessionStatus{}, newGuardCache()
	// This process renews a device token kept in the file (tokens.go).
	KeepTokens(d.Paths.Config, d.UserAgent)
	d.started, d.idleSince, d.stopc = time.Now(), time.Now(), make(chan string, 1)

	// The run lock is ours, so a socket left behind is stale.
	_ = os.Remove(d.Paths.Socket)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: d.Paths.Socket, Net: "unix"})
	if err != nil {
		unlock()
		return err
	}
	if err := os.Chmod(d.Paths.Socket, 0o600); err != nil {
		_ = ln.Close()
		unlock()
		return err
	}
	_ = os.WriteFile(d.Paths.PID, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)

	sctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	d.shared = NewShared(sctx, logger)
	d.mu.Lock()
	for _, w := range d.config.Watch {
		d.pinLocked(w)
	}
	d.mu.Unlock()
	logger.Info("client daemon started", "pid", os.Getpid(), "socket", d.Paths.Socket, "version", d.Version,
		"linger", d.Linger.String(), "watch", len(d.config.Watch), "supervised", d.Supervised)

	// conns.Add happens in the accept loop, so shutting down waits for that
	// loop to end (accepting) before conns.Wait: a WaitGroup's Add must not
	// race its Wait.
	var conns sync.WaitGroup
	accepting := make(chan struct{})
	go func() {
		defer close(accepting)
		for {
			c, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			conns.Add(1)
			go func() { defer conns.Done(); d.serve(sctx, c) }()
		}
	}()

	tick := time.Second
	if d.Linger > 0 {
		tick = min(max(d.Linger/10, time.Second), 30*time.Second)
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	var reason string
	for reason == "" {
		select {
		case <-ctx.Done():
			reason = "signal"
		case reason = <-d.stopc:
		case <-t.C:
			if d.idle() {
				reason = "idle"
			}
		}
	}

	logger.Info("client daemon stopping", "reason", reason)
	_ = ln.Close() // removes the socket: new shims start another daemon or run in process
	<-accepting
	d.shared.Watchers.Drain(2 * time.Minute)
	cancel() // ends the sessions: their shims see the connection close and exit
	done := make(chan struct{})
	go func() { conns.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		logger.Warn("sessions did not end in time")
	}
	_ = os.Remove(d.Paths.PID)
	d.mu.Lock()
	watching := len(d.config.Watch) > 0
	d.mu.Unlock()
	unlock()
	// After an upgrade drain, the watch list needs a daemon even if no
	// shim comes along to start the new one.
	if reason == "upgrade" && watching && !d.Supervised {
		if err := d.startSuccessor(); err != nil {
			logger.Error("start the upgraded daemon", "err", err)
		}
	}
	logger.Info("client daemon stopped", "reason", reason)
	return nil
}

func (d *Daemon) stop(reason string) {
	select {
	case d.stopc <- reason:
	default:
	}
}

func (d *Daemon) idle() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.Linger > 0 && len(d.sessions) == 0 && len(d.config.Watch) == 0 && time.Since(d.idleSince) >= d.Linger
}

// defaults are the settings for shims that leave them out: the daemon's
// environment, then its config file.
func (d *Daemon) defaults() map[string]string {
	out := map[string]string{}
	for k, v := range d.config.Env {
		if slices.Contains(defaultable, k) {
			out[k] = v
		}
	}
	for k, v := range d.Env {
		if slices.Contains(defaultable, k) {
			out[k] = v
		}
	}
	return out
}

func (d *Daemon) serve(ctx context.Context, c *net.UnixConn) {
	defer func() { _ = c.Close() }()
	logger := d.logger()
	peer := d.PeerUID
	if peer == nil {
		peer = peerUID
	}
	// Only this user's processes may use the daemon: they could read its
	// state files anyway (client-identity.md), others could not.
	if uid, err := peer(c); err != nil || uid != os.Getuid() {
		logger.Warn("refused a connection from another user", "uid", uid, "err", err)
		return
	}
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReaderSize(c, 64<<10)
	reply := shim.Reply{Protocol: shim.Protocol, Build: d.Build, PID: os.Getpid()}
	var p shim.Preamble
	if err := shim.ReadLine(br, &p); err != nil {
		reply.Code, reply.Error = shim.ReplyInvalid, "a preamble line is required: "+err.Error()
		_ = shim.WriteLine(c, reply)
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	if p.Protocol != shim.Protocol {
		reply.Code, reply.Error = shim.ReplyProtocol, fmt.Sprintf("this daemon speaks protocol %d, not %d", shim.Protocol, p.Protocol)
		_ = shim.WriteLine(c, reply)
		return
	}
	switch p.Kind {
	case "session":
		d.session(ctx, c, br, p, reply)
	case "control":
		d.control(c, p, reply)
	case shim.KindHook:
		d.hook(c, p, reply)
	case shim.KindCommand:
		d.command(ctx, c, p, reply)
	default:
		reply.Code, reply.Error = shim.ReplyInvalid, fmt.Sprintf("unknown kind %q", p.Kind)
		_ = shim.WriteLine(c, reply)
	}
}

// connReader and connWriter give the MCP transport one connection as its
// reader and writer. The transport closes both when the session ends, so
// only the reader closes the connection: a second close would fail with
// "use of closed network connection" and turn a host's normal disconnect
// into a session error.
type connReader struct {
	io.Reader
	io.Closer
}

type connWriter struct{ io.Writer }

func (connWriter) Close() error { return nil }

func (d *Daemon) session(ctx context.Context, c *net.UnixConn, br *bufio.Reader, p shim.Preamble, reply shim.Reply) {
	logger := d.logger()
	if p.Mode == "" {
		p.Mode = ModeRun
	}
	if (p.Mode != ModeRun && p.Mode != ModeMCP) || !filepath.IsAbs(p.Dir) {
		reply.Code, reply.Error = shim.ReplyInvalid, "a session needs an absolute dir and mode run or mcp"
		_ = shim.WriteLine(c, reply)
		return
	}
	d.mu.Lock()
	if d.draining {
		d.mu.Unlock()
		reply.Code, reply.Error = shim.ReplyDraining, "the daemon is exiting for an upgrade"
		_ = shim.WriteLine(c, reply)
		return
	}
	if p.Build.NewerThan(d.Build) {
		// Replace the daemon only when that cuts no session off; otherwise
		// it exits when its last shim leaves.
		idle := len(d.sessions) == 0
		d.draining = true
		d.mu.Unlock()
		reply.Code, reply.Idle = shim.ReplyUpgrade, idle
		reply.Error = "this client is newer than the daemon"
		_ = shim.WriteLine(c, reply)
		logger.Info("a newer client connected; draining", "idle", idle, "client_build", p.Build)
		if idle {
			d.stop("upgrade")
		}
		return
	}
	d.nextID++
	info := &SessionStatus{ID: d.nextID, HostSession: p.Env["CLAUDE_CODE_SESSION_ID"], Mode: p.Mode, Since: time.Now()}
	d.sessions[info.ID] = info
	d.mu.Unlock()
	defer d.endSession(info.ID)

	slogger := logger.With("session", info.ID)
	if info.HostSession != "" {
		slogger = slogger.With("host_session", info.HostSession)
	}
	cfg := SessionConfig{Dir: p.Dir, Getenv: LayerEnv(FilterEnv(p.Env), d.defaults()), Mode: p.Mode, Shared: d.shared,
		UserAgent: d.UserAgent, Version: d.Version}
	_, repo, err := ResolveSettings(cfg)
	if err != nil {
		reply.Code, reply.Error = shim.ReplySettings, err.Error()
		_ = shim.WriteLine(c, reply)
		return
	}
	d.mu.Lock()
	info.Worktree = repo.Root
	d.mu.Unlock()
	slogger = slogger.With("worktree", repo.Root)
	reply.OK = true
	if err := shim.WriteLine(c, reply); err != nil {
		return
	}
	cfg.Logger = slogger
	cfg.Transport = &mcp.IOTransport{Reader: connReader{br, c}, Writer: connWriter{c}}
	slogger.Info("session started", "mode", p.Mode)
	if err := RunSession(ctx, cfg); err != nil && ctx.Err() == nil {
		slogger.Error("session ended", "err", err)
		return
	}
	slogger.Info("session ended")
}

func (d *Daemon) endSession(id int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.sessions, id)
	if len(d.sessions) == 0 {
		d.idleSince = time.Now()
		if d.draining {
			d.stop("upgrade")
		}
	}
}

func (d *Daemon) control(c *net.UnixConn, p shim.Preamble, reply shim.Reply) {
	result, code, err := d.op(p)
	if err != nil {
		reply.Code, reply.Error = code, err.Error()
	} else {
		reply.OK = true
		reply.Result, _ = json.Marshal(result)
	}
	_ = shim.WriteLine(c, reply)
	if err == nil && p.Op == "stop" {
		d.stop("stop")
	}
}

// hook answers one agent-host hook call (docs/decisions/hook-guard-daemon.md).
// It neither compares builds nor counts as a session, so a hook never
// drains the daemon or keeps it from idling out. A panic is answered as an
// error, so the hook runs in process and the daemon's sessions go on.
func (d *Daemon) hook(c *net.UnixConn, p shim.Preamble, reply shim.Reply) {
	defer func() {
		if r := recover(); r != nil {
			d.logger().Error("hook panicked", "op", p.Op, "panic", r)
			reply.OK, reply.Code, reply.Error = false, "", fmt.Sprint("hook failed: ", r)
			_ = shim.WriteLine(c, reply)
		}
	}()
	if p.Op != shim.HookOpGuard {
		reply.Code, reply.Error = shim.ReplyInvalid, fmt.Sprintf("unknown hook %q", p.Op)
		_ = shim.WriteLine(c, reply)
		return
	}
	d.mu.Lock()
	if d.guards == nil {
		d.guards = newGuardCache()
	}
	guards := d.guards
	d.mu.Unlock()
	in := ReadGuardInput(bytes.NewReader(p.Hook))
	reply.OK = true
	reply.Result, _ = json.Marshal(shim.HookResult{Output: guards.Decide(in, p.Strict)})
	_ = shim.WriteLine(c, reply)
}

// CommandCall is one command for Daemon.Command to run.
type CommandCall struct {
	// Dir is the shim's working directory, Args its command line.
	Dir  string
	Args []string
	// Getenv is the shim's settings over the daemon's defaults.
	Getenv Getenv
	Stdin  []byte
	Stdout io.Writer
	Stderr io.Writer
	// SetDefaults changes the daemon's defaults (its config file's env):
	// a value of "" removes the variable.
	SetDefaults func(map[string]string) error
}

// command runs one command, streaming its output as frames. Like a
// session, a newer shim drains the daemon, and the command runs in that
// shim's process instead.
func (d *Daemon) command(ctx context.Context, c *net.UnixConn, p shim.Preamble, reply shim.Reply) {
	if d.Command == nil || !filepath.IsAbs(p.Dir) || len(p.Args) == 0 {
		reply.Code, reply.Error = shim.ReplyInvalid, "this daemon runs no such command"
		_ = shim.WriteLine(c, reply)
		return
	}
	d.mu.Lock()
	switch {
	case d.draining:
		d.mu.Unlock()
		reply.Code, reply.Error = shim.ReplyDraining, "the daemon is exiting for an upgrade"
		_ = shim.WriteLine(c, reply)
		return
	case p.Build.NewerThan(d.Build):
		idle := len(d.sessions) == 0
		d.draining = true
		d.mu.Unlock()
		reply.Code, reply.Idle, reply.Error = shim.ReplyUpgrade, idle, "this client is newer than the daemon"
		_ = shim.WriteLine(c, reply)
		if idle {
			d.stop("upgrade")
		}
		return
	}
	d.mu.Unlock()
	reply.OK = true
	if err := shim.WriteLine(c, reply); err != nil {
		return
	}
	var wmu sync.Mutex
	write := func(f shim.Frame) error {
		wmu.Lock()
		defer wmu.Unlock()
		return shim.WriteLine(c, f)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { // the shim going away (^C) cancels the command
		_, _ = io.Copy(io.Discard, c)
		cancel()
	}()
	code := 1
	func() {
		defer func() {
			if r := recover(); r != nil {
				d.logger().Error("command panicked", "args", p.Args[:1], "panic", r)
				_ = write(shim.Frame{Err: fmt.Sprintln("hagsd: the command failed:", r)})
			}
		}()
		code = d.Command(ctx, CommandCall{Dir: p.Dir, Args: p.Args, Getenv: LayerEnv(FilterEnv(p.Env), d.defaults()), Stdin: p.Stdin,
			Stdout: shim.FrameWriter{W: write}, Stderr: shim.FrameWriter{W: write, Stderr: true}, SetDefaults: d.setDefaults})
	}()
	_ = write(shim.Frame{Exit: &code})
	d.mu.Lock()
	if len(d.sessions) == 0 {
		d.idleSince = time.Now()
	}
	d.mu.Unlock()
}

// setDefaults changes the config file's defaults, and saves it.
func (d *Daemon) setDefaults(env map[string]string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.updateConfig(func(cfg *DaemonConfig) error {
		next := maps.Clone(cfg.Env)
		if next == nil {
			next = map[string]string{}
		}
		for k, v := range env {
			if !slices.Contains(defaultable, k) {
				return fmt.Errorf("%s isn't a setting the daemon keeps", k)
			}
			if v == "" {
				delete(next, k)
			} else {
				next[k] = v
			}
		}
		cfg.Env = next
		return nil
	})
}

// updateConfig changes the config file with f, and d.config to match. It
// starts from the file, not d.config: another process may have renewed
// the kept token since (tokens.go), and the file's lock keeps them in
// turn. d.mu is held.
var errNotWatched = errors.New("not on the watch list")

func (d *Daemon) updateConfig(f func(*DaemonConfig) error) error {
	unlock, err := shim.LockWait(d.Paths.Config+".lock", 30*time.Second)
	if err != nil {
		return err
	}
	defer unlock()
	cfg, err := LoadDaemonConfig(d.Paths.Config)
	if err != nil {
		return err
	}
	if err := f(&cfg); err != nil {
		return err
	}
	if err := SaveDaemonConfig(d.Paths.Config, cfg); err != nil {
		return err
	}
	d.config = cfg
	return nil
}

func (d *Daemon) op(p shim.Preamble) (any, string, error) {
	switch p.Op {
	case "status":
		return d.status(), "", nil
	case "list":
		return d.status().Watch, "", nil
	case "stop":
		return map[string]string{"stopping": "true"}, "", nil
	case "add":
		return d.add(p)
	case "remove":
		return d.remove(p)
	}
	return nil, shim.ReplyInvalid, fmt.Errorf("unknown operation %q", p.Op)
}

func (d *Daemon) status() DaemonStatus {
	st := DaemonStatus{PID: os.Getpid(), Build: d.Build, Started: d.started, Linger: d.Linger.String(), Supervised: d.Supervised,
		Watchers: d.shared.Watchers.Status(), ToolLists: d.shared.Tools.Len()}
	d.mu.Lock()
	defer d.mu.Unlock()
	st.Draining = d.draining
	st.Sessions = []SessionStatus{}
	for _, s := range d.sessions {
		st.Sessions = append(st.Sessions, *s)
	}
	slices.SortFunc(st.Sessions, func(a, b SessionStatus) int { return int(a.ID - b.ID) })
	running := map[string]WatcherStatus{}
	for _, w := range st.Watchers {
		if w.Pinned {
			running[w.Worktree] = w
		}
	}
	st.Watch = []WatchStatus{}
	for _, e := range d.config.Watch {
		env := LayerEnv(e.Env, d.defaults())
		ws := WatchStatus{Dir: e.Dir, URL: env("HAGANE_URL"), Repo: e.Env["HAGANE_REPO"]}
		if w, ok := running[e.Dir]; ok {
			last := w.LastIndex
			ws.Running, ws.LastIndex, ws.Repo = true, &last, w.Repo
		}
		st.Watch = append(st.Watch, ws)
	}
	return st
}

func (d *Daemon) add(p shim.Preamble) (any, string, error) {
	if !filepath.IsAbs(p.Dir) {
		return nil, shim.ReplyInvalid, errors.New("add needs an absolute directory")
	}
	env := watchVars(FilterEnv(p.Env))
	_, repo, err := ResolveSettings(SessionConfig{Dir: p.Dir, Getenv: LayerEnv(env, d.defaults())})
	if err != nil {
		return nil, shim.ReplySettings, err
	}
	entry := WatchEntry{Dir: repo.Root, Env: env}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.updateConfig(func(cfg *DaemonConfig) error {
		cfg.Watch = slices.DeleteFunc(slices.Clone(cfg.Watch), func(w WatchEntry) bool { return w.Dir == entry.Dir })
		cfg.Watch = append(cfg.Watch, entry)
		return nil
	}); err != nil {
		return nil, "", err
	}
	if release, ok := d.pins[entry.Dir]; ok {
		release()
		delete(d.pins, entry.Dir)
	}
	d.pinLocked(entry)
	return map[string]string{"dir": entry.Dir}, "", nil
}

func (d *Daemon) remove(p shim.Preamble) (any, string, error) {
	if !filepath.IsAbs(p.Dir) {
		return nil, shim.ReplyInvalid, errors.New("remove needs an absolute directory")
	}
	dir := filepath.Clean(p.Dir)
	if repo, err := OpenRepo(dir); err == nil {
		dir = repo.Root
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	missing := false
	if err := d.updateConfig(func(cfg *DaemonConfig) error {
		n := len(cfg.Watch)
		cfg.Watch = slices.DeleteFunc(slices.Clone(cfg.Watch), func(w WatchEntry) bool { return w.Dir == dir })
		if missing = len(cfg.Watch) == n; missing {
			return errNotWatched
		}
		return nil
	}); missing {
		return nil, shim.ReplyInvalid, fmt.Errorf("%s is not on the watch list", dir)
	} else if err != nil {
		return nil, "", err
	}
	if release, ok := d.pins[dir]; ok {
		release()
		delete(d.pins, dir)
	}
	return map[string]string{"dir": dir}, "", nil
}

// pinLocked starts holding the watcher for a watch list entry.
func (d *Daemon) pinLocked(w WatchEntry) {
	logger := d.logger().With("worktree", w.Dir, "watch", true)
	getenv := LayerEnv(w.Env, d.defaults())
	st, repo, err := ResolveSettings(SessionConfig{Dir: w.Dir, Getenv: getenv})
	if err != nil {
		logger.Error("cannot watch", "err", err)
		return
	}
	_, release, err := d.shared.Watch(repo, st, getenv, true, logger)
	if err != nil {
		logger.Error("cannot watch", "err", err)
		return
	}
	d.pins[w.Dir] = release
}

func (d *Daemon) startSuccessor() error {
	args := []string{"client", "daemon", "--config", d.Paths.Config, "--linger", d.Linger.String()}
	if d.LogPath != "" {
		args = append(args, "--log", d.LogPath)
	}
	return shim.StartDaemonProcess(d.Build.Exe, args, os.Environ(), d.LogPath)
}
