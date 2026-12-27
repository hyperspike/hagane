// Package clientcmd is the Codeboard client's commands (docs/design/s5-graph.md):
// 'codeboard client …', and hagsd, the daemon of Hagane's own CLI
// (docs/design/everyday.md, D13), which runs the same commands under its
// own name, files and user agent, and answers hags' commands too.
package clientcmd

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/shim"
	"github.com/hyperspike/hagane/internal/codeboard/version"
)

const clientUsage = `usage: codeboard client run|shim|mcp|report [flags] [DIR]
       codeboard client daemon [add|remove|list|status|stop] [flags]
       codeboard client hook-guard|install-hooks|install-instructions
       codeboard client rules check [flags] [DIR]
       codeboard client diagram --base REV [flags] [DIR]
       codeboard client check [--base BRANCH] [--head BRANCH] [flags] [DIR]
       codeboard client findings upload|analyze [flags] [DIR]

Runs beside a coding session in the git repository containing DIR (default .),
against Hagane: its MCP tools, and the code graph Hagane builds from what is
pushed (docs/design/s5-graph.md).

  run    serve a local MCP server on stdio that forwards to Hagane's, and
         keep a local index of the checked-out commit, which answers
         find_graph_nodes and get_graph_source while Hagane's graph of the
         branch is at another commit (what a session's .mcp.json launches)
  shim   what run does, served by this user's client daemon, which it
         starts if needed: one index per worktree and shared connections
         for every session. Falls back to run in process when the daemon
         cannot be used, or with CODEBOARD_CLIENT_DAEMON=off
  mcp    serve the MCP server only, forwarding every call
  report write the branch's graph report from Hagane to GRAPH_REPORT.md
         (or -o FILE, - for stdout); see "client report -h"
  rules  check .codeboard/rules locally (CI, pre-commit); see
         "client rules check -h"
  diagram
         draw a change's modules, dependencies and rules as Mermaid, for
         a pull request comment; see "client diagram -h"
  check  fail CI only on problems a branch adds against its base: new
         rule violations and findings, from Hagane; see "client check -h"
  findings
         upload SARIF findings from CI to Hagane, or run the client's own
         analysers; see "client findings -h"
  daemon run or manage the per-user client daemon; see "client daemon -h"
  hook-guard
         suggest the code graph before the agent reads or searches files
         (a Claude Code PreToolUse hook; --strict denies the first such
         read once per session)
  install-hooks
         add hook-guard to .claude/settings
  install-instructions
         add a section on the code graph tools to AGENTS.md, for agents
         other than Claude Code (Codex, Cursor, Gemini CLI, OpenCode, ...)

flags:
  --url URL          Hagane (HAGANE_URL)
  --repo OWNER/REPO  the repository on Hagane (HAGANE_REPO; default: the git
                     remote on HAGANE_URL's host)

Environment:
  HAGANE_TOKEN               a personal access token, or an agent's
                             credential; read from the environment only,
                             never from a flag
  HAGANE_CA_FILE             PEM file of a private CA to trust for Hagane,
                             on top of the system roots
  HAGANE_CLIENT_LOCAL_GRAPH  off: no local index; every call is forwarded

Logs go to stderr (a shim's session logs to the daemon's log); stdout
carries MCP.`

const clientDaemonUsage = `usage: codeboard client daemon [--linger 30m] [--config FILE] [--log FILE|-] [--supervised]
       codeboard client daemon add|remove [--url URL] [--repo OWNER/REPO] [DIR]
       codeboard client daemon list|status|stop

With no command, runs this user's client daemon, which serves every
'codeboard client shim' on a Unix socket only this user can reach
(docs/decisions/client-daemon.md). A shim starts it when needed; a systemd
user unit or launchd agent can run it instead (docs/client-daemon.md).

  --linger D    exit after D with no session and an empty watch list
                (default 30m; 0 never)
  --config FILE defaults and watch list (default ~/.config/codeboard/client.json);
                a file holding a token must be mode 0600
  --log FILE    log to FILE (rotated at 10 MiB at each start); - or empty
                for stderr
  --supervised  a service manager restarts the daemon: after an upgrade
                drain, exit instead of starting the new binary

  add DIR       keep DIR's local index current with no session open, with
                the current HAGANE_* settings (over the daemon's defaults);
                starts the daemon if none is running
  remove DIR    take DIR off the watch list
  list          the watch list and each entry's last index
  status        sessions, watchers and the watch list
  stop          drain and exit (sessions end; their shims exit)

The daemon reads HAGANE_URL, HAGANE_TOKEN, HAGANE_CA_FILE, HAGANE_CLIENT_REPORT
and HAGANE_CLIENT_LOCAL_GRAPH from its environment, then from the config
file's "env", as defaults for shims and watch entries that leave them out.`

