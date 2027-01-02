// Command hags is Hagane's own CLI (docs/design/everyday.md, D13): the
// small binary people and agent hosts run. Its commands (issues, pull
// requests, runs, releases, projects, chat, the wiki, the API) are
// answered by hagsd, this user's daemon, which it starts when needed;
// 'hags mcp' relays an agent host's MCP session to the same daemon, as
// codeboard-shim does for Codeboard.
//
// It stays small, the standard library and the shim protocol only,
// because an agent host starts one per session and a person one per
// command. When no daemon can be used (HAGS_DAEMON=off, an upgrade under
// way) it runs 'hagsd cli …' or 'hagsd run' in its place.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/hyperspike/hagane/internal/codeboard/shim"
)

const usage = `usage: hags <command> [flags]

  issue list|view|create|close|reopen|comment
  pr list|view|create|merge|checkout
  issue evidence|pr evidence list|view|publish|download|delete NUMBER [NAME]
             an issue's or pull request's evidence; publish writes a version
  run list|view
  workflow lint [FILE]...
             check workflows before pushing them, with Hagane's parser
  release list|view|create
  repo view
  project list|view|item-add
  chat list|read|send
  wiki list|view|edit
  api [-X METHOD] PATH [-f key=value]... [--input FILE]
  auth login|status|logout
  completion bash|zsh|fish

  mcp [--url URL] [--repo OWNER/REPO] [DIR]
             serve Hagane's MCP tools for DIR's repository on stdio, through
             the daemon (what an agent host's MCP configuration launches)
  hook-guard [--strict]
             Claude Code's hook command
  daemon [status|list|add|remove|stop]
             the per-user daemon, hagsd
  report|rules|diagram|check|findings|install-hooks|install-instructions
             the Codeboard client's commands, run by hagsd

'hags <command> -h' says more. The daemon is hagsd next to hags, or on PATH
(HAGSD_BIN to choose another). HAGS_DAEMON=off runs everything in process.`

// hagsdCommands are hagsd's own, which hags runs it for.
var hagsdCommands = []string{"daemon", "report", "rules", "diagram", "check", "findings", "install-hooks", "install-instructions", "version"}

func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprintln(stdout, usage)
		return 0
	}
	exe, err := findHagsd(os.Getenv("HAGSD_BIN"))
	if err != nil {
		fmt.Fprintln(stderr, "hags:", err)
		return 1
	}
	switch {
	case args[0] == "mcp":
		return mcp(exe, args[1:], stderr)
	case args[0] == "hook-guard":
		return hookGuard(exe, args[1:], stdin, stdout, stderr)
	case slices.Contains(hagsdCommands, args[0]):
		return execHagsd(exe, args, stderr)
	}
	paths, err := shim.DaemonPathsFor("hags")
	cwd, werr := os.Getwd()
	if err != nil || werr != nil || os.Getenv("HAGS_DAEMON") == "off" {
		return execHagsd(exe, append([]string{"cli"}, args...), stderr)
	}
	var in []byte
	if shim.CommandReadsStdin(args, stdin) {
		if in, err = io.ReadAll(io.LimitReader(stdin, shim.MaxStdin+1)); err != nil {
			fmt.Fprintln(stderr, "hags:", err)
			return 1
		}
	}
	c := shim.Config{Paths: paths, Build: shim.BuildOf(exe, ""), Dir: cwd, Env: shim.CaptureEnv(), Stdout: stdout, Exe: exe,
		DaemonArgs: []string{"daemon", "--log", paths.Log}}
	code, err := shim.Command(c, args, in, stderr)
	var fb *shim.FallbackError
	switch {
	case errors.As(err, &fb):
		// The daemon couldn't take it: run it here, with what was read.
		return runHagsd(exe, append([]string{"cli"}, args...), bytes.NewReader(in), stdout, stderr)
	case err != nil:
		fmt.Fprintln(stderr, "hags:", err)
		return 1
	}
	return code
}

// execHagsd replaces this process with hagsd args.
func execHagsd(exe string, args []string, stderr io.Writer) int {
	err := syscall.Exec(exe, append([]string{exe}, args...), os.Environ()) // #nosec G204 G702 -- the user's own hagsd, with their own arguments and no shell
	fmt.Fprintln(stderr, "hags: exec", exe+":", err)
	return 1
}

