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

## Commands

| Command | Does |
| --- | --- |
| `codeboard client run` | MCP on stdio plus commit sync (for `.mcp.json`) |
| `codeboard client sync` | Sync the checked-out commit once and print the outcome |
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

The client calls GitHub itself; the Codeboard server only receives the
branch names and paths, never the token.

## Graph hints before reads and searches

`codeboard client hook-guard` is a Claude Code hook that steers the agent to
the code graph before it reads or searches files one by one, as graphify's
hooks do. Install it for yourself with:

```sh
codeboard client install-hooks            # .claude/settings.local.json
codeboard client install-hooks --shared   # .claude/settings.json, for the team
```

- **When it speaks:** before a Read, Glob, Grep, or a Bash `grep`, `rg`,
  `find`, `cat`, `head`, `sed -n` and similar, on files in the synced graph.
  It suggests the call that answers the same need, e.g.
  `graph_node {"node":"internal/x.go"}` before reading that file, or
  `graph_find {"query":"Ingest"}` before grepping for `Ingest`.
- **When it stays quiet:** at most five times a session; never within 30
  minutes of the session using a graph tool (the local MCP server records
  that); never without a synced graph or outside the repository. After a
  context compaction it reminds the agent once and starts the count again.
- **`--strict`** denies the session's first Read or Grep of a file in the
  graph, once, while the graph matches HEAD. Bash and Glob are never
  denied.
- **It only reads local files** (what `codeboard client run` last synced)
  and fails open: any problem means it adds nothing. `--signals` also adds
  the signals hook above.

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
  MCP.