// Profile is the program the commands run as.
type Profile struct {
	// Name names the daemon's files ("codeboard": ~/.config/codeboard/...).
	Name string
	// Prog is what usage calls the commands ("codeboard client", "hagsd").
	Prog string
	// DaemonArgs start the daemon, before --log.
	DaemonArgs []string
	// UserAgent is the product the client says it is, before /version.
	UserAgent string
	// OffEnv set to "off" runs sessions in process, not through the daemon.
	OffEnv string
	// Command answers the daemon's command preambles (hags'); nil for none.
	Command func(ctx context.Context, call client.CommandCall) int
}

// Codeboard is 'codeboard client'.
var Codeboard = Profile{Name: "codeboard", Prog: "codeboard client", DaemonArgs: []string{"client", "daemon"},
	UserAgent: "codeboard-client", OffEnv: "CODEBOARD_CLIENT_DAEMON"}

var prof = Codeboard

// Main runs one command line as p.
func Main(ctx context.Context, p Profile, args []string) error {
	prof = p
	return clientCmd(ctx, args)
}

// DaemonPaths are p's daemon's files.
func (p Profile) DaemonPaths() (shim.DaemonPaths, error) { return shim.DaemonPathsFor(p.Name) }

func usage(u string) string { return strings.ReplaceAll(u, "codeboard client", prof.Prog) }

func clientCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("missing client command\n%s", usage(clientUsage))
	}
	mode := args[0]
	switch mode {
	case "daemon":
		return clientDaemonCmd(ctx, args[1:])
	case "hook-guard":
		clientHookGuardCmd(args[1:], os.Stdin, os.Stdout)
		return nil
	case "install-hooks":
		return clientInstallHooksCmd(args[1:], os.Stdout)
	case "install-instructions":
		return clientInstallInstructionsCmd(args[1:], os.Stdout)
	case "report":
		return clientReportCmd(ctx, args[1:], os.Stdout, os.Stderr)
	case "rules":
		return clientRulesCmd(ctx, args[1:], os.Stdout)
	case "diagram":
		return clientDiagramCmd(ctx, args[1:], os.Stdout)
	case "findings":
		return clientFindingsCmd(ctx, args[1:], os.Stdout, os.Stderr)
	case "check":
		return clientCheckCmd(ctx, args[1:], os.Stdout, os.Stderr)
	case "run", "shim", "mcp":
	default:
		return fmt.Errorf("unknown client command %q\n%s", mode, usage(clientUsage))
	}
	fs := flag.NewFlagSet("client "+mode, flag.ExitOnError)
	url, repoName := sessionFlags(fs)
	_ = fs.Parse(args[1:])
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	cfg := client.SessionConfig{Dir: dir, URL: *url, Repo: *repoName, Getenv: os.Getenv,
		Mode: mode, Logger: logger, UserAgent: userAgent(), Version: version.Version}
	if mode == "shim" {
		cfg.Mode = client.ModeRun
		return clientShim(ctx, cfg, logger)
	}
	return client.RunSession(ctx, cfg)
}

func sessionFlags(fs *flag.FlagSet) (url, repo *string) {
	url = fs.String("url", os.Getenv("HAGANE_URL"), "Hagane's URL")
	repo = fs.String("repo", os.Getenv("HAGANE_REPO"), "the repository on Hagane, as owner/repo")
	return url, repo
}

func userAgent() string { return prof.UserAgent + "/" + version.Version }

// shimEnv is this process's session settings with the flags applied.
func shimEnv(url, repo string) map[string]string {
	env := client.CaptureEnv()
	for k, v := range map[string]string{"HAGANE_URL": url, "HAGANE_REPO": repo} {
		if v != "" {
			env[k] = v
		}
	}
	return env
}

