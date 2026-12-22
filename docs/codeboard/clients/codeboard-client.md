# The client in a coding session

`codeboard client run` runs beside a coding agent, in its repository, and
serves Hagane's MCP tools locally (docs/design/s5-graph.md, G4):

- **It forwards to Hagane.** It runs an MCP server on stdio that forwards
  every tool call to Hagane's MCP gateway (`/mcp`), as you, with your token.
  Tools that take `owner`, `repo` and `ref` default to this checkout's
  repository and current branch.
- **It answers for unpushed work.** Hagane builds a branch's code graph from
  what is pushed. Until it has built the commit checked out here, the client
  answers `find_graph_nodes` and `get_graph_source` from a local index of
  that commit.

The client uploads nothing: no graphs, no source, no findings unless you run
`findings upload`. It has no agent identity of its own, and no signals.

## Setup

1. **Get a token.** Use a personal access token from Hagane's settings, or
   an agent's credential. It needs read on the repository: graph reads are
   `repo.contents.read`. Keep it in your environment, never in a committed
   file:

   ```bash
   export HAGANE_TOKEN='<token>'
   ```

2. **Add the client to the repository's `.mcp.json`.** The token is passed
   through from your environment:

   ```json
   {
     "mcpServers": {
       "hagane": {
         "type": "stdio",
         "command": "codeboard-shim",
         "args": [],
         "env": {
           "HAGANE_URL": "https://hagane.example.com",
           "HAGANE_TOKEN": "${HAGANE_TOKEN}"
         }
       }
     }
   }
   ```

   - **The repository:** the client finds it from your git remotes. It takes
     the first one, `origin` first, whose host is `HAGANE_URL`'s, so
     `git@hagane.example.com:acme/widgets.git` is `acme/widgets`. Set
     `HAGANE_REPO=owner/repo` when no remote is on Hagane's host.
   - **A private CA:** for a certificate from one, add
     `"HAGANE_CA_FILE": "/path/to/ca.crt"`. The client then trusts that CA
     as well as the system roots.

3. **Restart the session.** The client indexes the checked-out commit, then
   follows every commit, checkout, merge and rebase.

## Answering for unpushed work

Before each `find_graph_nodes` or `get_graph_source`, the client asks Hagane
which commit its graph of the branch reflects (`listGraphBranches`, cached
for ten seconds). When that isn't the checked-out commit, the call is
answered from the local index. That covers:

- a commit not pushed yet;
- a push Hagane hasn't built yet;
- a branch Hagane has no graph of;
- Hagane being unreachable.

A local answer has the same shape as Hagane's (`GraphNodeList`,
`GraphSource`), starts with a `notice` saying where it came from, and its MCP
`_meta` says `codeboard/served-by: client`. Hub scores and communities need
the whole graph's analytics, so a local answer leaves them out. Degree is
counted from the extraction's edges, as Hagane counts it.

Every other tool is always forwarded, and so are these calls:

- calls naming another repository or branch, or arguments the index doesn't
  know;
- queries with no exact, prefix or substring match (Hagane's approximate
  matching answers those), and names more than one node has;
- source of files that are binary, over 4 MiB, or not UTF-8.

Snapshots live in `$XDG_CACHE_HOME/codeboard/graphs/` (or your platform's
cache directory). The newest four per repository are kept, and worktrees of
one repository share them. `HAGANE_CLIENT_LOCAL_GRAPH=off` turns the index
off, and then every call is forwarded.

The local MCP tool `codeboard_index_status` reports three things: the
checked-out commit, the commit Hagane's graph reflects, and whether the
index answers.

## One daemon for every session

With several sessions open, a per-user **client daemon** serves them all
([decision](../decisions/client-daemon.md)). It runs one index per worktree
and shares connections and tool lists.

- **Setup:** `codeboard-shim` in `.mcp.json`, as above. It finds `codeboard`
  next to itself or on `PATH`; use `--codeboard` or `CODEBOARD_BIN` to choose
  another. It starts the daemon the first time. `codeboard client shim` does
  the same from the main binary.
- **Index with no session open:** `codeboard client daemon add [DIR]` puts
  a worktree on the watch list, with your current `HAGANE_*` settings.
  `remove`, `list` and `status` manage it. The list lives in
  `~/.config/codeboard/client.json`, mode 0600 when it holds a token.
- **Run it as a service:** use `deploy/client/codeboard-client-daemon.service`
  (a systemd user unit) or `deploy/client/io.codeboard.client-daemon.plist`
  (launchd). A shim-started daemon exits 30 minutes after its last session
  when the watch list is empty, and logs to `~/.cache/codeboard/daemon.log`.
- **Defaults:** the daemon's environment, or the config file's `"env"`, can
  hold `HAGANE_URL`, `HAGANE_TOKEN`, `HAGANE_CA_FILE`, `HAGANE_CLIENT_REPORT`
  and `HAGANE_CLIENT_LOCAL_GRAPH`. A session that leaves one out uses the
  default. `HAGANE_REPO` and the host's session id are never defaulted.
- **Turning it off:** with `CODEBOARD_CLIENT_DAEMON=off`, the shim runs
  `codeboard client run` itself. It does the same when the daemon can't be
  used, and logs why.

The daemon's socket is in a 0700 directory (`$XDG_RUNTIME_DIR/codeboard` on
Linux), and the daemon checks every connection's uid. Only your own
processes reach it.

