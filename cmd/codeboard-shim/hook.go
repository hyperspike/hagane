package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"

	"github.com/hyperspike/hagane/internal/codeboard/shim"
)

const hookGuardUsage = `usage: codeboard-shim hook-guard [--strict] [--codeboard PATH]

Claude Code's PreToolUse and SessionStart hook: it asks this user's
running client daemon what 'codeboard client hook-guard' would answer, and
runs that command itself when no daemon answers within a moment. It never
starts the daemon (docs/decisions/hook-guard-daemon.md).`

// maxHookPayload is the most of stdin a hook reads, as the in-process hook
// does (client.ReadGuardInput).
const maxHookPayload = 1 << 20

// hookGuard answers one hook call. A hook never fails the agent host, so
// it always exits 0: any problem means it prints nothing.
func hookGuard(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("codeboard-shim hook-guard", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	strict := fs.Bool("strict", false, "deny reads the code graph answers")
	bin := fs.String("codeboard", os.Getenv("CODEBOARD_BIN"), "the codeboard binary, for the fallback")
	help := fs.Bool("help", false, "")
	_ = fs.Parse(args)
	if *help {
		fmt.Fprintln(stderr, hookGuardUsage)
		return 0
	}
	if v := os.Getenv("CODEBOARD_HOOK_STRICT"); v != "" {
		*strict = v == "1" || v == "true"
	}
	payload, err := io.ReadAll(io.LimitReader(stdin, maxHookPayload))
	if err != nil {
		return 0
	}
	if os.Getenv("CODEBOARD_CLIENT_DAEMON") != "off" {
		if paths, err := shim.DefaultDaemonPaths(); err == nil {
			out, err := shim.Hook(paths, shim.Build{}, shim.HookOpGuard, payload, *strict, shim.HookTimeout)
			if err == nil {
				if out != "" {
					_, _ = fmt.Fprintln(stdout, out)
				}
				return 0
			}
		}
	}
	return hookGuardInProcess(*bin, *strict, payload, stdout, stderr)
}

// hookGuardInProcess runs `codeboard client hook-guard`, the hook as it
// ran before the daemon answered hooks, with the payload already read.
func hookGuardInProcess(bin string, strict bool, payload []byte, stdout, stderr io.Writer) int {
	exe, err := findCodeboard(bin)
	if err != nil {
		fmt.Fprintln(stderr, "codeboard-shim hook-guard:", err)
		return 0
	}
	args := []string{"client", "hook-guard"}
	if strict {
		args = append(args, "--strict")
	}
	cmd := exec.Command(exe, args...) //nolint:gosec // G204: the user's own codeboard binary, as the shim would start it
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(payload), stdout, stderr
	_ = cmd.Run()
	return 0
}
