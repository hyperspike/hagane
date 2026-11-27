package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"vouchersecurity.com/codeboard/internal/client"
	"vouchersecurity.com/codeboard/internal/mcp"
)

const clientUsage = `usage: codeboard client run|sync|watch|mcp [flags] [DIR]
       codeboard client agents list|retire|enroll|rotate [flags]
       codeboard client hook|hook-guard|install-hooks

Runs beside a coding session in the git repository containing DIR (default .).

  run    serve a local MCP server on stdio that forwards to the Codeboard
         server, and keep the repository's code graph in sync with each
         commit (what a session's .mcp.json launches)
  sync   extract the checked-out commit and send it once, then exit
  watch  keep the code graph in sync, without the MCP server
  mcp    serve the MCP server only
  agents list, retire, enrol (CI) or rotate agents; see "client agents"
  hook   add pending signals to the agent's context (for a Claude Code
         UserPromptSubmit or PostToolUse hook; reads the hook JSON on stdin)
  hook-guard
         suggest the code graph before the agent reads or searches files
         (a Claude Code PreToolUse hook; --strict denies the first such
         read once per session)
  install-hooks
         add hook-guard (and with --signals, hook) to .claude/settings

flags:
  --server URL   Codeboard server (CODEBOARD_SERVER)
  --scope PATH   scope that owns this repository's graph (CODEBOARD_SCOPE)
  --repo NAME    repository name on the server (CODEBOARD_REPO; default:
                 the repository directory's name)

run, watch and mcp act as this worktree's agent (@person/agent-serial). The
agent's credential is kept in a 0600 file in the user's cache directory; a
refused one is replaced by a new agent. Environment:
  CODEBOARD_AGENT_NAME       name for a new agent (default: the repository)
  CODEBOARD_AGENT_TOKEN      an enrolled agent's credential (CI); never stored
  CODEBOARD_AGENT_EPHEMERAL  1 to register a one-off agent, retired at exit
  CODEBOARD_CA_FILE          PEM file of a private CA to trust for the server,
                             on top of the system roots (deploy/lan's
                             codeboard-ca.crt)

The credential is read from CODEBOARD_TOKEN only, never from a flag. Logs go
to stderr; stdout carries MCP.`

func clientCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("missing client command\n%s", clientUsage)
	}
	mode := args[0]
	switch mode {
	case "agents":
		return clientAgentsCmd(ctx, args[1:])
	case "hook":
		clientHookCmd(os.Stdin, os.Stdout)
		return nil
	case "hook-guard":
		clientHookGuardCmd(args[1:], os.Stdin, os.Stdout)
		return nil
	case "install-hooks":
		return clientInstallHooksCmd(args[1:], os.Stdout)
	case "run", "sync", "watch", "mcp":
	default:
		return fmt.Errorf("unknown client command %q\n%s", mode, clientUsage)
	}
	fs := flag.NewFlagSet("client "+mode, flag.ExitOnError)
	server := fs.String("server", os.Getenv("CODEBOARD_SERVER"), "Codeboard server URL")
	scope := fs.String("scope", os.Getenv("CODEBOARD_SCOPE"), "scope that owns the repository's graph")
	repoName := fs.String("repo", os.Getenv("CODEBOARD_REPO"), "repository name on the server")
	_ = fs.Parse(args[1:])
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	token := os.Getenv("CODEBOARD_TOKEN")
	switch {
	case *server == "":
		return errors.New("--server or CODEBOARD_SERVER is required")
	case token == "":
		return errors.New("CODEBOARD_TOKEN is not set; create a token with `codeboard token create` or in the portal")
	case *scope == "" && mode != "mcp":
		return errors.New("--scope or CODEBOARD_SCOPE is required")
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ua := "codeboard-client/" + mcp.Version

	repo, err := client.OpenRepo(dir)
	if err != nil {
		return err
	}
	if *repoName == "" {
		*repoName = filepath.Base(repo.Root)
	}
	store, err := client.DefaultStateStore()
	if err != nil {
		return err
	}
	identity := &client.Identity{}
	rt, err := client.TransportWithCA(os.Getenv("CODEBOARD_CA_FILE"))
	if err != nil {
		return fmt.Errorf("CODEBOARD_CA_FILE: %w", err)
	}
	api := &client.API{Base: *server, Token: token, UserAgent: ua, Identity: identity,
		HTTP: &http.Client{Timeout: 5 * time.Minute, Transport: rt}}
	syncer := &client.Syncer{Repo: repo, Store: store, Scope: *scope, RepoName: *repoName, Logger: logger, API: api,
		Source: client.LoadSourceOptions(repo.Root)}
	guard, err := client.DefaultGuard(repo.GitDir)
	if err != nil {
		return err
	}
	syncer.Guard = &guard
	if mode != "sync" {
		agent, err := newAgent(api, *server, repo, *repoName, *scope, logger)
		if err != nil {
			return err
		}
		if err := agent.Register(ctx); err != nil {
			if os.Getenv("CODEBOARD_AGENT_TOKEN") != "" {
				return err
			}
			// Signals and agent attribution need the agent; graph sync and
			// the forwarded tools work without it.
			logger.Warn("running without an agent identity", "err", err)
		} else {
			actx, stop := context.WithCancel(ctx)
			done := make(chan struct{}, 2)
			go func() { agent.Run(actx); done <- struct{}{} }()
			inbox, err := client.DefaultInbox(repo.GitDir)
			if err != nil {
				stop()
				<-done
				return err
			}
			// The hook finds this session through the agent host's session
			// id (Claude Code sets it for MCP servers and hooks alike).
			go func() { agent.Subscribe(actx, inbox, os.Getenv("CLAUDE_CODE_SESSION_ID")); done <- struct{}{} }()
			defer func() { stop(); <-done; <-done }()
		}
	}

	switch mode {
	case "sync":
		out, err := syncer.Sync(ctx)
		if err != nil {
			return err
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	case "watch":
		return syncer.Watch(ctx, client.WatchOptions{})
	}

	opts := client.ProxyOptions{Server: *server, Token: token, UserAgent: ua, Version: mcp.Version, Logger: logger, HTTPTransport: rt,
		Identity: identity, Guard: &guard, SessionID: os.Getenv("CLAUDE_CODE_SESSION_ID"),
		Defaults: func() map[string]string {
			d := map[string]string{"scope": *scope, "repo": *repoName}
			if h, err := repo.Head(); err == nil && h.Ref != "HEAD" {
				d["ref"] = h.Ref
			}
			return d
		}}
	// Pull request tools, when a GitHub token is set and origin is on
	// GitHub.
	if gh := client.GitHubFromEnv(repo); gh != nil {
		opts.PRs = gh
	}
	opts.RepoRoot = repo.Root
	if mode == "mcp" {
		return client.ServeMCP(ctx, opts)
	}
	opts.Syncer = syncer
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		if err := syncer.Watch(ctx, client.WatchOptions{}); err != nil {
			logger.Error("watch stopped", "err", err)
		}
	}()
	// The session ends when the MCP client disconnects; the watcher goes
	// with it.
	return client.ServeMCP(ctx, opts)
}
