# The Codeboard client in a coding session

`codeboard client run` runs beside a coding agent, in its repository. It does
two things:

- **Keeps the code graph current:** each commit's code graph goes to the
  Codeboard server, so the team's `graph_*` tools stay current.
- **Serves Codeboard's tools locally:** it runs an MCP server on stdio that
  forwards to the server. Graph and memory tools then default to this
  repository and branch.

Design and guarantees: [the client decision](../decisions/client.md).

## Setup

1. **Get a token.** It needs writer on the scope that owns the repository
   (`codeboard token create`, or the portal). Keep it in your environment,
   never in a committed file:

   ```bash
   export CODEBOARD_TOKEN='<token>'
   ```

2. **Add the client to the repository's `.mcp.json`.** Use the server's URL
   and the owning scope. The token is passed through from your environment.

   ```json
   {
     "mcpServers": {
       "codeboard": {
         "type": "stdio",
         "command": "codeboard",
         "args": ["client", "run"],
         "env": {
           "CODEBOARD_SERVER": "https://codeboard.example.com",
           "CODEBOARD_SCOPE": "acme/platform/payments",
           "CODEBOARD_TOKEN": "${CODEBOARD_TOKEN}"
         }
       }
     }
   }
   ```

   For a server whose certificate comes from a private CA (such as
   `deploy/lan`'s), add `"CODEBOARD_CA_FILE": "/path/to/codeboard-ca.crt"`.
   The client then trusts that CA as well as the system roots, without a
   system-wide change.

   `CODEBOARD_REPO` names the repository on the server. It defaults to the
   repository directory's name, so set it when teammates' checkouts are named
   differently.

3. **Restart the session.** On start the client syncs the checked-out commit
   (a full extraction the first time) and then follows every commit,
   checkout, merge and rebase.

## One daemon for every session

With several sessions open, each `client run` is a process with its own
watcher, connection and tool listing, and graphs sync only while a session
is open. A per-user **client daemon** serves them all instead
([decision](../decisions/client-daemon.md)):

- **Setup:** use `codeboard-shim` (built beside `codeboard` by `make build`)
  in place of `codeboard client run` in `.mcp.json`. The `env` block stays
  as it is:

  ```json
  "command": "codeboard-shim",
  "args": []
  ```

  The shim finds `codeboard` next to itself or on `PATH` (`--codeboard` or
  `CODEBOARD_BIN` to choose another) and starts the daemon the first time.
  `codeboard client shim` does the same from the main binary, at about
  9 MiB more per session.
- **What it costs:** on this repository's measurement (ten sessions in one
  worktree, 40 files), sessions used 76 MiB in all instead of 180 MiB, a
  commit woke one watcher instead of ten, and sessions after the first were
  ready in about 11 ms, from cached tool lists.
- **Sync with no session open:** `codeboard client daemon add [DIR]` puts
  a worktree on the daemon's watch list, with your current `CODEBOARD_*`
  settings. `remove`, `list` and `status` manage it. The list lives in
  `~/.config/codeboard/client.json` (mode 0600 when it holds a token).
- **Run it as a service** so the watch list survives logouts and reboots:
  `deploy/client/codeboard-client-daemon.service` (systemd user unit; logs
  in the journal) or `deploy/client/io.codeboard.client-daemon.plist`
  (launchd). A shim-started daemon instead exits 30 minutes after its last
  session when the watch list is empty, and logs to
  `~/.cache/codeboard/daemon.log`.
- **Defaults:** the daemon's environment or the config file's `"env"` can
  hold `CODEBOARD_SERVER`, `CODEBOARD_SCOPE`, `CODEBOARD_TOKEN`,
  `CODEBOARD_CA_FILE` and the GitHub variables. Sessions that leave one out
  use the default, so `.mcp.json` need not carry a token.
- **Upgrades:** a shim from a newer `codeboard` replaces an idle daemon.
  When other sessions are attached, that session runs in process and the
  daemon exits after its last session ends.
- **Turning it off:** `CODEBOARD_CLIENT_DAEMON=off` makes the shim run
  `codeboard client run` itself. It does the same when the daemon cannot be
  used, and logs why.