func shimConfig(dir string, env map[string]string) (shim.Config, error) {
	paths, err := prof.DaemonPaths()
	if err != nil {
		return shim.Config{}, err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return shim.Config{}, err
	}
	return shim.Config{Paths: paths, Build: shim.CurrentBuild(version.Version), Dir: abs, Env: env,
		DaemonArgs: append(slices.Clone(prof.DaemonArgs), "--log", paths.Log)}, nil
}

// clientShim attaches the session to the daemon, or runs it in process
// when the daemon cannot be used.
func clientShim(ctx context.Context, cfg client.SessionConfig, logger *slog.Logger) error {
	if os.Getenv(prof.OffEnv) == "off" {
		return client.RunSession(ctx, cfg)
	}
	sc, err := shimConfig(cfg.Dir, shimEnv(cfg.URL, cfg.Repo))
	if err != nil {
		logger.Warn("client daemon unavailable; running in process", "err", err)
		return client.RunSession(ctx, cfg)
	}
	sc.Mode, sc.Stdin, sc.Stdout, sc.Logger = cfg.Mode, os.Stdin, os.Stdout, logger
	err = shim.Run(ctx, sc)
	var fb *shim.FallbackError
	if errors.As(err, &fb) {
		logger.Warn("client daemon unavailable; running in process", "reason", fb.Reason)
		return client.RunSession(ctx, cfg)
	}
	return err
}

func clientDaemonCmd(ctx context.Context, args []string) error {
	if len(args) > 0 {
		switch op := args[0]; op {
		case "add", "remove", "list", "status", "stop":
			return clientDaemonControl(op, args[1:], os.Stdout)
		}
	}
	fs := flag.NewFlagSet("client daemon", flag.ExitOnError)
	fs.Usage = func() { fmt.Fprintln(fs.Output(), usage(clientDaemonUsage)) }
	paths, err := prof.DaemonPaths()
	if err != nil {
		return err
	}
	linger := fs.Duration("linger", 30*time.Minute, "exit after this long idle with an empty watch list; 0 never")
	config := fs.String("config", paths.Config, "defaults and watch list")
	logPath := fs.String("log", "", "log file (- or empty: stderr)")
	supervised := fs.Bool("supervised", false, "a service manager restarts the daemon")
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		return fmt.Errorf("unknown daemon command %q\n%s", fs.Arg(0), usage(clientDaemonUsage))
	}
	paths.Config = *config
	var out io.Writer = os.Stderr
	if *logPath != "" && *logPath != "-" {
		f, err := shim.OpenDaemonLog(*logPath)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		out = f
	} else {
		*logPath = ""
	}
	d := &client.Daemon{Paths: paths, Linger: *linger, Supervised: *supervised, Build: shim.CurrentBuild(version.Version),
		Version: version.Version, UserAgent: userAgent(), Logger: slog.New(slog.NewTextHandler(out, nil)),
		Env: client.CaptureEnv(), LogPath: *logPath, Command: prof.Command}
	err = d.Run(ctx)
	if errors.Is(err, client.ErrDaemonRunning) {
		fmt.Fprintln(os.Stderr, err)
		return nil
	}
	return err
}

func clientDaemonControl(op string, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("client daemon "+op, flag.ExitOnError)
	url, repo := sessionFlags(fs)
	_ = fs.Parse(args)
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	var env map[string]string
	if op == "add" {
		env = shimEnv(*url, *repo)
	}
	sc, err := shimConfig(dir, env)
	if err != nil {
		return err
	}
	if op != "add" && op != "remove" {
		sc.Dir = ""
	}
	res, err := shim.Control(sc, op, op == "add")
	if err != nil {
		if op != "add" && isNotRunning(err) {
			fmt.Fprintln(stdout, "no client daemon is running")
			return nil
		}
		return err
	}
	var v any
	if err := json.Unmarshal(res, &v); err != nil {
		return err
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// isNotRunning reports a dial that found no daemon: no socket, or one
// nobody listens on.
func isNotRunning(err error) bool {
	return errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED)
}
