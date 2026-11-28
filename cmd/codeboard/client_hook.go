package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"vouchersecurity.com/codeboard/internal/client"
)

// clientHookCmd adds the session's pending signals to the agent's context.
// It runs before every prompt (and optionally after every tool call), so it
// is quick, reads only local files, and never fails the agent host: any
// problem is reported on stderr and the hook adds nothing.
func clientHookCmd(stdin io.Reader, stdout io.Writer) {
	in := client.ReadHookInput(stdin)
	dir := in.Cwd
	if dir == "" {
		dir = "."
	}
	repo, err := client.OpenRepo(dir)
	if err != nil {
		return // not a repository: nothing of ours runs here
	}
	inbox, err := client.DefaultInbox(repo.GitDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "codeboard hook:", err)
		return
	}
	host := in.SessionID
	if host == "" {
		host = os.Getenv("CLAUDE_CODE_SESSION_ID")
	}
	session, agentOnly, ok := inbox.Resolve(host)
	if !ok {
		return
	}
	sigs, err := inbox.Take(session, agentOnly)
	if err != nil {
		fmt.Fprintln(os.Stderr, "codeboard hook:", err)
		return
	}
	out, err := client.HookOutput(in.HookEventName, sigs)
	if err != nil || out == "" {
		return
	}
	_, _ = fmt.Fprintln(stdout, out)
}

// clientHookGuardCmd nudges the agent toward the code graph before it
// reads or searches files (a Claude Code PreToolUse hook, and SessionStart
// after compaction). Like clientHookCmd it reads only local files and never
// fails the agent host.
func clientHookGuardCmd(args []string, stdin io.Reader, stdout io.Writer) {
	fs := flag.NewFlagSet("client hook-guard", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	strict := fs.Bool("strict", false, "deny the session's first read or search of a file in the graph")
	_ = fs.Parse(args)
	if v := os.Getenv("CODEBOARD_HOOK_STRICT"); v != "" {
		*strict = v == "1" || v == "true"
	}
	in := client.ReadGuardInput(stdin)
	dir := in.Cwd
	if dir == "" {
		dir = "."
	}
	repo, err := client.OpenRepo(dir)
	if err != nil {
		return
	}
	guard, err := client.DefaultGuard(repo.GitDir)
	if err != nil {
		return
	}
	head, _ := repo.Head()
	if out := guard.Decide(in, client.GuardOptions{Strict: *strict, Root: repo.Root, Head: head}); out != "" {
		_, _ = fmt.Fprintln(stdout, out)
	}
}

const installHooksUsage = `usage: codeboard client install-hooks [--shared] [--strict] [--signals] [--command CMD] [--dry-run] [DIR]

Adds Codeboard's Claude Code hooks to the repository containing DIR:
  PreToolUse (Read, Glob, Grep, Bash) and SessionStart (after compaction):
  "codeboard client hook-guard", which suggests the code graph tool that
  answers what the agent was about to read or search for, at most five
  times a session and not while it is using graph tools.

flags:
  --shared   write .claude/settings.json (committed, for the whole team)
             instead of .claude/settings.local.json (just you)
  --strict   also deny the session's first Read or Grep of a file in the
             graph, once, while the graph is current
  --signals  also add the UserPromptSubmit hook that shows pending signals
  --command  how hooks run codeboard (default: this binary's absolute path;
             use "codeboard" in shared settings if it is on everyone's PATH)
  --dry-run  print the merged settings instead of writing them

Earlier Codeboard hooks are replaced; other hooks and settings are kept.
The previous file is saved with a .bak suffix.`

func clientInstallHooksCmd(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("client install-hooks", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprintln(os.Stderr, installHooksUsage) }
	shared := fs.Bool("shared", false, "write .claude/settings.json")
	strict := fs.Bool("strict", false, "deny the first read of a file in the graph, once per session")
	signals := fs.Bool("signals", false, "also add the signals hook")
	command := fs.String("command", "", "how hooks run codeboard")
	dry := fs.Bool("dry-run", false, "print instead of writing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	repo, err := client.OpenRepo(dir)
	if err != nil {
		return err
	}
	if *command == "" {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		*command = shellQuote(exe)
	}
	name := "settings.local.json"
	if *shared {
		name = "settings.json"
	}
	path := filepath.Join(repo.Root, ".claude", name)
	h := client.HookSettings{Command: *command, Strict: *strict, Signals: *signals}
	if *dry {
		old, err := client.ReadSettings(path)
		if err != nil {
			return err
		}
		merged, err := client.MergeHooks(old, h)
		if err != nil {
			return err
		}
		_, err = stdout.Write(merged)
		return err
	}
	changed, err := client.InstallHooks(path, h)
	if err != nil {
		return err
	}
	if changed {
		fmt.Fprintf(stdout, "updated %s\n", path)
	} else {
		fmt.Fprintf(stdout, "%s already has these hooks\n", path)
	}
	return nil
}

const installInstructionsUsage = `usage: codeboard client install-instructions [--file PATH] [--dry-run] [DIR]

Adds a section on the code graph tools to the agent instructions file of
the repository containing DIR, for agents that read AGENTS.md (Codex,
Cursor, Gemini CLI, OpenCode, Amp, GitHub Copilot and others): AGENTS.md,
or AGENT.md when only that exists, else a new AGENTS.md. It says what
hook-guard says to Claude Code: use graph_node, graph_find, graph_query
and the rest before reading or searching files.

flags:
  --file     write this file instead (relative to the repository root),
             e.g. GEMINI.md or .github/copilot-instructions.md
  --dry-run  print the merged file instead of writing it

The section sits between <!-- codeboard:begin --> and <!-- codeboard:end -->;
running again replaces it and keeps the rest. The previous file is saved
with a .bak suffix.`

func clientInstallInstructionsCmd(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("client install-instructions", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprintln(os.Stderr, installInstructionsUsage) }
	file := fs.String("file", "", "instructions file, relative to the repository root")
	dry := fs.Bool("dry-run", false, "print instead of writing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	repo, err := client.OpenRepo(dir)
	if err != nil {
		return err
	}
	path := client.InstructionsFile(repo.Root)
	if *file != "" {
		rel := filepath.Clean(*file)
		if filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("--file %s: must be inside the repository", *file)
		}
		path = filepath.Join(repo.Root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			return err
		}
	}
	if *dry {
		old, err := os.ReadFile(path) // #nosec G304 -- a file in the user's own repository
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		_, err = stdout.Write(client.MergeInstructions(old))
		return err
	}
	changed, err := client.InstallInstructions(path)
	if err != nil {
		return err
	}
	if changed {
		fmt.Fprintf(stdout, "updated %s\n", path)
	} else {
		fmt.Fprintf(stdout, "%s already has the Codeboard section\n", path)
	}
	return nil
}

// shellQuote quotes a path for a hook command line when it needs it.
func shellQuote(s string) string {
	if !strings.ContainsAny(s, " \t'\"$`\\") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