// runHagsd runs hagsd args as a child, for when stdin was already read.
func runHagsd(exe string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	cmd := exec.Command(exe, args...) // #nosec G204 G702 -- the user's own hagsd, with their own arguments and no shell
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		return ee.ExitCode()
	case err != nil:
		fmt.Fprintln(stderr, "hags:", err)
		return 1
	}
	return 0
}

// mcp relays an agent host's MCP session to the daemon, as codeboard-shim
// does, or runs 'hagsd run' in its place.
func mcp(exe string, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("hags mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	url := fs.String("url", os.Getenv("HAGANE_URL"), "Hagane's URL")
	repo := fs.String("repo", os.Getenv("HAGANE_REPO"), "the repository on Hagane, as owner/repo")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	logger := slog.New(slog.NewTextHandler(stderr, nil))
	runArgs := []string{"run"}
	fs.Visit(func(f *flag.Flag) { runArgs = append(runArgs, "--"+f.Name+"="+f.Value.String()) })
	runArgs = append(runArgs, fs.Args()...)
	inProcess := func(reason string) int {
		if reason != "" {
			logger.Warn("hagsd unavailable; running hagsd run", "reason", reason)
		}
		return execHagsd(exe, runArgs, stderr)
	}
	if os.Getenv("HAGS_DAEMON") == "off" {
		return inProcess("")
	}
	paths, err := shim.DaemonPathsFor("hags")
	if err != nil {
		return inProcess(err.Error())
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return inProcess(err.Error())
	}
	env := shim.CaptureEnv()
	for k, v := range map[string]string{"HAGANE_URL": *url, "HAGANE_REPO": *repo} {
		if v != "" {
			env[k] = v
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = shim.Run(ctx, shim.Config{Paths: paths, Build: shim.BuildOf(exe, ""), Dir: abs, Mode: "run", Env: env,
		Stdin: os.Stdin, Stdout: os.Stdout, Logger: logger, Exe: exe, DaemonArgs: []string{"daemon", "--log", paths.Log}})
	var fb *shim.FallbackError
	switch {
	case errors.As(err, &fb):
		return inProcess(fb.Reason)
	case err != nil:
		fmt.Fprintln(stderr, "hags mcp:", err)
		return 1
	}
	return 0
}

// hookGuard asks the running daemon, never starting one, and else runs
// 'hagsd hook-guard'. A hook never fails the agent host: it exits 0.
func hookGuard(exe string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("hags hook-guard", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	strict := fs.Bool("strict", false, "deny reads the code graph answers")
	_ = fs.Parse(args)
	if v := os.Getenv("CODEBOARD_HOOK_STRICT"); v != "" {
		*strict = v == "1" || v == "true"
	}
	payload, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
	if err != nil {
		return 0
	}
	if os.Getenv("HAGS_DAEMON") != "off" {
		if paths, err := shim.DaemonPathsFor("hags"); err == nil {
			if out, err := shim.Hook(paths, shim.Build{}, shim.HookOpGuard, payload, *strict, shim.HookTimeout); err == nil {
				if out != "" {
					_, _ = fmt.Fprintln(stdout, out)
				}
				return 0
			}
		}
	}
	hargs := []string{"hook-guard"}
	if *strict {
		hargs = append(hargs, "--strict")
	}
	_ = runHagsd(exe, hargs, bytes.NewReader(payload), stdout, stderr)
	return 0
}

// findHagsd is the hagsd binary: the one named, else the one next to hags,
// else the one on PATH, symlinks resolved so its build compares equal to
// the daemon's.
func findHagsd(named string) (string, error) {
	var candidates []string
	if named != "" {
		candidates = append(candidates, named)
	} else {
		if self, err := os.Executable(); err == nil {
			candidates = append(candidates, filepath.Join(filepath.Dir(self), "hagsd"))
		}
		if p, err := exec.LookPath("hagsd"); err == nil {
			candidates = append(candidates, p)
		}
	}
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 { // #nosec G703 -- the user names their own binary
			if r, err := filepath.EvalSymlinks(c); err == nil {
				c = r
			}
			return filepath.Abs(c)
		}
	}
	if named != "" {
		return "", fmt.Errorf("%s is not an executable", named)
	}
	return "", errors.New("no hagsd next to hags or on PATH (set HAGSD_BIN)")
}
