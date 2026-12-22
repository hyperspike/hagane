// Package shim is the client side of the per-user client daemon
// (docs/decisions/client-daemon.md): its files, the shim–daemon protocol,
// and a shim that connects a coding session to the daemon, starting it
// when needed. It depends on the standard library only, so the
// codeboard-shim binary stays small.
package shim

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"
)

// DaemonPaths are the per-user client daemon's files.
type DaemonPaths struct {
	// Dir holds the socket, the locks and the pid file: a 0700 directory
	// only this user can enter.
	Dir string
	// Socket is the Unix socket shims connect to (0600).
	Socket string
	// StartLock serializes shims starting a daemon; RunLock is held by the
	// running daemon for its lifetime.
	StartLock, RunLock string
	PID                string
	// Log is where a daemon started by a shim writes (rotated at 10 MiB).
	Log string
	// Config is the defaults and watch list (client.json, 0600).
	Config string
}

// maxSocketPath is macOS's limit on a socket path (sun_path), the smaller
// of the two platforms'.
const maxSocketPath = 103

// DefaultDaemonPaths are the daemon's files for this user:
// $XDG_RUNTIME_DIR/codeboard (Linux), the user cache directory (macOS), or
// a codeboard-UID directory in the temporary directory when those are
// missing or too long for a socket path.
func DefaultDaemonPaths() (DaemonPaths, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return DaemonPaths{}, err
	}
	conf, err := os.UserConfigDir()
	if err != nil {
		return DaemonPaths{}, err
	}
	dir := ""
	if rt := os.Getenv("XDG_RUNTIME_DIR"); rt != "" && filepath.IsAbs(rt) {
		dir = filepath.Join(rt, "codeboard")
	} else if runtime.GOOS == "darwin" {
		dir = filepath.Join(cache, "codeboard", "run")
	}
	if dir == "" || len(filepath.Join(dir, "daemon.sock")) > maxSocketPath {
		dir = filepath.Join(os.TempDir(), "codeboard-"+strconv.Itoa(os.Getuid()))
	}
	return DaemonPathsIn(dir, filepath.Join(cache, "codeboard", "daemon.log"), filepath.Join(conf, "codeboard", "client.json")), nil
}

// DaemonPathsIn is the daemon's files in dir, with its log and config file.
func DaemonPathsIn(dir, log, config string) DaemonPaths {
	return DaemonPaths{Dir: dir, Socket: filepath.Join(dir, "daemon.sock"), StartLock: filepath.Join(dir, "start.lock"),
		RunLock: filepath.Join(dir, "daemon.lock"), PID: filepath.Join(dir, "daemon.pid"), Log: log, Config: config}
}

// EnsurePrivateDir creates dir (0700) or checks that an existing one is a
// real directory owned by this user, tightening its mode. Another user's
// directory, or a symlink, is an error: the socket must not be somewhere
// another user controls.
func EnsurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	switch {
	case !fi.IsDir():
		return fmt.Errorf("%s is not a directory", dir)
	case !ok || int(st.Uid) != os.Getuid():
		return fmt.Errorf("%s is not owned by this user", dir)
	}
	if fi.Mode().Perm() != 0o700 {
		return os.Chmod(dir, 0o700) //nolint:gosec // G302: a directory: owner-only, with the search bit it needs
	}
	return nil
}

// Protocol is the shim–daemon protocol version. A daemon refuses
// other versions, and the shim then runs in process.
const Protocol = 1

// MaxPreamble bounds a preamble or reply line.
const MaxPreamble = 1 << 20

// Build identifies the binary a shim or daemon runs, so a shim can tell
// that the daemon runs an older one. Development builds share a version,
// so the executable's size and modification time count too.
type Build struct {
	Version string `json:"version"`
	Exe     string `json:"exe,omitempty"`
	Size    int64  `json:"size,omitempty"`
	ModTime int64  `json:"mod_time,omitempty"` // Unix nanoseconds
}

// CurrentBuild is this process's build, read from its executable.
func CurrentBuild(version string) Build {
	exe, err := os.Executable()
	if err != nil {
		return Build{Version: version}
	}
	return BuildOf(exe, version)
}

// BuildOf is the build of the binary at exe.
func BuildOf(exe, version string) Build {
	b := Build{Version: version}
	if fi, err := os.Stat(exe); err == nil {
		b.Exe, b.Size, b.ModTime = exe, fi.Size(), fi.ModTime().UnixNano()
	}
	return b
}