## Commands

| Command | Does |
| --- | --- |
| `codeboard client run` | MCP on stdio, forwarding to Hagane, plus the local index (for `.mcp.json`) |
| `codeboard-shim` | `client run`, served by your client daemon (for `.mcp.json`) |
| `codeboard client mcp` | MCP on stdio only: every call forwarded |
| `codeboard client daemon [add\|remove\|list\|status\|stop]` | Run or manage the client daemon |
| `codeboard client report [-o FILE\|-]` | Write the branch's graph report from Hagane to `GRAPH_REPORT.md` |
| `codeboard client check [--base BRANCH] [--head BRANCH] [--min-level L] [--category LIST] [--json]` | Fail CI only on new rule violations and findings a branch adds against its base. Exits 1 when one blocks, 2 when the check can't run |
| `codeboard client findings upload --sarif FILE` | Upload CI's SARIF to Hagane for the branch |
| `codeboard client findings analyze [--upload]` | Run the client's own analysers at the checked-out commit |
| `codeboard client rules check` | Check `.codeboard/rules` locally (sends nothing) |
| `codeboard client diagram --base REV` | Draw a change's modules and rules as Mermaid or SVG (sends nothing) |
| `codeboard client hook-guard`, `install-hooks`, `install-instructions` | Graph hints for agents (below) |

## Document sections

`doc_section` returns one Markdown section's text, subsections included, read
from this checkout. You can name it three ways:
- its graph key, such as `docs/guide.md::setup`;
- its heading title;
- a whole document.

## GRAPH_REPORT.md

`codeboard client report` writes the branch's graph report to
`GRAPH_REPORT.md` at the repository root, as Hagane built it from the last
push (`getGraphReport` with `markdown`). `-o FILE` writes elsewhere and `-`
prints it. While Hagane is still computing hubs and communities, it waits up
to `--wait` (default 1m); after that, the report says they're pending.

`report = docs/GRAPH_REPORT.md` in `.codeboard/config` picks the default
path. The path must be relative, inside the repository, end in `.md`, and
not be under `.git`. The file is replaced atomically and left alone when
unchanged. A symlink at the path is refused, and so is an existing file that
isn't a graph report.

## Findings

`codeboard client findings upload --sarif FILE [--ref BRANCH]` sends the
SARIF your CI's analysers write (gosec, semgrep, CodeQL, checkov) to
`uploadGraphFindings`. It merges every file's runs into one upload. Hagane
places each finding in the declaration of the branch's graph it falls in, so
the branch needs a graph. Each tool's upload replaces its earlier findings on
the branch, and says what it introduced and fixed.

- **Who can upload:** findings can name weaknesses not yet fixed, so both
  reading and uploading take write on the repository (`repo.findings.read`,
  `repo.findings.write`).
- **From Actions:** a job gets them with
  `permissions: {security-events: write}`. A run that can't write, such as a
  fork's pull request, gets neither.
- **Agents can't upload,** because reviews rely on findings.

`codeboard client findings analyze` runs the client's own analysers on the
checked-out commit and prints what they find:
- go vet's and gopls's passes;
- security rules for Go and, on tree-sitter syntax, other languages.

`--upload` sends the findings to Hagane as the `codeboard-go` tool and the
others. Types from third-party Go modules are read from your module cache
(`HAGANE_CLIENT_ANALYZE_DEPS=off` stops that), and nothing is downloaded.

## Graph hints before reads and searches

`codeboard client hook-guard` is a Claude Code hook. It steers the agent to
the code graph before it reads or searches files one by one. Install it with:

```sh
codeboard client install-hooks            # .claude/settings.local.json
codeboard client install-hooks --shared   # .claude/settings.json, for the team
codeboard client install-hooks --user     # ~/.claude/settings.json, every repository
```

- **When it speaks:** before a Read, Glob, Grep, or a Bash `grep`, `rg`,
  `find`, `cat`, `head`, `sed -n`, `wc`, `awk` and the like, on files in the
  indexed commit. It suggests the graph call that answers the same need.
- **When it stays quiet:** at most five times a session. It also stays quiet:
  - within 30 minutes of the session using a graph tool;
  - without an index;
  - outside the repository.
- **`--strict`:** it denies the session's first Read or Grep of a file in
  the graph, once. It also refuses shell reads of committed files whose
  working copy is unchanged, pointing at `get_graph_source`.
- **Earlier hooks:** installing again removes the signals hook earlier
  clients added. Hagane has no signals.

Other agents (Codex, Cursor, Gemini CLI, OpenCode and others) read
`AGENTS.md` instead: `codeboard client install-instructions` adds the same
advice as a section of it.

## Troubleshooting

- **`HAGANE_TOKEN is not set`:** the MCP client didn't pass your environment
  through. Check the `env` block.
- **`no git remote is on HOST; set HAGANE_REPO=owner/repo`:** none of the
  checkout's remotes is on `HAGANE_URL`'s host.
- **Graph tools say `graph_not_built`:** Hagane has no graph of the branch
  yet, because graphs are built after a push. `find_graph_nodes` and
  `get_graph_source` still answer from the local index.
- **Logs:** they go to stderr (the MCP client's server log); stdout carries
  MCP. Sessions the daemon serves log to its log instead.