The daemon's socket is in a 0700 directory (`$XDG_RUNTIME_DIR/codeboard`
on Linux) and checks every connection's uid, so only your own processes
reach it. A daemon crash ends every session's Codeboard tools at once;
reconnect them (`/mcp` in Claude Code) to start a new one.

## Commands

| Command | Does |
| --- | --- |
| `codeboard client run` | MCP on stdio plus commit sync (for `.mcp.json`) |
| `codeboard-shim` | `client run`, served by your client daemon (for `.mcp.json`) |
| `codeboard client shim` | The same from the main binary |
| `codeboard client daemon` | Run the client daemon in the foreground (`--linger`, `--supervised`, `--log`) |
| `codeboard client daemon add\|remove [DIR]` | Put a worktree on, or take it off, the daemon's watch list |
| `codeboard client daemon list\|status\|stop` | The watch list; sessions and watchers; drain and exit |
| `codeboard client sync` | Sync the checked-out commit once and print the outcome |
| `codeboard client report [-o FILE\|-]` | Write the branch's graph report to `GRAPH_REPORT.md` (see below) |
| `codeboard client check [--base BRANCH] [--head BRANCH] [--min-level L] [--category LIST] [--hotspots-block] [--json]` | Fail CI only on problems a synced branch adds against its base: new rule violations, findings and (with `--hotspots-block`) hotspots. Exit 1 when one blocks, 2 when the check cannot run |
| `codeboard client diagram --base REV [--rev REV] [--format mermaid\|svg]` | Draw a change's modules, dependencies and broken or fixed rules as Mermaid or SVG (see "Pull requests"); sends nothing |
| `codeboard client watch` | Commit sync only, in the foreground |
| `codeboard client mcp` | MCP on stdio only |
| `codeboard client agents list [--all]` | List your agents and their live sessions |
| `codeboard client agents retire AGENT_ID` | Retire one of your agents for good |
| `codeboard client agents enroll --name NAME [--scope PATH]` | Create a CI pipeline's agent and print its credential once |
| `codeboard client agents rotate` | Replace the credential in `CODEBOARD_AGENT_TOKEN` |
| `codeboard graph extract [--json]` | Extract locally and print it; sends nothing |

## Agents

`run`, `watch` and `mcp` act as this worktree's **agent**, with a handle
such as `@dan/codeboard-9f3a1c2e` (see `docs/decisions/client-identity.md`).

- **First start in a worktree:** the client registers a new agent. It keeps
  the agent's credential in a 0600 file in your cache directory
  (`~/.cache/codeboard/agents` on Linux).
- **Sessions:** every session in the same worktree shares that agent, each
  as its own session. A linked worktree is a separate agent.
- **What the server records:** your forwarded tool calls carry the agent,
  so revisions record its handle.
- **Refused agent:** if the server refuses the stored agent (it was
  retired), the client registers a new one and logs it. It never carries on
  under the old one.
- **Sleep and restarts:** heartbeats keep the session live. After a long
  sleep the session has ended, and the client starts a new one.
- **Environment:**
  - `CODEBOARD_AGENT_NAME` names a new agent. The default is the repository
    name.
  - `CODEBOARD_AGENT_EPHEMERAL=1` registers a one-off agent, retired at exit.
  - `CODEBOARD_AGENT_TOKEN` is an enrolled CI agent's credential. It is
    never written to disk, and if the server refuses it, the client stops
    instead of creating an agent.

**For CI**, enrol one agent per pipeline with the pipeline's service token,
and store the printed credential as the pipeline's `CODEBOARD_AGENT_TOKEN`
secret:

```sh
CODEBOARD_TOKEN=<service token> codeboard client agents enroll --name deploy --scope acme/platform
```

## Signals

Agents send each other short messages with the MCP tools `signal_send`,
`signal_inbox` and `signal_ack`. `agent_list` shows who is present in a
scope.

- **Receiving:** while `codeboard client run` (or `watch` or `mcp`) runs,
  it keeps a stream open and queues incoming signals locally.
