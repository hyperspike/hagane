package shim

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeDaemon listens on paths.Socket and answers each connection with
// answer (nil: read the preamble and never reply).
func fakeDaemon(t *testing.T, answer func(Preamble) *Reply) DaemonPaths {
	t.Helper()
	dir, err := os.MkdirTemp("", "cbh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	paths := DaemonPathsIn(filepath.Join(dir, "run"), "", "")
	if err := EnsurePrivateDir(paths.Dir); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", paths.Socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				var p Preamble
				if err := ReadLine(bufio.NewReader(c), &p); err != nil {
					return
				}
				r := answer(p)
				if r == nil {
					time.Sleep(2 * time.Second)
					return
				}
				_ = WriteLine(c, r)
			}()
		}
	}()
	return paths
}

func TestHookAsksTheDaemon(t *testing.T) {
	var got Preamble
	paths := fakeDaemon(t, func(p Preamble) *Reply {
		got = p
		res, _ := json.Marshal(HookResult{Output: `{"x":1}`})
		return &Reply{OK: true, Protocol: Protocol, Result: res}
	})
	out, err := Hook(paths, Build{}, HookOpGuard, []byte(`{"session_id":"s"}`), true, time.Second)
	if err != nil || out != `{"x":1}` {
		t.Fatalf("Hook = %q, %v", out, err)
	}
	if got.Kind != KindHook || got.Op != HookOpGuard || !got.Strict || string(got.Hook) != `{"session_id":"s"}` {
		t.Fatalf("preamble %+v", got)
	}
}

func TestHookFallsBack(t *testing.T) {
	refusing := fakeDaemon(t, func(Preamble) *Reply {
		return &Reply{Code: ReplyInvalid, Error: `unknown kind "hook"`, Protocol: Protocol}
	})
	if _, err := Hook(refusing, Build{}, HookOpGuard, []byte(`{}`), false, time.Second); err == nil {
		t.Error("an older daemon's refusal was taken as an answer")
	}
	silent := fakeDaemon(t, func(Preamble) *Reply { return nil })
	start := time.Now()
	if _, err := Hook(silent, Build{}, HookOpGuard, []byte(`{}`), false, 100*time.Millisecond); err == nil {
		t.Error("a daemon that never answered was taken as an answer")
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("waited %s for a silent daemon", d)
	}
	none := DaemonPathsIn(filepath.Join(t.TempDir(), "run"), "", "")
	if _, err := Hook(none, Build{}, HookOpGuard, []byte(`{}`), false, time.Second); err == nil {
		t.Error("no daemon, yet an answer")
	}
	if _, err := os.Stat(none.Socket); err == nil {
		t.Error("a hook started a daemon")
	}
	if _, err := Hook(refusing, Build{}, HookOpGuard, []byte(`not json`), false, time.Second); err == nil {
		t.Error("sent a payload that is not JSON")
	}
}
