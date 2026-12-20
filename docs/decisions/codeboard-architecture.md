# Codeboard architecture

Status: accepted direction, 2026-11-26. Nothing below is implemented yet.

Codeboard is a Voucher Security fork of Team Memory (module
`vouchersecurity.com/codeboard`, no remote yet). It keeps Team Memory's
versioned, scoped, RLS-protected shared memory and adds four things:

1. A **code knowledge graph**, modelled on graphify.
2. A **client** that runs alongside each coding session.
3. **Signals**: messages between agents.
4. **Todos**: shared work items.

## Shape: server and client in one binary

- `codeboard serve`: the existing Team Memory server. It is the source of truth
  in PostgreSQL 18 with pgvector and pgGraph.
- `codeboard client`: one process per coding session or working tree.
  - Watches `.git` with fsnotify (HEAD, refs, packed-refs, logs/HEAD). On a
    commit, checkout, merge or rebase, it re-extracts only the changed files and
    sends the graph change to the server, keyed by repo and commit.
  - Serves a **local stdio MCP** server to the agent. It combines memory, graph,
    signal and todo tools, and forwards calls to the server with the user's
    token.
  - Holds a live connection to receive signals and queues them locally for the
    hook and the inbox tool (see Signals).
- There is **no FUSE mount**. "Listening for commits" means watching `.git`.

## Code graph

- **Extractor: native Go port of graphify.** It ships in the static client
  binary, with no Python dependency and no cgo. Go uses `go/parser` and
  `go/types`. Python, TypeScript/JavaScript, Rust, Swift, C and C++ use tree-sitter grammars
  compiled to WebAssembly and run by wazero
  (`docs/decisions/tree-sitter-runtime.md`, `code-extraction.md`). graphify
  (`Graphify-Labs/graphify`, Apache-2.0) is the reference for the node and edge
  model:
  - Nodes: files, symbols, rationale comments.
  - Edges: `calls`, `imports`, `inherits`, `mixes_in`, `references`.
  - Each edge carries a provenance tag: `EXTRACTED`, `INFERRED` or
    `AMBIGUOUS`.
  - Cross-file resolution follows graphify.
  - Use graphify's test corpus as golden data where practical.
- **Storage: plain tables queried through pgGraph.** pgGraph is the
  `evokoa/pggraph` extension, loaded with `CREATE EXTENSION graph`, and runs
  alongside pgvector.
  - Schema: `docs/decisions/code-graph-schema.md` (migrations `00010` and
    `00011`). One node table (files are nodes too) and one edge table, with
    opaque UUID keys.
  - Edges are registered with `graph.add_edge(..., bidirectional := false)`.
    Confidence is an integer weight column (0-100), not part of the label.
  - Every graph table gets enabled, forced RLS by scope, like the other tenant
    tables. pgGraph's topology reads enforce the caller's RLS; adversarial
    tests in `integration/security/codegraph_test.go` cover this.
  - Each (repository, branch) has one graph that tracks the branch head.
    Ingests replace changed files' records and are logged per commit. Querying
    the graph as of an older commit is not supported.
