package shim

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBuildNewerThan(t *testing.T) {
	old := Build{Version: "0.1.0-dev", Exe: "/bin/codeboard", Size: 10, ModTime: 100}
	for _, c := range []struct {
		name string
		b    Build
		want bool
	}{
		{"the same binary", old, false},
		{"the same binary, version unknown to a thin shim", Build{Exe: "/bin/codeboard", Size: 10, ModTime: 100}, false},
		{"rebuilt in place", Build{Version: "0.1.0-dev", Exe: "/bin/codeboard", Size: 11, ModTime: 200}, true},
		{"an older binary elsewhere", Build{Version: "0.1.0-dev", Exe: "/opt/codeboard", Size: 9, ModTime: 50}, false},
	} {
		if got := c.b.NewerThan(old); got != c.want {
			t.Errorf("%s: NewerThan = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestReadLineBoundsAPreamble(t *testing.T) {
	var p Preamble
	if err := ReadLine(bufio.NewReader(strings.NewReader(`{"protocol":1,"kind":"session"}`+"\n")), &p); err != nil || p.Kind != "session" {
		t.Fatalf("ReadLine = %+v, %v", p, err)
	}
	huge := `{"dir":"` + strings.Repeat("a", MaxPreamble) + `"}` + "\n"
	if err := ReadLine(bufio.NewReader(strings.NewReader(huge)), &p); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Fatalf("an oversized line: %v", err)
	}
}

func TestEnsurePrivateDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "codeboard")
	if err := EnsurePrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	// A loosened directory is tightened again.
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := EnsurePrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Fatalf("not tightened: %v", fi.Mode().Perm())
	}
	// A symlink could point the socket somewhere another user controls.
	link := filepath.Join(root, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if err := EnsurePrivateDir(link); err == nil {
		t.Fatal("a symlinked directory was accepted")
	}
}

func TestDaemonEnvDropsSessionSettings(t *testing.T) {
	t.Setenv("CODEBOARD_TOKEN", "cb_secret")
	t.Setenv("CODEBOARD_SCOPE", "acme/one")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "s1")
	t.Setenv("SOMETHING_ELSE", "kept")
	env := daemonEnv()
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if slices.Contains(SessionEnv, k) {
			t.Errorf("a started daemon would inherit %s", k)
		}
	}
	if !slices.Contains(env, "SOMETHING_ELSE=kept") {
		t.Error("the rest of the environment was dropped")
	}
	if c := CaptureEnv(); c["CODEBOARD_TOKEN"] != "cb_secret" || c["SOMETHING_ELSE"] != "" {
		t.Errorf("CaptureEnv = %v", c)
	}
}

func TestTryLockIsExclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	unlock, err := TryLock(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := TryLock(path); !errors.Is(err, ErrLocked) {
		t.Fatalf("second lock: %v", err)
	}
	unlock()
	again, err := TryLock(path)
	if err != nil {
		t.Fatalf("after unlock: %v", err)
	}
	again()
}

func TestOpenDaemonLogRotates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.log")
	if err := os.WriteFile(path, make([]byte, maxDaemonLog+1), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := OpenDaemonLog(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if fi, err := os.Stat(path); err != nil || fi.Size() != 0 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("new log: %v %v", fi, err)
	}
	if fi, err := os.Stat(path + ".1"); err != nil || fi.Size() != maxDaemonLog+1 {
		t.Fatalf("rotated log: %v %v", fi, err)
	}
}