- **Hook:** to have them appear in the session without asking, add the
  hook to the project's `.claude/settings.json`:

  ```json
  {
    "hooks": {
      "UserPromptSubmit": [{ "hooks": [{ "type": "command", "command": "codeboard client hook" }] }]
    }
  }
  ```

  Add the same entry under `PostToolUse` to see signals between tool calls
  as well.
- **Which session sees what:** the hook shows each signal once per
  session, marked as untrusted data.
  - It matches its session by Claude Code's session id.
  - After `/clear`, with only one session in the worktree, it adopts that
    session.
  - With several sessions and no match, it shows only signals addressed to
    the agent rather than to one session. Those still reach
    `signal_inbox`.
- **Rules:**
  - Sending needs writer on the scope.
  - Only agents present in the scope receive.
  - A signal stays in an inbox for 7 days, unless acknowledged first.

## Document sections

`doc_section` returns one Markdown section's text, subsections included,
read from this checkout: by its graph key (`docs/guide.md::setup`, as
`graph_find` and `graph_node` list sections), by heading title, or a
whole document. The server never holds document text, so the local MCP
server reads it.

## Answering lookups locally

With `CODEBOARD_CLIENT_LOCAL_GRAPH=on` (off by default), the session
answers `graph_find` and `graph_source` for this worktree's graph itself
instead of asking the server (`docs/decisions/client-graph-index.md`).
After each sync it writes a snapshot of the commit's graph from its own
extraction to `$XDG_CACHE_HOME/codeboard/graphs/` (or your platform's cache
directory), then fetches the fields only the server computes: degree, hub
score and community. From then on a local answer is the server's, the
same nodes in the same order and the same source text, and its MCP
`_meta` says `codeboard/served-by: client`.

It answers only what it can answer exactly, and forwards the rest:

- calls naming another scope, repository or branch, or `dependency`;
- calls before the snapshot and statistics for the checked-out commit
  are ready, and after a commit until the next sync has caught up;
- statistics older than ten minutes, which are fetched again meanwhile;
- `graph_find` queries with no exact, prefix or substring match (the
  server's approximate matching answers those), and names more than one
  node has in `graph_source` (the server lists the candidates);
- source of files that are binary, over 1 MiB, excluded by
  `.codeboard/source-ignore` or `CODEBOARD_CLIENT_SOURCE=off`, or whose
  redacted text differs from the server's copy.

Local `graph_source` works whatever the scope's source mode: the text comes
from your own checkout at the synced commit, redacted as for uploads, and
never leaves the machine. `codeboard_sync_status` reports the index under
`local_graph`.

## GRAPH_REPORT.md

An agent can do the same with the local MCP tool `codeboard_report`: it
syncs the checked-out commit, then writes its report to the repository's
report path (or `file`, a `.md` path inside the repository), waiting up to
`wait_seconds` (default 60) for pending analytics. Like the command, it
needs no opt-in and never overwrites a file that is not a graph report.

`codeboard client report` writes the checked-out branch's graph report
(what `graph_report` returns as Markdown: size, hubs, hotspots,
communities, surprising connections, questions to ask) to `GRAPH_REPORT.md` at the
repository root, as graphify does. `-o FILE` writes elsewhere and `-`
prints it. If the server is still computing hubs and communities, it
waits up to `--wait` (default 1m), and otherwise the report says so.

To keep the file current after every sync, opt the repository in, in
`.codeboard/config`:

```
report = on
```

`report = docs/GRAPH_REPORT.md` picks another path: relative, inside the
repository, ending in `.md`, not under `.git`. Syncs never write a report
otherwise, and `CODEBOARD_CLIENT_REPORT=off` stops them for you whatever
the repository says. The file is replaced atomically and left alone when
unchanged; a symlink at the path, or an existing file that is not a graph
report, is refused. The report names its commit, so if you commit it, it
lags one commit behind; listing it in `.gitignore` is usually better.

## Findings

`codeboard client findings upload --sarif FILE [--ref BRANCH]` sends the
SARIF your CI's analysers write (gosec, semgrep, CodeQL, checkov) for the
branch, so `graph_findings`, `graph_node`, `graph_affected`,
`graph_report` and `graph_diff` show them to writers of the scope
(`docs/decisions/code-graph-findings.md`). Each tool's upload replaces
its earlier findings on the branch, and says what it introduced and
fixed. Style findings are kept only where a maintainer turned them on
for the scope.

The client also has analysers of its own. For Go: 33 of go vet's and
gopls's passes (printf, copylocks, lostcancel, errorsas, nilness and
others; types from third-party modules are unknown, so what touches them
is not reported) and three security rules (TLS certificate verification
turned off, and SQL or a shell script built from non-constant values).
For Python, JavaScript and TypeScript, Java, Kotlin, C#, Rust and shell
scripts: security rules on tree-sitter syntax (TLS verification turned
off, SQL or shell commands built from non-constant values, `eval` of
non-constant code, unsafe deserialisation in Python, and `curl | sh` in
shell scripts). Over the graph: those findings again when a route, rpc,
OpenAPI operation or MCP tool reaches them, with the call chain; SQL
written by hand that a request reaches, in repositories that use sqlc;
and secret-named variables that deployment configuration sets but no
code reads. Types from third-party Go modules are read from your Go
module cache when it holds the version `go.sum` pins
(`CODEBOARD_CLIENT_ANALYZE_DEPS=off` stops that); nothing is downloaded.
`codeboard client findings analyze` prints what they find at the
checked-out commit, and `--upload` sends it as the `codeboard-go`,
`codeboard-source` and `codeboard-graph` tools. To analyse after every sync that ingests a
commit, opt the repository in, in `.codeboard/config`:

