# Decision: a local graph index in the client daemon

Status: step 2 built (2026-11-28), behind `CODEBOARD_CLIENT_LOCAL_GRAPH=on`;
steps 3 to 5 proposed. "As built: step 2" below records where the
implementation departs from this proposal. It extends phase 2.3 of
`code-lookups.md` ("serving from the client") from source to the graph
itself, and it changes how phase 3 records lookups.

Agents read committed code only through the graph tools
(`hook-guard --strict`), so every `graph_find`, `graph_source` and
`graph_node` call is a round trip to the server: TLS to the server,
`WithActorReadTx`, `resolveGraph`, and under forced RLS a scan of the
graph's nodes for any name lookup (`code-lookups.md`, "Where lookups
stand"). Most of these calls ask about the repository the session is
sitting in, at the commit it has checked out, which the daemon itself
extracted and uploaded.

## What the daemon already holds

- **The extracted graph.** `Syncer.extractAt` produces every file's
  nodes, edges and external references (`[]codegraph.File`) for the
  commit it syncs. Today the result is discarded after the upload.
- **The source.** The commit's tree through go-git (`Repo.TreeFS`), and
  per file the redacted SHA-256 under its git blob id (`blobRef`,
  `internal/client/source.go`), which `planSource` also writes to the
  file node as `attrs.blob`. That is the hash the server stores the blob
  under.
- **The session.** The daemon is per user (`client-daemon.md`) and knows
  each shim's session, worktree, branch and agent session id
  (`Identity`, `Guard`).

For this repository the graph is about 21k nodes (8k of them fields),
105k edges and 1,825 files (`graph_stats` at `10cd8fd`). A flat index of
it is tens of megabytes; a lookup in it takes microseconds.

## Decision

The daemon keeps a read-only index of each watched worktree's graph at
its synced commit, built from its own extraction, and answers the graph
tools from it when the answer would match the server's. Everything else
is forwarded as today. Every lookup, local or forwarded, is still
recorded and sent to the server.

### What is answered locally

Computable from the client's own extraction:

