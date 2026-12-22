package shim

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Config configures one shim (`codeboard-shim`, `codeboard client shim`).
type Config struct {
	Paths DaemonPaths
	Build Build
	// Dir is the session's working directory (absolute); Mode "run"
	// (default) or "mcp".
	Dir, Mode string
	// Env is the SessionEnv settings to send, flags applied.
	Env    map[string]string
	Stdin  io.Reader
	Stdout io.Writer
	Logger *slog.Logger
	// Exe and DaemonArgs start a daemon when none is running (Exe
	// defaults to this binary). Build should be Exe's: what the shim
	// would start is what it compares the running daemon with.
	Exe        string
	DaemonArgs []string
	// StartTimeout bounds waiting for a started daemon's socket (default
	// 5 s); DrainTimeout bounds waiting for an old daemon to exit for an
	// upgrade (default 3 min: its last sync may still be finishing).
	StartTimeout, DrainTimeout time.Duration
}

// FallbackError means the shim could not use a daemon and the session
// should run in process, as `client run` does. Reason says why, for the
// log.
type FallbackError struct{ Reason string }

func (e *FallbackError) Error() string { return "running in process: " + e.Reason }

// Run connects the session to this user's daemon, starting one if
// none is running, and relays MCP between stdio and the daemon until
// either side closes. It returns a *FallbackError when the session should
// run in process instead, and other errors (bad settings) as they are.
func Run(ctx context.Context, c Config) error {
	logger := c.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	if c.StartTimeout <= 0 {
		c.StartTimeout = 5 * time.Second
	}
	if c.DrainTimeout <= 0 {
		c.DrainTimeout = 3 * time.Minute
	}
	p := Preamble{Protocol: Protocol, Kind: "session", Build: c.Build, Dir: c.Dir, Mode: c.Mode, Env: c.Env}
	for attempt := 0; ; attempt++ {
		conn, err := Dial(c, true)
		if err != nil {
			return &FallbackError{"no daemon: " + err.Error()}
		}
		br := bufio.NewReader(conn)
		reply, err := exchange(conn, br, p)
		if err != nil {
			_ = conn.Close()
			return &FallbackError{"daemon did not answer: " + err.Error()}
		}
		switch {
		case reply.OK:
			logger.Debug("attached to the client daemon", "pid", reply.PID)
			return relay(ctx, conn, br, c.Stdin, c.Stdout)
		case reply.Code == ReplyUpgrade && reply.Idle && attempt == 0:
			// The daemon is exiting; once it has, the next dial starts
			// this binary.
			_ = conn.Close()
			logger.Info("replacing the client daemon with this newer binary", "old_pid", reply.PID)
			if err := waitDaemonExit(c.Paths, reply.PID, c.DrainTimeout); err != nil {
				return &FallbackError{err.Error()}
			}
			continue
		case reply.Code == ReplySettings || reply.Code == ReplyInvalid:
			_ = conn.Close()
			return errors.New(reply.Error)
		default:
			_ = conn.Close()
			return &FallbackError{fmt.Sprintf("daemon (pid %d) refused the session: %s", reply.PID, reply.Error)}
		}
	}
}

// exchange sends a preamble and reads the reply.
func exchange(conn net.Conn, br *bufio.Reader, p Preamble) (Reply, error) {
	var reply Reply
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	if err := WriteLine(conn, p); err != nil {
		return reply, err
	}
	if err := ReadLine(br, &reply); err != nil {
		return reply, err
	}
	_ = conn.SetDeadline(time.Time{})
	return reply, nil
}

// relay copies stdin to the daemon and the daemon to stdout. It ends when
// the daemon closes the connection (after stdin's end, which is passed on,
// or when the daemon stops).
func relay(ctx context.Context, conn *net.UnixConn, br *bufio.Reader, stdin io.Reader, stdout io.Writer) error {
	defer func() { _ = conn.Close() }()
	go func() {
		_, _ = io.Copy(conn, stdin)
		_ = conn.CloseWrite()
	}()
	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(stdout, br)
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return nil
	}
}