- **Analytics pgGraph does not provide:**
  - Hub ranking (graphify's "god nodes") and community detection (Leiden).
  - These are computed in Go after ingest and stored as columns or tables.
    Degrees and communities are done
    (`docs/decisions/code-graph-communities.md`).
- **Planned MCP graph tools** (named after graphify's `serve.py`):
  `graph_query`, `graph_node`, `graph_neighbors`, `graph_path`,
  `graph_affected`, `graph_hubs`, `graph_community`, `graph_stats`.
  `graph_report` (graphify's `GRAPH_REPORT.md`) is also done
  (`docs/decisions/code-graph-report.md`).

### pgGraph caveats to design around

- **No prebuilt Linux package.** `deploy/postgres/Dockerfile` builds
  pgGraph 1.2.1 with pgrx (Rust 1.96, `cargo-pgrx 0.19.1`) and copies it into
  `pgvector/pgvector:0.8.7-pg18`. Both stages are Debian bookworm. The image
  preloads `graph` and does not include pg_cron. `compose.yaml` and CI use it.
- **Memory per backend.** Each backend loads its own copy of the graph, up to
  `graph.memory_limit_mb`, 2 GB by default. Cap the pgx pool size for graph
  queries.
- **Locking on builds.** Builds and vacuums lock the registered sources and fail
  fast with SQLSTATE 55P03. Run them after the ingest commit, from the worker,
  not inline in requests.
- **Superuser to install.** `graph.control` sets `superuser = true` and
  `trusted = false`. Migration `00009` runs `CREATE EXTENSION IF NOT EXISTS
  graph`. Where the migration role is not a superuser, a superuser creates the
  extension first.
- **Status functions leak counts.** `status()`, `edge_types()` and similar
  return physical totals that RLS does not filter. Do not expose them to
  non-admin roles.
- **Reader privileges (verified against 1.2.1).** Besides `USAGE` on schema
  `graph`, `EXECUTE` on the functions used, `SELECT` on the source tables and
  `graph.grant_graph('<graph>', '<role>', 'read')`, a non-owner reader needs
  `SELECT` on the internal catalog tables `graph._graphs`, `graph._sync_log`
  and `graph._sync_buffer`. The docs do not mention this.
- **Sync log leaks keys across tenants.** `_sync_log` and `_sync_buffer` hold
  the primary keys of changed rows in every registered table, and RLS does not
  filter them. Graph table primary keys must therefore be opaque (UUIDs or
  keyed hashes), never file paths or symbol names.
- **RLS holds for topology reads (verified).** In a smoke test, a reader whose
  policy hid one node got no traversal rows for it and no path through it.
  `graph.search` also returned nothing for the hidden row. Rows added after
  `graph.build()` appeared through trigger sync without a rebuild.
- **Not yet tested:**
  - What the build scan reads when the building role is subject to RLS. The
    smoke test built as a superuser.
  - Whether replicas can serve graph reads.

## Signals (agent-to-agent)

- Signals are messages addressed to one agent, a session, or a scope
  (broadcast). They are stored in a table with forced RLS and announced with
  `LISTEN/NOTIFY`.
- The client keeps the live connection and queues new signals locally. The
  connection is a Connect-RPC server stream (`SignalService.Subscribe`),
  resumable by cursor; see `docs/decisions/client-transport.md`.
- **Delivery:**
  - A Claude Code hook (UserPromptSubmit and/or PostToolUse) runs
    `codeboard client hook` and adds pending signals to the agent's context.
  - The MCP tools `signal_send`, `signal_inbox` and `signal_ack` read and
    manage them on demand.
- Signal content is untrusted data, never instructions. Use the same framing as
  memories.
- Implemented. Addressing, isolation and local delivery are in
  `docs/decisions/client-identity.md`, and the stream is in
  `docs/decisions/client-transport.md`.
- What each session is working on is status, not signals. Overlapping
  uncommitted edits get a targeted notice. Proposed in
  `docs/decisions/agent-status.md`.

## Todos

- Scoped work items stored on the server with RLS. Each has a status (open,
  claimed, done), an assignee (agent, session or principal), and optional links
  to graph nodes or memories.
- MCP tools: `todo_create`, `todo_list`, `todo_claim`, `todo_update`,
  `todo_complete`. Claims use optimistic concurrency like memory revisions, so
  two agents cannot take the same item.
- Implemented, with `todo_get` and todos that cite a rule violation, import
  cycle or hotspot and are checked against the graph on every read: see
  `docs/decisions/todos.md`.

## Open questions

- **Client identity:** settled in `docs/decisions/client-identity.md`.
  - Principals hold scope permissions.
  - Agents (one per worktree on a machine, or one per CI pipeline) get
    server-issued ids, `@person/agent-serial` handles and their own
    credentials, which keep inboxes private.
  - Sessions are one per client process.
- **Graph retention:** how many commits of graph history to keep per repo.
- **Portal:** what the portal shows for graph, todos and signals.