```
analyze = on
```

`CODEBOARD_CLIENT_ANALYZE=off` stops it for you whatever the repository
says. `//nolint`, `//nolint:<rule>` and, for the security rules,
`#nosec` on the finding's line mark it suppressed; in other languages
`nosec`, `NOSONAR`, `noqa`, `eslint-disable-line` and `pylint: disable=`
work too, with the rule's id or the other linter's name for it. Test and
generated files are left out of the security rules, and generated files
out of all.

## Decision records as memory proposals

When a maintainer of the scope turns imports on, and the scope's source
mode is `full`, each sync of the default branch that ingests a commit also
turns the repository's decision records into `decision` memories
(`docs/decisions/decision-record-memories.md`). A memory's title is the
record's first heading. Its content is the `Status:` paragraph and the
`Decision` section, and its rationale is the `Context` section. Each memory
cites the portal's page for the file. Imports are made as you, start
`cited` like any memory with a source, and wait in the review queue. A
change to the imported text sends an approved memory back for review. A
change elsewhere in the file does not. Renamed records keep their memory.
A deleted record keeps its memory and loses only the link. A record whose
status says `superseded by other.md` supersedes the other record's memory
if you maintain the scope. Otherwise it waits in the review queue for a
maintainer.

The records are `docs/decisions/*.md` and `docs/adr/**/*.md` unless
`.codeboard/config` says otherwise:

```
decisions = ["docs/decisions/*.md", "rfcs/**/*.md"]
decisions-branch = release
```

