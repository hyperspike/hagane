// Command codeboard-shim connects a coding session to this user's
// Codeboard client daemon, starting it when needed, and relays MCP between
// stdio and the daemon (docs/decisions/client-daemon.md). It is what an
// agent host's MCP configuration launches in place of `codeboard client
// run`, and it takes the same flags and environment.
//
// It is a separate, small binary because every process of the codeboard
// binary initializes all of its packages, about 9 MiB per session. When
// the daemon cannot be used, it runs `codeboard client run` in its place.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/hyperspike/hagane/internal/codeboard/shim"
)

const usage = `usage: codeboard-shim [--server URL] [--scope PATH] [--repo NAME] [--codeboard PATH] [DIR]
       codeboard-shim hook-guard [--strict] [--codeboard PATH]

Serves the Codeboard tools for the git repository containing DIR (default .)
through this user's client daemon: 'codeboard client run', shared by every
session. The daemon is the codeboard binary next to this one, or on PATH
(--codeboard or CODEBOARD_BIN to choose another). CODEBOARD_CLIENT_DAEMON=off
runs 'codeboard client run' directly.

'hook-guard' is Claude Code's hook command: the daemon answers it as
'codeboard client hook-guard' would, without starting a process of that
binary.`

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) > 0 && args[0] == "hook-guard" {
		return hookGuard(args[1:], os.Stdin, os.Stdout, os.Stderr)
	}
	fs := flag.NewFlagSet("codeboard-shim", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprintln(fs.Output(), usage) }
	server := fs.String("server", os.Getenv("CODEBOARD_SERVER"), "Codeboard server URL")
	scope := fs.String("scope", os.Getenv("CODEBOARD_SCOPE"), "scope that owns the repository's graph")
	repo := fs.String("repo", os.Getenv("CODEBOARD_REPO"), "repository name on the server")
	bin := fs.String("codeboard", os.Getenv("CODEBOARD_BIN"), "the codeboard binary")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	exe, err := findCodeboard(*bin)
	if err != nil {
		fmt.Fprintln(os.Stderr, "codeboard-shim:", err)
		return 1
	}
	// `client run` with the flags given here, minus --codeboard.
	runArgs := []string{exe, "client", "run"}
	fs.Visit(func(f *flag.Flag) {
		if f.Name != "codeboard" {
			runArgs = append(runArgs, "--"+f.Name+"="+f.Value.String())
		}
	})
	runArgs = append(runArgs, fs.Args()...)
	inProcess := func(reason string) int {
		if reason != "" {
			logger.Warn("client daemon unavailable; running codeboard client run", "reason", reason)
		}
		err := syscall.Exec(exe, runArgs, os.Environ()) //nolint:gosec // G204: the user's own codeboard binary, as the shim would start it
		fmt.Fprintln(os.Stderr, "codeboard-shim: exec", exe+":", err)
		return 1
	}
	if os.Getenv("CODEBOARD_CLIENT_DAEMON") == "off" {
		return inProcess("")
	}
	paths, err := shim.DefaultDaemonPaths()
	if err != nil {
		return inProcess(err.Error())
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return inProcess(err.Error())
	}
	env := shim.CaptureEnv()
	for k, v := range map[string]string{"CODEBOARD_SERVER": *server, "CODEBOARD_SCOPE": *scope, "CODEBOARD_REPO": *repo} {
		if v != "" {
			env[k] = v
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = shim.Run(ctx, shim.Config{Paths: paths, Build: shim.BuildOf(exe, ""), Dir: abs, Mode: "run", Env: env,
		Stdin: os.Stdin, Stdout: os.Stdout, Logger: logger, Exe: exe,
		DaemonArgs: []string{"client", "daemon", "--log", paths.Log}})
	var fb *shim.FallbackError
	switch {
	case errors.As(err, &fb):
		return inProcess(fb.Reason)
	case err != nil:
		fmt.Fprintln(os.Stderr, "codeboard-shim:", err)
		return 1
	}
	return 0
}

// findCodeboard is the codeboard binary: the one named, else the one next
// to this binary, else the one on PATH, with symlinks resolved so its
// build compares equal to the daemon's.
func findCodeboard(named string) (string, error) {
	candidates := []string{}
	if named != "" {
		candidates = append(candidates, named)
	} else {
		if self, err := os.Executable(); err == nil {
			candidates = append(candidates, filepath.Join(filepath.Dir(self), "codeboard"))
		}
		if p, err := exec.LookPath("codeboard"); err == nil {
			candidates = append(candidates, p)
		}
	}
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 { //nolint:gosec // G703: the user names their own binary
			if r, err := filepath.EvalSymlinks(c); err == nil {
				c = r
			}
			return filepath.Abs(c)
		}
	}
	if named != "" {
		return "", fmt.Errorf("%s is not an executable", named)
	}
	return "", errors.New("no codeboard binary next to codeboard-shim or on PATH (set --codeboard or CODEBOARD_BIN)")
}
