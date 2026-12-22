package main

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
	"syscall"
	"time"

	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/shim"
	"github.com/hyperspike/hagane/internal/codeboard/version"
)

const clientUsage = `usage: codeboard client run|shim|sync|watch|mcp|report [flags] [DIR]
       codeboard client daemon [add|remove|list|status|stop] [flags]
       codeboard client agents list|retire|enroll|rotate [flags]
       codeboard client hook|hook-guard|install-hooks|install-instructions
       codeboard client rules check [flags] [DIR]
       codeboard client diagram --base REV [flags] [DIR]
       codeboard client check [--base BRANCH] [--head BRANCH] [flags] [DIR]

Runs beside a coding session in the git repository containing DIR (default .).

  run    serve a local MCP server on stdio that forwards to the Codeboard
         server, and keep the repository's code graph in sync with each
         commit (what a session's .mcp.json launches)
  shim   what run does, served by this user's client daemon, which it
         starts if needed: one watcher per worktree and shared connections
         for every session. Falls back to run in process when the daemon
         cannot be used, or with CODEBOARD_CLIENT_DAEMON=off
  sync   extract the checked-out commit and send it once, then exit
  report write the branch's graph report to GRAPH_REPORT.md (or -o FILE,
         - for stdout); see "client report -h". Syncs write it too when
         the repository's .codeboard/config says "report = on"
  rules  check .codeboard/rules locally (CI, pre-commit); see
         "client rules check -h"
  diagram
         draw a change's modules, dependencies and rules as Mermaid, for
         a pull request comment; see "client diagram -h"
  check  fail CI only on problems a branch adds against its base: new
         rule violations, findings and (optionally) hotspots, from the
         server; see "client check -h"
  findings
         upload SARIF findings from CI for the branch; see
         "client findings upload -h"
  watch  keep the code graph in sync, without the MCP server
  mcp    serve the MCP server only
  daemon run or manage the per-user client daemon; see "client daemon -h"
  agents list, retire, enrol (CI) or rotate agents; see "client agents"
  hook   add pending signals to the agent's context (for a Claude Code
         UserPromptSubmit or PostToolUse hook; reads the hook JSON on stdin)
  hook-guard
         suggest the code graph before the agent reads or searches files
         (a Claude Code PreToolUse hook; --strict denies the first such
         read once per session)
  install-hooks
         add hook-guard (and with --signals, hook) to .claude/settings
  install-instructions
         add a section on the code graph tools to AGENTS.md, for agents
         other than Claude Code (Codex, Cursor, Gemini CLI, OpenCode, ...)

flags:
  --server URL   Codeboard server (CODEBOARD_SERVER)
  --scope PATH   scope that owns this repository's graph (CODEBOARD_SCOPE)
  --repo NAME    repository name on the server (CODEBOARD_REPO; default:
                 the repository directory's name)

run, shim, watch and mcp act as this worktree's agent (@person/agent-serial).
The agent's credential is kept in a 0600 file in the user's cache directory; a
refused one is replaced by a new agent. Environment:
  CODEBOARD_AGENT_NAME       name for a new agent (default: the repository)
  CODEBOARD_AGENT_TOKEN      an enrolled agent's credential (CI); never stored
  CODEBOARD_AGENT_EPHEMERAL  1 to register a one-off agent, retired at exit
  CODEBOARD_CA_FILE          PEM file of a private CA to trust for the server,
                             on top of the system roots (deploy/lan's
                             codeboard-ca.crt)

The credential is read from CODEBOARD_TOKEN only, never from a flag. Logs go
to stderr (a shim's session logs to the daemon's log); stdout carries MCP.`

const clientDaemonUsage = `usage: codeboard client daemon [--linger 30m] [--config FILE] [--log FILE|-] [--supervised]
       codeboard client daemon add|remove [--server URL] [--scope PATH] [--repo NAME] [DIR]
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

  add DIR       keep DIR's graph in sync with no session open, with the
                current CODEBOARD_* settings (over the daemon's defaults);
                starts the daemon if none is running
  remove DIR    take DIR off the watch list
  list          the watch list and each entry's last sync
  status        sessions, watchers and the watch list
  stop          drain and exit (sessions end; their shims exit)

The daemon reads CODEBOARD_SERVER, CODEBOARD_SCOPE, CODEBOARD_TOKEN,
CODEBOARD_CA_FILE, CODEBOARD_CLIENT_SOURCE, CODEBOARD_CLIENT_REPORT, CODEBOARD_CLIENT_DECISIONS,
GH_TOKEN, GITHUB_TOKEN and GITHUB_API_URL from its environment, then from the config file's "env", as
defaults for shims and watch entries that leave them out.`

func clientCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("missing client command\n%s", clientUsage)
	}
	mode := args[0]
	switch mode {
	case "agents":
		return clientAgentsCmd(ctx, args[1:])
	case "daemon":
		return clientDaemonCmd(ctx, args[1:])
	case "hook":
		clientHookCmd(os.Stdin, os.Stdout)
		return nil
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
	case "run", "shim", "sync", "watch", "mcp":
	default:
		return fmt.Errorf("unknown client command %q\n%s", mode, clientUsage)
	}
	fs := flag.NewFlagSet("client "+mode, flag.ExitOnError)
	server, scope, repoName := sessionFlags(fs)
	_ = fs.Parse(args[1:])
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	cfg := client.SessionConfig{Dir: dir, Server: *server, Scope: *scope, Repo: *repoName, Getenv: os.Getenv,
		Mode: mode, Logger: logger, UserAgent: userAgent(), Version: version.Version}

	switch mode {
	case "sync":
		cfg.Mode = client.ModeWatch // needs a scope, like watch
		st, repo, err := client.ResolveSettings(cfg)
		if err != nil {
			return err
		}
		syncer, err := client.NewSyncer(repo, st, os.Getenv, cfg.UserAgent, logger)
		if err != nil {
			return err
		}
		out, err := syncer.Sync(ctx)
		if err != nil {
			return err
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			return err
		}
		// A report the repository asked for (.codeboard/config) is being
		// written; give the server's analytics a little time to finish.
		wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		syncer.WaitReport(wctx)
		return nil
	case "shim":
		cfg.Mode = client.ModeRun
		return clientShim(ctx, cfg, logger)
	}
	return client.RunSession(ctx, cfg)
}

func sessionFlags(fs *flag.FlagSet) (server, scope, repo *string) {
	server = fs.String("server", os.Getenv("CODEBOARD_SERVER"), "Codeboard server URL")
	scope = fs.String("scope", os.Getenv("CODEBOARD_SCOPE"), "scope that owns the repository's graph")
	repo = fs.String("repo", os.Getenv("CODEBOARD_REPO"), "repository name on the server")
	return server, scope, repo
}

func userAgent() string { return "codeboard-client/" + version.Version }

// shimEnv is this process's session settings with the flags applied.
func shimEnv(server, scope, repo string) map[string]string {
	env := client.CaptureEnv()
	for k, v := range map[string]string{"CODEBOARD_SERVER": server, "CODEBOARD_SCOPE": scope, "CODEBOARD_REPO": repo} {
		if v != "" {
			env[k] = v
		}
	}
	return env
}

func shimConfig(dir string, env map[string]string) (shim.Config, error) {
	paths, err := shim.DefaultDaemonPaths()
	if err != nil {
		return shim.Config{}, err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return shim.Config{}, err
	}
	return shim.Config{Paths: paths, Build: shim.CurrentBuild(version.Version), Dir: abs, Env: env,
		DaemonArgs: []string{"client", "daemon", "--log", paths.Log}}, nil
}

// clientShim attaches the session to the daemon, or runs it in process
// when the daemon cannot be used.
func clientShim(ctx context.Context, cfg client.SessionConfig, logger *slog.Logger) error {
	if os.Getenv("CODEBOARD_CLIENT_DAEMON") == "off" {
		return client.RunSession(ctx, cfg)
	}
	sc, err := shimConfig(cfg.Dir, shimEnv(cfg.Server, cfg.Scope, cfg.Repo))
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
	fs.Usage = func() { fmt.Fprintln(fs.Output(), clientDaemonUsage) }
	paths, err := shim.DefaultDaemonPaths()
	if err != nil {
		return err
	}
	linger := fs.Duration("linger", 30*time.Minute, "exit after this long idle with an empty watch list; 0 never")
	config := fs.String("config", paths.Config, "defaults and watch list")
	logPath := fs.String("log", "", "log file (- or empty: stderr)")
	supervised := fs.Bool("supervised", false, "a service manager restarts the daemon")
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		return fmt.Errorf("unknown daemon command %q\n%s", fs.Arg(0), clientDaemonUsage)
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
		Env: client.CaptureEnv(), LogPath: *logPath}
	err = d.Run(ctx)
	if errors.Is(err, client.ErrDaemonRunning) {
		fmt.Fprintln(os.Stderr, err)
		return nil
	}
	return err
}

func clientDaemonControl(op string, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("client daemon "+op, flag.ExitOnError)
	server, scope, repo := sessionFlags(fs)
	_ = fs.Parse(args)
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	var env map[string]string
	if op == "add" {
		env = shimEnv(*server, *scope, *repo)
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