`decisions = off` imports nothing. `decisions-branch` names the branch
whose records count; the default is what `origin/HEAD` points at, else
`main` or `master`. `.codeboard/source-ignore` applies, and files under
`memories/` (the git mirror's layout) are never imported.
`CODEBOARD_CLIENT_DECISIONS=off` stops imports for you whatever the
repository and scope say. A sync imports only records whose file changed.
After imports are turned on, an agent can import every record of the
checked-out commit with the local MCP tool `codeboard_import_decisions`
(it syncs first and needs no new commit), or you can run
`codeboard client sync --force`. The tool only imports: when imports are
off it says why, and turning them on stays with a maintainer, in the
portal's scope page.

## Pull requests

With a GitHub token in `GH_TOKEN` or `GITHUB_TOKEN` (for example
`export GH_TOKEN=$(gh auth token)`) and an `origin` on GitHub, the local
MCP server adds three tools; without them they are not offered.
`GITHUB_API_URL` points at GitHub Enterprise.

- **`pr_list`:** open pull requests against a base branch (default: the
  repository's default branch), worst status first: `CI-FAIL`,
  `CHANGES-REQ`, `DRAFT`, `STALE`, `PENDING`, `APPROVED`, `READY`.
- **`pr_impact`:** one pull request's CI and review state, and from the
  code graph what it changes, what depends on that, which test files to
  run and the communities touched. It is exact when someone has synced
  the pull request's branch, and by file otherwise.
- **`pr_triage`:** the pull requests worth reviewing, each with its
  impact, ranked by status, then blast radius, then age.

`pr_impact` and `pr_triage` take `diagram: true` to add each pull
request's architecture: the modules and dependencies it adds, removes or
changes, the `.codeboard/rules` violations it introduces or fixes, and a
Mermaid diagram of them for a review comment. The server draws branches
that have been synced to it. For other branches, `architecture_error`
gives the command that draws the diagram locally. The tools only read;
they post nothing to GitHub.

The client calls GitHub itself; the Codeboard server only receives the
branch names and paths, never the token.

To show a pull request's architectural change in its comment, draw it as
Mermaid, which GitHub and GitLab render:

```sh
codeboard client diagram --base origin/main > diagram.mmd
```

The diagram shows the modules the change adds, removes or changes, the
dependencies between modules it adds (thick) or removes (dashed), and the
`.codeboard/rules` violations it introduces or fixes, labelled on their
import chains. It extracts both trees locally, so CI needs no server, and
the same change always gives the same text. Wrap it in a ```` ```mermaid ````
block in the comment. `--format svg` draws the same diagram as a
standalone SVG, laid out with importers left of what they import, for
places that do not render Mermaid. For two branches already synced,
`graph_diff` with `diagram: mermaid` or `diagram: svg` returns the same
diagram from the server (`docs/decisions/module-diff-diagram.md`).

## Prompts

The server's MCP prompts reach the session through `codeboard client run`,
which mirrors them as it mirrors tools and resources. Claude Code lists
them as `/mcp__codeboard__<name>` commands. Each asks the agent the
question with the tool calls that answer it:

| Prompt | Arguments | Asks for |
| --- | --- | --- |
| `before-change` | `node` | dependents, tests, co-changing files, documents and rules, from `graph_affected` and `graph_node` |
| `review-branch` | `branch`, `base` | `graph_impact` with the rules introduced and fixed, and the module diagram from `graph_diff` |
| `orient` | none | a tour from `graph_report` and its two largest communities |
| `check-rules` | `ref`, `baseline` | `graph_rules`, each violation's import chain, and a fix for each |
| `upgrade` | `dependency`, `version` | `graph_advisories`, `graph_upgrade_impact` and the tests to run |
| `why-linked` | `from`, `to` | a call chain (`graph_lookup`) or a path with the edge kinds that answer it (`graph_path`) |

## Graph hints before reads and searches

`codeboard client hook-guard` is a Claude Code hook that steers the agent to
the code graph before it reads or searches files one by one, as graphify's
hooks do. Install it for yourself with:

```sh
codeboard client install-hooks            # .claude/settings.local.json
codeboard client install-hooks --shared   # .claude/settings.json, for the team
codeboard client install-hooks --user     # ~/.claude/settings.json, every repository
```

With `--user` the hooks run in every repository and stay quiet in those
without a synced graph. Install them in one place only; otherwise each
tool call runs the guard twice.

- **When it speaks:** before a Read, Glob, Grep, or a Bash `grep`, `rg`,
  `find`, `cat`, `head`, `sed -n`, `wc`, `awk` and similar, on files in the
  synced graph.
  It suggests the call that answers the same need, e.g.
  `graph_node {"node":"internal/x.go"}` before reading that file, or
  `graph_find {"query":"Ingest"}` before grepping for `Ingest`.
- **When it stays quiet:** at most five times a session; never within 30
  minutes of the session using a graph tool (the local MCP server records
  that); never without a synced graph or outside the repository. After a
  context compaction it reminds the agent once and starts the count again.
- **`--strict`** denies the session's first Read or Grep of a file in the
  graph, once, while the graph matches HEAD. It also refuses every shell
  read (`cat`, `sed -n`, `head`, `tail`, `wc`, `awk`) of a file in the
  graph whose working copy is unchanged from HEAD, pointing at
  `graph_source`, which returns that exact text; files with uncommitted
  changes go through. Glob is never denied, and Read stays open for
  what the graph cannot serve.
- **It only reads local files** (what `codeboard client run` last synced)
  and fails open: any problem means it adds nothing. `--signals` also adds
  the signals hook above.
- **The daemon answers it when it can.** When `codeboard-shim` sits next to
  `codeboard`, `install-hooks` writes `codeboard-shim hook-guard` as the
  hook command (unless you pass `--command`). The shim asks the running
  client daemon, which keeps the repository and graph status warm: about
  3 ms a tool call instead of 17 ms. With no daemon running it runs
  `codeboard client hook-guard` itself, so nothing changes but the time.
  A hook never starts the daemon. See
  `docs/decisions/hook-guard-daemon.md`.

Other agents (Codex, Cursor, Gemini CLI, OpenCode, Amp, GitHub Copilot and
others) take no Codeboard hooks but read `AGENTS.md`. Give them the same
advice as a section of that file:

```sh
codeboard client install-instructions                 # AGENTS.md (or AGENT.md)
codeboard client install-instructions --file GEMINI.md
```

The section sits between `<!-- codeboard:begin -->` and
`<!-- codeboard:end -->`; running the command again replaces it and keeps
the rest of the file, saving the previous one as `.bak`. Commit it for
the team. The agent still needs the Codeboard MCP server
(`codeboard client run`) configured in its own MCP settings.

## What gets sent

- **Only committed code.** That's the checked-out commit's tree: never
  uncommitted edits, untracked or ignored files.
- **Only changes after the first sync.** Each later sync sends just the
  files whose extracted declarations changed.
- **Never detached `HEAD`.** Check out a branch to sync.
- **Never a newer graph from a teammate.** If a teammate's newer or rebased
  push already updated the branch's graph, the client leaves it alone until
  you have fetched past it. `codeboard_sync_status` (an MCP tool) and
  `codeboard client sync` report why.
- **On demand, from the agent.** The MCP tool `codeboard_sync` syncs now:
  this worktree, or another local repository given by `path` (named for its
  directory, or `repo`). `force: true` sends the whole commit again even when
  the server has it, for example after upgrading the client's extractor.
- **Source files, only where the scope stores source.** In a scope whose
  source mode is `full` (MCP `source_policy` says which), each sync also
  uploads the extracted text files the server does not have yet, after
  replacing anything that looks like a credential with `[redacted]`
  (lines and offsets stay put). Files over 1 MiB, binary files and paths
  you exclude are never sent. To exclude:
  - everything, from this machine: `CODEBOARD_CLIENT_SOURCE=off`, or
    `source = off` in the repository's `.codeboard/config`;
  - some paths: list them in `.codeboard/source-ignore` (gitignore syntax).

  A scope cannot make a client send what these exclude.

## Troubleshooting

- **`CODEBOARD_TOKEN is not set`:** the MCP client did not pass your
  environment through; check the `env` block.
- **Sync skipped, "not an ancestor":** fetch and check out the latest commit
  of the branch.
- **"registering a new agent" in the log:** the stored agent was retired
  or its credential rotated elsewhere. The new agent has a new handle.
- **`CODEBOARD_AGENT_TOKEN was refused`:** the enrolled agent was retired,
  or its credential was rotated. Enrol again and update the secret.
- **Logs:** they go to stderr (the MCP client's server log); stdout carries
  MCP. Sessions served by the daemon log to its log instead: the journal for
  the systemd unit, `~/.cache/codeboard/daemon.log` for one a shim started.
  Each line carries the session and worktree.
- **"client daemon unavailable; running in process":** the shim could not
  use the daemon and ran `client run` itself; the reason follows. The
  daemon's log says more.
- **The daemon is still the old binary after an upgrade:** it is replaced
  when a newer shim finds it idle. A daemon serving only its watch list is
  replaced at the next session, or with `codeboard client daemon stop`
  (`systemctl --user restart codeboard-client-daemon` for the unit).
