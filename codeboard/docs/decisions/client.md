# Decision: the Codeboard client

Status: accepted, 2026-11-26. Code: `internal/client`. CLI:
`codeboard client run|sync|watch|mcp`.

The client runs beside each coding session, in the session's repository. It
does two jobs in one process:

1. **Keeps the repository's code graph on the server in step with commits.**
2. **Serves a local stdio MCP server** that forwards to the server's tools.

A session's `.mcp.json` launches `codeboard client run`; setup is in
[the client guide](../clients/codeboard-client.md).

## Decisions

- **Commits only, never the working tree.**
  - The client extracts the checked-out commit's git tree, through go-git and
    an `fs.FS` over the tree (`Repo.TreeFS`).
  - Uncommitted edits, untracked and ignored files never reach the shared
    graph. Symlinks and submodules are skipped.
- **Watching `.git`, not FUSE.**
  - fsnotify watches the git directory (`HEAD`, `packed-refs`) and `logs/`.
    Git appends to the `HEAD` reflog on every commit, checkout, merge, rebase
    and reset.
  - Events are debounced (750 ms) so a rebase syncs once. A 30 s poll is the
    backstop.
  - Linked worktrees are supported (their `.git` file is followed).
- **Incremental by diffing whole extractions.**
  - Extraction is deterministic, so the client keeps a hash of each file's
    extracted records for the last ingested commit (`State`, in the user's
    cache directory).
  - It sends only the files whose hash changed, plus removed paths, based on
    that commit.
  - Because the diff is between extractions rather than git diffs, it is
    correct across rebases, resets and branch switches on the same machine.
- **One graph per branch, and the server's head wins unless we're ahead.**
  On a conflict (an `ABORTED` ingest whose `IngestConflict` detail names the
  server's head; another client moved the graph):
  - **Same commit as ours:** adopt it without re-sending, since the output
    would be identical.
  - **The server's head is an ancestor of our commit:** send a full
    extraction on top of it.
  - **Unknown locally, or diverged** (a teammate's newer or rebased push not
    yet fetched): skip, rather than overwrite newer work. The next commit,
    after a fetch, catches up.
  - The server also reports a conflict when an incremental ingest comes from a
    different extractor version than the graph's, so mixed-version teams
    converge through full ingests.
- **Large commits are staged, not split into commits.**
  - Above 32 MiB per message, the client sends parts with
    `GraphService.StageIngest`, then one final `Ingest` that applies them
    all in a single transaction.
  - Readers never see half a commit, and edges between parts resolve
    (nodes first, then edges).
  - The server holds one part in memory at a time and keeps staged parts in
    `code_ingest_uploads` and `code_ingest_parts` (migration `00018`).
  - For scale: gRPC (938 Go files) extracts to about 44 MB of JSON, so a
    Kubernetes-sized repository needs a few dozen parts.
  - The per-ingest node and edge limits still bound one commit.
- **Detached `HEAD` is never synced.** All detached checkouts would share one
  graph.
- **One sync at a time per graph on a machine.** Several sessions in one
  repository each run a client; an OS file lock on the state file serializes
  their syncs. The loser of a race finds the work done and adopts it.
- **The MCP server is a thin proxy.**
  - At startup it lists the server's tools and re-registers them with their
    schemas. Calls are forwarded with the user's token, so the server still
    enforces every permission.
  - The proxy fills in `scope`, `repo` and `ref` (the current branch) when the
    agent leaves them out and the tool declares them. They nest: `repo` only
    within the default scope, `ref` only for the default repository, so a
    call naming another repository reaches that repository's own graph.
  - It adds `codeboard_sync_status`, which reports whether the graph has
    caught up with HEAD.
  - It adds `codeboard_sync`, which syncs now rather than on the next commit:
    this worktree through its watcher, or another local git repository by
    `path`, named for its directory unless `repo` says otherwise. In a daemon
    the sync runs in the daemon, with the session's credentials and agent.
    `force` re-extracts and sends the whole commit even when the server
    already has it (after an extractor change, or to re-check which source
    files the server lacks). It still never overwrites a newer or diverged
    graph, and it reads only committed files, as every sync does. Pointing
    it at another repository uploads that repository's graph, and in a
    `full` source scope its source, so it is not marked read-only and an
    agent host asks before running it unless the user allows it.
  - It forwards the server's resources too: the memory scope views
    (`memory://scopes/{+scope}/overview|decisions|conventions|recent`).
    For the repository's scope it also lists each view as a concrete
    resource, because agent hosts tend to show concrete resources rather
    than templates. Reads go to the server with the user's credentials, so
    hidden scopes stay hidden.
  - Logs go to stderr; stdout is MCP.
- **The credential is read from `CODEBOARD_TOKEN` only.** There is no flag,
  so the token stays out of shell history and process listings.

## Verified

`integration/client_test.go`, against a real repository driven with go-git
and the full server, covers:

- first (full) and repeat (no-op) syncs;
- an incremental commit and a deleted file;
- uncommitted files never ingested;
- a second machine adopting the existing graph;
- a stale machine not overwriting a newer graph, then catching up with a full
  extraction;
- detached `HEAD`;
- the watcher syncing a commit from git's file events alone;
- the MCP proxy defaulting arguments, keeping server-side authorization, and
  reporting sync status.

Run by hand with the real binaries on this repository:

- **Sync:** `codeboard client sync` sent commit `9497595` (154 files, 2,476
  nodes, 10,556 edges, none unresolved). The second run was a no-op.
- **MCP:** `codeboard client mcp` answered `graph_affected` and `graph_hubs`
  over stdio.

## Next

- **Todos.** The client side is the `todo_*` tools through the proxy, and
  claims made as the agent.
- **The hook in a real Claude Code session.** It is tested against
  recorded hook input, not yet inside Claude Code. That includes whether
  `/clear` or resume respawns the MCP server
  (`docs/decisions/client-identity.md`).

Done since this decision:

- **A per-user client daemon with stdio shims**
  (`docs/decisions/client-daemon.md`): `codeboard-shim` sessions share one
  daemon, with one watcher per worktree, a watch list that syncs with no
  session open, and cached tool lists. `client run` stays as the fallback.
- **Transport:** Connect-RPC (`docs/decisions/client-transport.md`).
- **Agent identity, signals and the hook:**
  `docs/decisions/client-identity.md`.
- **Staged ingests** for large commits.
- **Proxied resources.**
