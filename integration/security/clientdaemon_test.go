package security

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"vouchersecurity.com/codeboard/internal/client"
	"vouchersecurity.com/codeboard/internal/shim"
)

// The client daemon's socket is this user's only (docs/decisions/client-daemon.md,
// "Security"): a 0700 directory, a 0600 socket, and a peer uid check on
// every connection. Its preamble is bounded and its sessions read only the
// session settings a shim sends.

type lockedLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func runDaemon(t *testing.T, peer func(*net.UnixConn) (int, error)) (shim.DaemonPaths, *lockedLog) {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	dir, err := os.MkdirTemp("", "cbs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	paths := shim.DaemonPathsIn(filepath.Join(dir, "run"), filepath.Join(dir, "d.log"), filepath.Join(dir, "client.json"))
	logs := &lockedLog{}
	d := &client.Daemon{Paths: paths, Build: shim.Build{Version: "test", ModTime: 1}, Version: "test",
		Logger: slog.New(slog.NewTextHandler(logs, nil)), PeerUID: peer}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("daemon: %v", err)
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		if c, err := net.Dial("unix", paths.Socket); err == nil {
			_ = c.Close()
			return paths, logs
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon did not listen:\n%s", logs)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestClientDaemonSocketIsPrivate(t *testing.T) {
	paths, _ := runDaemon(t, nil)
	for path, want := range map[string]os.FileMode{paths.Dir: 0o700, paths.Socket: 0o600} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != want {
			t.Errorf("%s has mode %04o, want %04o", path, fi.Mode().Perm(), want)
		}
	}
	// A second daemon for the same user refuses to start, rather than
	// replacing the socket under the first one's sessions.
	d := &client.Daemon{Paths: paths, Build: shim.Build{Version: "test"}}
	if err := d.Run(context.Background()); err != client.ErrDaemonRunning {
		t.Fatalf("second daemon: %v", err)
	}
}

func TestClientDaemonRefusesOtherUsers(t *testing.T) {
	other := os.Getuid() + 1
	paths, logs := runDaemon(t, func(*net.UnixConn) (int, error) { return other, nil })
	conn, err := net.Dial("unix", paths.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = shim.WriteLine(conn, shim.Preamble{Protocol: shim.Protocol, Kind: "control", Op: "status"})
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	b, err := io.ReadAll(conn)
	if len(b) != 0 {
		t.Fatalf("another user's connection got an answer: %q", b)
	}
	// The daemon closes without reading, so if the preamble is still unread
	// in its socket the kernel reports the close as a reset rather than EOF.
	if err != nil && !errors.Is(err, syscall.ECONNRESET) {
		t.Fatalf("connection was not closed: %v", err)
	}
	if !strings.Contains(logs.String(), "refused a connection from another user") {
		t.Errorf("refusal not logged:\n%s", logs)
	}
}

func TestClientDaemonBoundsThePreamble(t *testing.T) {
	paths, _ := runDaemon(t, nil)
	conn, err := net.Dial("unix", paths.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	go func() {
		// Never a newline: the daemon must stop reading, not buffer forever.
		chunk := []byte(`{"dir":"` + strings.Repeat("a", 64<<10))
		for range (shim.MaxPreamble / len(chunk)) + 2 {
			if _, err := conn.Write(chunk); err != nil {
				return
			}
		}
	}()
	var reply shim.Reply
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if err := shim.ReadLine(bufio.NewReader(conn), &reply); err != nil {
		t.Fatalf("no reply to an oversized preamble: %v", err)
	}
	if reply.OK || reply.Code != shim.ReplyInvalid {
		t.Fatalf("oversized preamble: %+v", reply)
	}
	// The daemon still serves others.
	if _, err := shim.Control(shim.Config{Paths: paths}, "status", false); err != nil {
		t.Fatalf("after an oversized preamble: %v", err)
	}
}

func TestClientDaemonRefusesUnknownProtocols(t *testing.T) {
	paths, _ := runDaemon(t, nil)
	conn, err := net.Dial("unix", paths.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := shim.WriteLine(conn, shim.Preamble{Protocol: shim.Protocol + 1, Kind: "session", Dir: "/"}); err != nil {
		t.Fatal(err)
	}
	var reply shim.Reply
	if err := shim.ReadLine(bufio.NewReader(conn), &reply); err != nil {
		t.Fatal(err)
	}
	if reply.OK || reply.Code != shim.ReplyProtocol {
		t.Fatalf("future protocol: %+v", reply)
	}
	// Relative directories and unknown kinds are refused before any
	// session work.
	for _, p := range []shim.Preamble{
		{Protocol: shim.Protocol, Kind: "session", Dir: "relative/dir"},
		{Protocol: shim.Protocol, Kind: "exec"},
		{Protocol: shim.Protocol, Kind: "control", Op: "add", Dir: "relative"},
	} {
		c, err := net.Dial("unix", paths.Socket)
		if err != nil {
			t.Fatal(err)
		}
		_ = shim.WriteLine(c, p)
		var r shim.Reply
		if err := shim.ReadLine(bufio.NewReader(c), &r); err != nil || r.OK {
			t.Errorf("%+v was accepted: %+v %v", p, r, err)
		}
		_ = c.Close()
	}
}