| tool | locally |
|---|---|
| `graph_find` | exact, prefix and substring tiers; fuzzy stays on the server (deferred, see "Resolved questions") |
| `graph_source`, `include_source` | yes, from the git blob (below) |
| `graph_node` | node, line ranges, signature, summary, extracted edges (degree is the server's, below) |
| `graph_neighbors` | over extracted edges |
| `doc_section` | already local |

Only on the server, so a call that needs them is forwarded or, for the
first three, fetched (see "As built: step 2"):

- `degree`, `hub_score` and `community`, which the graph worker computes
  after ingest. Degree counts inferred and cross-repository edges the
  client never sees, so the client cannot compute it, and `graph_find`
  ranks ties by it and reports all three;
- groups and flows;
- inferred edges (`indirect_call`, `semantically_similar_to`, inferred
  `implements`, `tests`, `changes_with`, `member`, `middleware`);
- endpoint resolution the server does in `insertEdges` that the client
  cannot repeat (edges into other repositories, the reference tier,
  `external_uses`);
- everything that is not a point lookup: `graph_query`, `graph_search`,
  `graph_impact`, `graph_affected`, `graph_path`, `graph_traverse`,
  `graph_grep`, reports, stats and diffs.

`graph_node` and `graph_neighbors` therefore return a partial answer
locally. Step 3 of the order of work closes that gap with an overlay;
until it exists, the daemon answers `graph_node` locally only when the
caller can live without the server-only fields, which in practice means
it forwards `graph_node` and serves `graph_find` and `graph_source`.

### Routing

A call is answered locally only when all of these hold:

1. it names no scope, repo or ref, or names the defaults the daemon
   would fill in (`fillDefaults`): the worktree's scope and repository,
   and the checked-out branch;
2. the index's commit and extractor version equal the server graph's
   `head_commit` and `extractor`, as the last sync reported
   (`codeboard_sync_status`). After a commit and before its sync, or
   after a failed sync, calls are forwarded;
3. the tool and its arguments are in the local set above.

Source calls are served locally whatever the scope's source mode
(`off`, `index` or `full`): the text comes from the user's own checkout,
redacted as for uploads, and never leaves the machine. On a scope where
the server holds no source, this is the only way `graph_source` works.

A local miss (tier `none`) is forwarded, so the server's fuzzy tier and
any graph state the client lacks still get a chance. Results say where
they came from (`served_by: "client"` in `meta`), so a wrong answer can
be traced.

### The snapshot file

One file per `(repository, commit, extractor version)`, written by the
daemon after a successful extraction:

```
$XDG_CACHE_HOME/codeboard/graphs/<repo-hash>/<commit>-<extractor>.cbg
```

It is content-addressed, so worktrees at the same commit share it, and
it is never modified: written to a temporary file, fsynced, renamed into
place, and deleted only once no open index maps it (and the commit is
neither checked out nor among the last few synced). Truncating a mapped
file raises `SIGBUS`; never-modify avoids it.

Layout, all little-endian with fixed-width records, so the file can be
mapped and read in place without decoding:

1. **Header**: magic, format version, extractor version, commit,
   counts, section offsets and a checksum of the sections.
2. **String table**: every name, qualified name, key, path, signature
   and summary, once, referenced by `(offset, length)`.
3. **Nodes**: one record per node: string refs, kind (a small enum with
   an escape to the string table), language, file index, start and end
   line, degree.
4. **Edges in CSR form**: out-edges sorted by `(source, kind)` with an
   offset array per node, and the same for in-edges, each edge holding
   its target node index, kind, provenance, confidence and line.
5. **Name index**: node indexes sorted by lowercased name, and again by
   lowercased qualified name, for the exact tier (binary search) and the
   prefix tier (a range). The substring tier scans the lowercased names;
   at 21k nodes that is well under a millisecond. Trigram posting lists
   are added only if a 200k-node graph shows the scan matters.
6. **Key index**: node indexes sorted by key, for key resolution.
7. **Files**: path, language, git blob id, redacted SHA-256, and the
   file's node range.

Reading uses `encoding/binary` on the mapped bytes, not `unsafe` casts
to Go structs, so alignment and the race detector stay simple. Nothing
in the mapping is a Go pointer, so a large graph adds nothing for the
garbage collector to scan. The mapping uses `syscall.Mmap` on Linux and
macOS, with a fallback that reads the file into memory where mapping
fails.

Why map it at all, since the daemon is one process: a restart or an
upgrade (`startSuccessor`) serves at once from the file instead of
re-extracting, the index costs no heap, and the page cache shares one
copy among worktrees. For a repository this size a plain in-memory
index would do; the flat format leaves both open and costs little more
to write.

### Source

Source is not stored in the snapshot. For a source call the daemon:

1. reads the file's git blob at the index's commit (go-git, never the
   working tree, which may have changed);
2. redacts it with the same `secrets.Redact` and text rules the upload
   uses (`planSource`);
3. checks the redacted SHA-256 against the file's hash in the snapshot,
   which is the hash the server holds where it stores source. On a
   mismatch (a redaction version change, say) the snapshot is stale and
   is rebuilt; the call is forwarded meanwhile;
4. cuts the declaration's lines from a line-offset index.

Redacted text and its line offsets go into an LRU with a byte budget
(default 64 MiB), keyed by the redacted SHA-256. The text matches what
the server would return for the same graph, byte for byte, which the
golden tests check.

### The working-tree overlay

The snapshot is the committed graph, the same as the server's. On top of
it the daemon keeps a small overlay per worktree for files with
uncommitted changes, because the daemon is where the sessions on one
machine meet, and `agent-status.md` needs to know which declarations
each session's uncommitted edits touch.

- **Built from re-extraction of changed files.** When the watcher sees a
  file change in the working tree, the daemon re-extracts that file and
  keeps its nodes and outgoing edges in memory, keyed by path and content
  hash. Edges into other files resolve against the snapshot. The overlay
  is in memory only; it is rebuilt from the working tree after a restart.
- **Which session changed what.** Diffing the overlay's nodes against the
  snapshot's gives the declarations a change adds, removes or modifies.
  That is the `nodes` list a session's status carries
  (`agent-status.md`, "What status holds"), computed on the client
  instead of guessed from line ranges.
- **Overlap between local sessions without the server.** Two sessions
  of the same user on one machine (two worktrees, or two agents in one)
  are both in the daemon. The PreToolUse warning ("another session has
  uncommitted edits to ...") can be checked against the overlay at once,
  instead of waiting for the next status tick and `agent_list`. The
  server still computes overlaps across users and machines.
- **Lookups stay committed by default.** `graph_find`, `graph_source`
  and the rest answer from the snapshot, so a local answer matches the
  server's. A caller asks for the working tree with `worktree: true`;
  those results say `uncommitted: true` and list which session's edits
  they come from. `hook-guard` refuses shell reads only of files that
  match the committed graph, so files with uncommitted changes stay
  readable with the Read tool, as today.
- **Lookup records from the overlay** are marked `served_by:
  client-worktree`. The server keeps their tool, tier and counts but
  drops keys that are not in its graph, since an uncommitted
  declaration's name is not yet visible to other readers.

### Recording lookups

Phase 3 of `code-lookups.md` already plans for client records; with the
index, most lookups become client records, so the daemon is where they
are written.

- **Every lookup is recorded**, local or forwarded, with the phase 3
  columns: tool, query (at most 200 characters; grep patterns only as a
  hash and length), tier, the first 10 result keys, bytes out, latency,
  outcome, `served_by` (`client` or `server`), graph id, state version
  and the agent session id. Forwarded calls are recorded by the server
  as today and not again by the client.
- **`chosen_key` is filled in on the client.** The daemon sees the
  session's next call, so it can link a find to the key read next
  without reconstructing the order on the server.
- **Buffered, never blocking.** Records go into a bounded ring buffer
  per daemon. A full buffer drops the oldest and counts the drops. A
  flusher sends batches over the RPC API every 5 seconds or 500 records,
  whichever comes first.
- **Spooled across restarts.** On shutdown, and when the server is
  unreachable, unsent batches are appended to a spool file next to the
  daemon state (private directory, size-capped at 16 MiB, oldest dropped
  first) and sent on the next start.
- **Kept for the session's life, plus 12 hours.** A record is useful
  while the server can still tie it to its agent session (`chosen_key`,
  co-reads, the session's status). The spool keeps each record until it
  is sent, or until 12 hours after its session ended, whichever comes
  first; a session still running keeps its records however long it runs,
  within the size cap. Dropped records are counted by reason (`full`,
  `expired`).
- **Hook refusals**, which `hook-guard` already sees, are recorded as
  their own kind, as phase 3 proposes.

The server treats client records as claims, not facts:

- it checks that the graph id belongs to the caller's scope and that
  the principal can read it, and drops keys that are not in the graph at
  that state version;
- it limits records per principal and per minute;
- rankings and learned aliases weigh client records by distinct
  sessions and principals, not by volume, so one client cannot inflate a
  node's reads.

Measurements (`codeboard_lookup_duration_seconds` and the other phase 0
metrics) are kept on the client too and sent with the batches as
per-tool and per-tier counts, so the server's dashboards still show
total lookup volume and the local share.

### One ranking

The local index and `FindCodeNodes` must rank alike, or answers will
change depending on where they were served. The tier logic (key, exact,
prefix, substring and the tie-breaks: degree now, reads later) moves
into a small package with no database dependency, used by the client and
by the server's ranking after its SQL returns candidates. Golden tests
run a fixed query set against a server graph and against the snapshot of
the same commit, and require the same keys in the same order, and the
same source text.

## Order of work

1. Phase 0 first (in progress): confirm that per-call latency is
   dominated by the round trip and the database, not by result size or
   the agent. If a lookup already takes a few milliseconds end to end,
   stop here.
2. Snapshot writer and reader, written after each sync, with the shared
   ranking package and golden tests. Serve `graph_find` (exact, prefix,
   substring) and `graph_source` locally behind
   `CODEBOARD_CLIENT_LOCAL_GRAPH=on`, off by default.
3. The derived overlay: after an ingest settles, the daemon fetches the
   server-only fields for its graph and state version (hub score,
   community, inferred edges, groups) in one compact response, cached
   beside the snapshot. Then `graph_node` and `graph_neighbors` are
   served locally in full.
4. Client lookup records and the spool (with phase 3's server write
   path), then turn the local graph on by default.
5. The working-tree overlay: per-session declaration lists for agent
   status, local overlap warnings, then `worktree: true` on the lookup
   tools.

## Security

- The index holds only what the daemon extracted from the user's own
  checkout, under the user's own private cache directory, with the same
  ignore rules and redaction as uploads.
- Local source serving ignores the scope's source mode. That is safe:
  the text is already in the user's checkout, it is redacted as for
  uploads, and it is returned only to sessions of the same user (the
  daemon's peer credential check). It never reaches the server; lookup
  records carry keys and counts, never text.
- The working-tree overlay holds uncommitted edits, which are private
  until committed. It is shared only among that user's sessions in the
  daemon. What reaches the server is what `agent-status.md` already
  sends (paths and declaration keys, never text), and only for sessions
  that have not turned status off.
- Records sent by the client are validated against graphs the principal
  can read; tests in `integration/security/` cover a record naming
  another scope's graph, a key not in the graph, and a flood of records
  from one principal.

## Resolved questions

Settled with the maintainer on 2026-11-28.

1. **Uncommitted changes: yes, as an overlay.** The local index is what
   coordinates sessions on one machine, so it covers the working tree
   ("The working-tree overlay"). Lookups still default to the committed
   graph.
2. **Source on scopes with source `off` or `index`: served locally.**
   The text is already in the user's checkout and is returned only to
   that user's sessions, so serving it does not reveal anything new.
3. **Fuzzy matching on the client: deferred.** Nice to have; until then a
   local miss is forwarded and the server's trigram tier answers it.
4. **Spool retention: the session's life plus 12 hours,** within a
   16 MiB cap. A record is worth sending only while the server can still
   tie it to its session. Revisit once phase 3's records show how long
   sessions last and how long daemons go without the server.

## Open questions

- Should the overlay be shared across users on one machine (a shared
  build host)? The daemon is per user, so as designed it is not, and
  cross-user overlaps are left to the server.

## As built: step 2

Built 2026-11-28: `internal/client/graphindex` (the snapshot),
`internal/client/localgraph.go` and `localserve.go` (building, routing,
answering), `internal/codegraph/lookup` (the shared ranking and source
cutting), RPC `GraphService/NodeStats`. Golden test
`integration/localgraph_test.go`; authorization test
`TestRPCNodeStatsAuthorization` in `integration/security/`.

Step 1's gate was not measured first: the maintainer chose to build step 2
behind its flag and measure with it.

Departures from the proposal:

- **Degree, hub score and community come from the server.** The proposal
  ranked local matches by a degree the client computes. The server's
  degree is set by the graph worker (`RefreshCodeNodeDegrees`) and counts
  inferred and cross-repository edges, so a client-side degree would rank
  ties differently, and `graph_find` also reports `hub_score` and
  `community`. So the part of step 3 that `graph_find` needs moved into
  step 2: `NodeStats` returns every node's degree, hub score and
  community in key byte order with the graph's version (reader on the
  scope, NOT_FOUND to anyone else). After a sync the daemon fetches it
  until `analytics_pending` clears (the report's polling), checks the
  server's head commit and extractor equal the snapshot's and that the
  keys equal the snapshot's, node for node, and stores it beside the
  snapshot (`<commit>-<extractor>.stats.json`). Inferred edges, groups and
  flows stay in step 3.
- **Ties break by key in byte order on both sides.** `FindCodeNodes` now
  orders by `key COLLATE "C"`; the database's collation could otherwise
  order keys differently from Go.
- **Nodes as ingest stores them.** `codegraph.StoredNodes` applies
  ingest's truncation of signatures and summaries, its dropping of fields
  that carry credentials and its inheritance of test marks, so local
  summaries and test info equal the stored ones.
- **The snapshot holds no edges and no name index yet.** Step 2 serves
  `graph_find` and `graph_source`, which need neither; edges in CSR form
  arrive with step 3's `graph_node` and `graph_neighbors` under a new
  format version. Nodes are stored in key byte order, so the statistics
  line up by position, a key is a binary search, and ties break by
  position. Each node record holds its lowercased name, qualified name
  and key, and name matching scans them in place:
  `BenchmarkLocalFind` measures 0.6 to 0.75 ms for 23,400 nodes, so a
  name index is not worth its format yet. Kinds are strings, not an enum.
  The file's checksum is CRC-32C.
- **Routing.** A call is answered locally only when its arguments are all
  ones the index takes (`dependency` and anything unknown are forwarded),
  name this worktree's scope, repository and checked-out branch or
  nothing, the checkout is at the snapshot's commit, and the statistics
  are under ten minutes old (older ones are fetched again in the
  background, and calls forwarded meanwhile). Within that window a
  teammate's push to the same branch is not seen until the next fetch.
- **Forwarded rather than approximated.** A `graph_find` with no exact,
  prefix or substring match; a `graph_source` name that matches no node
  or several, or a package; and any `include_source` node whose file has
  no local text are forwarded, so the server's fuzzy matches, candidate
  lists and notes answer them.
- **Source.** Text is read from the git blob at the snapshot's commit,
  redacted with `secrets.Redact`, checked against the file's redacted
  SHA-256 where the sync computed one (full mode), and kept in a 64 MiB
  LRU by git blob id. Files over 1 MiB, binary files, paths in
  `.codeboard/source-ignore` and everything under
  `CODEBOARD_CLIENT_SOURCE=off` are forwarded: the developer's exclusions
  hold for local serving too.
- **`served_by` is in the MCP result's `_meta`** (`codeboard/served-by:
  client`), not in the JSON body, so the body stays the server's byte for
  byte. `codeboard_sync_status` reports the index under `local_graph`.
- **Lookup records** (step 4) are not written yet: locally answered
  lookups are invisible to the server until step 4 lands, one more reason
  the flag is off by default.
- **Snapshots are pruned** to the newest four per repository after each
  write. Removing a mapped file is safe (only truncation raises
  `SIGBUS`).
