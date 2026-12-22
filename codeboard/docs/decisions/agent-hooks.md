# Decision: agent hooks that point at the code graph

Status: accepted, 2026-11-27. Code: `internal/client/guard.go`,
`internal/client/install.go`, `cmd/codeboard/client_hook.go`.

Agents reach for Read and Grep by habit, even when one graph call would
answer the question in fewer tokens. graphify installs Claude Code
PreToolUse hooks that nudge them toward its graph, and optionally deny
the first read. Codeboard does the same through its client.

## Decisions

- **`codeboard client hook-guard`** handles PreToolUse (matcher
  `Read|Glob|Grep|Bash`) and SessionStart (matcher `compact`).
  - **Reads:** Read; a Glob naming one file; and Bash `cat`, `head`,
    `tail`, `less`, `more`, `bat`, `nl` and `sed -n` (without `-i`) of a
    repository file.
  - **Searches:** Grep; a wildcard Glob; and Bash `grep` (and its
    variants), `git grep`, `rg`, `ag`, `ack`, `find` and `fd`.
  - Shell commands are split on operators, with quotes and
    here-document bodies honoured, and wrappers (`sudo`, `env`,
    `timeout`, `xargs`, ...) skipped. It is a heuristic for a hint, not a
    shell parser.
- **What it says:** the graph tool call that answers the same need, ready
  to copy. Before reading a file, `graph_node` with its path (what it
  declares, with lines, and what uses it) and `graph_query`. Before a
  search, `graph_find` with the pattern, `graph_search` and
  `graph_query`. It notes when the graph is for another branch or HEAD
  has moved since the sync.
  - It names tools instead of listing matching nodes, as graphify does,
    so the hook needs no server call and stays within milliseconds.
- **When it is quiet:**
  - Without a synced graph, without a session id, outside the
    repository, in `.git`, or for a file the graph does not hold.
  - After five nudges in a session (graphify's default cap).
  - Within 30 minutes of the session's last graph tool call. The local
    MCP proxy records each successful `graph_*` call for its Claude Code
    session (`CLAUDE_CODE_SESSION_ID`).
  - Subagents get their own budget (session id plus agent id) but share
    the session's query stamp, since they share its MCP server.
- **After compaction** (SessionStart with source `compact`) it reminds the
  agent once and resets the budget: the summary may have dropped the
  earlier nudges.
- **`--strict`** (or `CODEBOARD_HOOK_STRICT=1`) denies the session's first
  Read or Grep of a file in the graph, once, and only while the graph
  matches HEAD: a stale graph should not block reading current code.
  The denial says the same call will go through next time. Glob is never
  denied.
  - **Shell reads** (added 2026-11-28): strict mode also refuses a Bash
    read (`cat`, `sed -n`, `head`, `tail`, `wc`, `awk`, ...) of a file in
    the graph, every time and regardless of recent graph use, when the
    graph matches HEAD and the file's working copy is byte for byte the
    committed blob (`Repo.Unchanged`, a go-git hash comparison). Then
    `graph_source` returns exactly the text the command would print, so
    nothing is lost; an edited file goes through, as before. The nudge
    budget did not stop the habit: agents went back to `sed -n` within
    minutes of a graph call, when the guard is silent. The Read tool is
    still asked about only once, and stays the way to read a working copy.
  - A shell read's file is its first operand the graph holds, so a sed
    script (`sed -n '10,40p' x.go`) or an option's value (`head -n 50`)
    is not taken for the file.
- **Local state only.** The syncer writes what it last synced (branch,
  commit, file list) beside the worktree's signal inbox
  (`~/.cache/codeboard/sessions/<worktree>/guard/`); the hook reads that
  and per-session marker files, removed after a day. Any error means no
  output: the hook never fails the agent host.
  - Since 2026-11-29 the hook command is `codeboard-shim hook-guard`, and
    the client daemon answers it from a warm cache of the same state
    ([hook-guard-daemon.md](hook-guard-daemon.md)), falling back to
    `codeboard client hook-guard` when no daemon is running.
- **`codeboard client install-hooks`** merges the entries into
  `.claude/settings.local.json` by default, since that file is personal
  and not committed; `--shared` writes `.claude/settings.json` for the
  team, and `--user` (added 2026-11-28) Claude Code's user settings
  (`$CLAUDE_CONFIG_DIR/settings.json` or `~/.claude/settings.json`), so
  one install covers every repository; the guard is silent wherever no
  graph is synced. It replaces earlier Codeboard entries, keeps everything else,
  saves a `.bak`, and runs the binary by absolute path unless `--command`
  says otherwise. `--signals` adds the signals hook too.

## Consequences

- **Hooks are Claude Code's only.** graphify also writes instructions or
  hooks for Gemini CLI, Codex, OpenCode, Cursor, Copilot and others. Most
  of those only take an instructions file, which they share as
  `AGENTS.md`: **`codeboard client install-instructions`**
  (`internal/client/instructions.go`, added 2026-11-27) writes a section
  on the graph tools there, between `<!-- codeboard:begin -->` and
  `<!-- codeboard:end -->` markers, into `AGENTS.md`, an existing
  `AGENT.md`, or the file `--file` names (`GEMINI.md`,
  `.github/copilot-instructions.md`). Re-running replaces the section and
  keeps the rest, with a `.bak`. Instructions cannot count nudges or see
  recent graph use, so they say it once, always. Configuring each host's
  MCP settings is left to the user.
- **The file list grows with the repository** (one path per extracted
  file in the status file); 20,000 paths is about 1 MB, read once per
  hook call.
- **Rewriting settings reformats them.** Keys come out sorted, with
  two-space indentation; the previous file is kept as `.bak`.