// NewerThan reports whether b is a more recently built binary than o.
func (b Build) NewerThan(o Build) bool {
	return b.ModTime > o.ModTime && (b.Exe != o.Exe || b.Size != o.Size || b.ModTime != o.ModTime)
}

// Preamble is the first line a shim sends. A session preamble is followed
// by MCP; a control or hook preamble by nothing.
type Preamble struct {
	Protocol int    `json:"protocol"`
	Kind     string `json:"kind"` // "session", "control" or "hook"
	Build    Build  `json:"build"`
	// Dir is the session's working directory, or the directory a control
	// operation names (add, remove).
	Dir string `json:"dir,omitempty"`
	// Mode is "run" (default) or "mcp".
	Mode string `json:"mode,omitempty"`
	// Env is the shim's SessionEnv variables, flags applied. It may carry
	// tokens: it stays on this user's socket and in the daemon's memory.
	Env map[string]string `json:"env,omitempty"`
	// Op is a control operation (status, list, add, remove or stop) or,
	// for a hook, the hook (guard).
	Op string `json:"op,omitempty"`
	// Hook is the agent host's hook payload, for a hook preamble
	// (docs/decisions/hook-guard-daemon.md); Strict is hook-guard's
	// --strict.
	Hook   json.RawMessage `json:"hook,omitempty"`
	Strict bool            `json:"strict,omitempty"`
}

// Reply codes.
const (
	ReplyProtocol = "protocol" // unsupported protocol version
	ReplyUpgrade  = "upgrade"  // the shim's binary is newer
	ReplyDraining = "draining" // the daemon is exiting for an upgrade
	ReplySettings = "settings" // the session's settings are incomplete or wrong
	ReplyInvalid  = "invalid"  // a malformed preamble
)

// Reply is the daemon's one-line answer to a preamble.
type Reply struct {
	OK       bool   `json:"ok"`
	Code     string `json:"code,omitempty"`
	Error    string `json:"error,omitempty"`
	Protocol int    `json:"protocol"`
	Build    Build  `json:"build"`
	PID      int    `json:"pid"`
	// Idle, with ReplyUpgrade, says no other shim is attached, so the
	// daemon is exiting and the shim should start the new one.
	Idle   bool            `json:"idle,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
}

// WriteLine sends v as one JSON line.
func WriteLine(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

// ReadLine reads one JSON line of at most MaxPreamble bytes into v.
func ReadLine(r *bufio.Reader, v any) error {
	var line []byte
	for {
		chunk, err := r.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > MaxPreamble {
			return errors.New("line too long")
		}
		if err == nil {
			break
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return err
		}
	}
	return json.Unmarshal(line, v)
}

// StartDaemonProcess starts exe with args as a detached daemon (its own
// session, no terminal), its output appended to logPath (rotated at
// 10 MiB; "" discards it). It does not wait for it.
func StartDaemonProcess(exe string, args, env []string, logPath string) error {
	cmd := exec.Command(exe, args...) //nolint:gosec // G204: the user's own codeboard binary
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	devnull, err := os.Open(os.DevNull)
	if err != nil {
		return err
	}
	defer func() { _ = devnull.Close() }()
	cmd.Stdin = devnull
	out := devnull
	if logPath != "" {
		f, err := OpenDaemonLog(logPath)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		out = f
	}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }() // reap it if it exits while we run
	return nil
}

// maxDaemonLog is the size at which the log is rotated, at the next start.
const maxDaemonLog = 10 << 20

// OpenDaemonLog opens path for appending (0600), first moving a log over
// 10 MiB aside to path.1.
func OpenDaemonLog(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if fi, err := os.Stat(path); err == nil && fi.Size() > maxDaemonLog {
		_ = os.Rename(path, path+".1")
	}
	return os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600) //nolint:gosec // G304: the user's own log path
}

// TryLock takes path's lock without waiting, or fails with
// ErrLocked.
func TryLock(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) //nolint:gosec // G304: a lock in the user's private daemon directory
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrLocked
		}
		return nil, err
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
}

// LockWait takes path's lock, waiting up to timeout.
func LockWait(path string, timeout time.Duration) (func(), error) {
	deadline := time.Now().Add(timeout)
	for {
		unlock, err := TryLock(path)
		if !errors.Is(err, ErrLocked) || time.Now().After(deadline) {
			if errors.Is(err, ErrLocked) {
				return nil, fmt.Errorf("%s is still locked after %s", path, timeout)
			}
			return unlock, err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// ErrLocked means another process holds the lock: for the run lock, a
// daemon is running.
var ErrLocked = errors.New("locked by another process")
