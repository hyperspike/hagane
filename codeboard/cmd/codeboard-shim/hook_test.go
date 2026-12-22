package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// With no daemon, hook-guard runs `codeboard client hook-guard` with the
// payload it already read and the same strictness.
func TestHookGuardFallsBackInProcess(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir()) // no daemon socket here
	t.Setenv("CODEBOARD_HOOK_STRICT", "")
	dir := t.TempDir()
	fake := filepath.Join(dir, "codeboard")
	script := "#!/bin/sh\necho \"args: $*\"\ncat\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil { //nolint:gosec // G306: an executable test script
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	payload := `{"session_id":"s","cwd":"/r","tool_name":"Read"}`
	if code := hookGuard([]string{"--strict", "--codeboard", fake}, strings.NewReader(payload), &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if got := out.String(); got != "args: client hook-guard --strict\n"+payload {
		t.Fatalf("fallback printed %q (stderr %q)", got, errOut.String())
	}

	// The daemon switched off: straight to the fallback; and without a
	// codeboard binary, nothing at all and still exit 0.
	t.Setenv("CODEBOARD_CLIENT_DAEMON", "off")
	out.Reset()
	if code := hookGuard([]string{"--codeboard", fake}, strings.NewReader(payload), &out, &errOut); code != 0 ||
		!strings.HasPrefix(out.String(), "args: client hook-guard\n") {
		t.Fatalf("daemon off: %d %q", code, out.String())
	}
	out.Reset()
	if code := hookGuard([]string{"--codeboard", filepath.Join(dir, "missing")}, strings.NewReader(payload), &out, &errOut); code != 0 || out.Len() != 0 {
		t.Fatalf("no binary: %d %q", code, out.String())
	}
}