// Dial connects to the daemon. With start, when none answers, it
// starts one (serialized with other shims by the start lock) and waits for
// its socket.
func Dial(c Config, start bool) (*net.UnixConn, error) {
	if err := EnsurePrivateDir(c.Paths.Dir); err != nil {
		return nil, err
	}
	if conn, err := dialSocket(c.Paths.Socket); err == nil || !start {
		return conn, err
	}
	timeout := c.StartTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	unlock, err := LockWait(c.Paths.StartLock, timeout+time.Second)
	if err != nil {
		return nil, err
	}
	defer unlock()
	// Another shim may have started one while we waited for the lock.
	if conn, err := dialSocket(c.Paths.Socket); err == nil {
		return conn, nil
	}
	exe := c.Exe
	if exe == "" {
		var err error
		if exe, err = os.Executable(); err != nil {
			return nil, err
		}
	}
	if err := StartDaemonProcess(exe, c.DaemonArgs, daemonEnv(), c.Paths.Log); err != nil {
		return nil, fmt.Errorf("start the client daemon: %w", err)
	}
	deadline := time.Now().Add(timeout)
	for {
		conn, err := dialSocket(c.Paths.Socket)
		if err == nil {
			return conn, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("the client daemon did not start within %s (see %s)", timeout, c.Paths.Log)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func dialSocket(path string) (*net.UnixConn, error) {
	return net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
}

// daemonEnv is the environment a shim starts the daemon with: its own,
// without the session settings. A daemon's defaults come from its config
// file or a service unit, never from whichever session happened to start
// it, which would hand that session's scope or token to others.
func daemonEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if !slices.Contains(SessionEnv, k) {
			env = append(env, kv)
		}
	}
	return env
}

// waitDaemonExit waits until the daemon with process id pid has exited:
// until no daemon holds the run lock, or pid is gone. A daemon with a
// watch list starts its successor as soon as it lets go of the lock, and
// the successor holds it from then on, so the lock alone can stay taken
// after the old daemon is gone; the next dial attaches to the successor.
func waitDaemonExit(paths DaemonPaths, pid int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		unlock, err := TryLock(paths.RunLock)
		switch {
		case err == nil:
			unlock()
			return nil
		case !errors.Is(err, ErrLocked):
			return fmt.Errorf("the old client daemon did not exit: %w", err)
		case pid > 0 && errors.Is(syscall.Kill(pid, 0), syscall.ESRCH):
			return nil
		case time.Now().After(deadline):
			return fmt.Errorf("the old client daemon (pid %d) did not exit within %s", pid, timeout)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Control runs one control operation on the daemon, starting one
// first if start is set.
func Control(c Config, op string, start bool) (json.RawMessage, error) {
	conn, err := Dial(c, start)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	reply, err := exchange(conn, bufio.NewReader(conn),
		Preamble{Protocol: Protocol, Kind: "control", Build: c.Build, Op: op, Dir: c.Dir, Env: c.Env})
	if err != nil {
		return nil, err
	}
	if !reply.OK {
		return nil, fmt.Errorf("%s: %s", reply.Code, reply.Error)
	}
	return reply.Result, nil
}

// SessionEnv is every variable a session's behavior depends on, which a
// shim passes to the daemon in its preamble. Anything else in the shim's
// environment stays in the shim.
var SessionEnv = []string{
	"CODEBOARD_SERVER", "CODEBOARD_SCOPE", "CODEBOARD_REPO", "CODEBOARD_TOKEN", "CODEBOARD_CA_FILE",
	"CODEBOARD_AGENT_NAME", "CODEBOARD_AGENT_TOKEN", "CODEBOARD_AGENT_EPHEMERAL",
	"CODEBOARD_CLIENT_SOURCE", "CODEBOARD_CLIENT_REPORT", "CODEBOARD_CLIENT_DECISIONS", "CODEBOARD_CLIENT_LOCAL_GRAPH",
	"CLAUDE_CODE_SESSION_ID", "GH_TOKEN", "GITHUB_TOKEN", "GITHUB_API_URL",
}

// CaptureEnv is the SessionEnv variables set in this process's environment.
func CaptureEnv() map[string]string {
	env := map[string]string{}
	for _, k := range SessionEnv {
		if v, ok := os.LookupEnv(k); ok {
			env[k] = v
		}
	}
	return env
}
