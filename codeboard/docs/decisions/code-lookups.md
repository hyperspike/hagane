# Decision: indexing, caching and tracking code lookups

Status: proposed (2026-11-28). Nothing here is built yet.

Agents now read code through the graph (`graph_find` with
`include_source`, `graph_source`, `graph_node`, `graph_grep`) rather than
from a checkout, and `hook-guard --strict` makes that the only route for
committed files. Lookups have become the hottest read path the server
has, so this record plans three things in order: measure them, index and
cache them, and keep a record of them that feeds back into the graph.

## Where lookups stand

- **One read transaction per call** (`Service.read`):
  `WithActorReadTx`, then `resolveGraph`, then the tool's queries.
  `include_source` opens a **second** transaction (`NodeSources`), on
  purpose, so its line ranges match the nodes as they are now.
- **Name search** (`FindCodeNodes`): `graph_id = $1` and then `LIKE '%q%'`
  over `lower(name)`, `lower(qualified_name)` and `lower(key)`. Under
  forced RLS a non-leakproof qual cannot be an index condition
  (`fuzzy-matching.md`), so this scans every node of the graph. The
  `(graph_id, lower(name))` index probably goes unused for the same reason
  (`lower()` is not leakproof). This is unverified; phase 0 settles it.
  The trigram fallback scans the graph again.
- **Resolving a node** (`resolveNode`): an exact key hits
  `UNIQUE (graph_id, key)`. Falling back to a name runs `FindCodeNodes`
  with a prefix pattern, which is another scan.
- **Source** (`Source`, `NodeSources`): every call runs
  `cb_source_mode` (a walk up the scope tree), then `FileBlobOf`, then
  `GetCodeBlob`. That reads the whole file, up to 1 MiB of possibly
  TOASTed `bytea`, converts it to a string and calls `strings.Split` on
  every line to cut out a 20-line function. `NodeSources` reuses a file
  within one call but nothing carries over between calls.
- **Grep** (`cb_grep_graph_source`) scans the graph's blobs, about 35 ms
  for 19 MB (`00024`). On 2026-11-28 every `graph_grep` call on the LAN
  server failed with `internal error`. One stored file in the scope held a
  NUL byte, and `cb_blob_text` decodes every blob of the scope. This is
  fixed by migration `00029`. Unmapped errors reach the caller as
  `internal error` and are not logged anywhere, which is why the cause
  took a database session to find.
- **Measurement today**: Prometheus has `ToolCall(tool, outcome,
  duration)` per MCP tool, plus pool statistics. `PGXTracer` gives a span
  per statement, but only in traced requests. There are no per-statement
  metrics, no profiling, and only pgGraph is preloaded in Postgres.
  Nothing records which node, which query, which match tier or how many
  bytes came back.
- **Client**: the daemon keeps a map from git blob id to redacted
  SHA-256 (`internal/client/source.go`, `blobRef`) and caches the tool
  list. It caches no lookup results.

## Phase 0: measure first

Measure on both sides: in Go, where a call spends its time and memory,
and in Postgres, what each statement costs and which predicates appear
often enough to deserve an index. The two sides join on the statement's
sqlc name.

### Go (built 2026-11-28)

Before this, `PGXTracer` gave one span per statement, but only inside a
traced request, and `ToolCall` gave a count and latency per MCP tool.

1. **Per-statement metrics, always on.** `PGXTracer{Metrics: m}` records
   `codeboard_db_query_duration_seconds{query}`,
   `codeboard_db_query_rows_total{query}` (rows from the command tag) and
   `codeboard_db_query_errors_total{query}`, traced or not. `query` is the
   sqlc name, a fixed set; any statement without one is counted under
   `other`, and parameters are never recorded. Every runtime process
   passes its metrics in.
2. **Spans for each stage**: `graph.resolve_graph`, `graph.find` with
   `graph.find.match` and `graph.find.fuzzy`, `graph.resolve_node`,
   `graph.source`, `graph.source_mode`, `graph.blob.fetch`,
   `graph.blob.cut`, `graph.node_sources`, `graph.grep` and
   `graph.grep.scan`. Attributes carry the match tier, row counts, blob
   bytes and returned bytes, never the query or source text.
3. **Lookup metrics with bounded labels**, through
   `codegraph.LookupObserver`, which `telemetry.Metrics` implements:
   - `codeboard_lookup_duration_seconds{op,tier}`. `op` is one of find,
     resolve, source, node_sources or grep. `tier` is one of key, exact,
     prefix, substring, fuzzy, section, none, ambiguous or error. Any
     other value is recorded as `other`.
   - `codeboard_lookup_source_bytes_total{op}`, the source returned.
   - `codeboard_lookup_blob_fetches_total` and
     `codeboard_lookup_blob_fetch_bytes_total`, the whole files read to
     produce it. The ratio of bytes fetched to bytes served is what a
     blob cache with line offsets would save.
   - Phase 2 adds `codeboard_lookup_blob_cache_{hits,misses,evictions}_total`.
   - There are no scope, repository or query labels.
4. **Profiling.** `CODEBOARD_PPROF=on` serves `net/http/pprof` on the
   operations listener (`CODEBOARD_METRICS_LISTEN`, never exposed by the
   ingress). Tool calls run under `pprof.Do` with an `mcp_tool` label:
   `go tool pprof -tagfocus mcp_tool=graph_source`.
5. **Unmapped tool errors are logged.** An error `classify` does not
   recognize reaches the caller as `internal error` only. Its cause is now
   logged as `tool failed`, with the tool, request id and trace id, and
   recorded on the span. Before this, the `graph_grep` failure of
   2026-11-28 left no trace in the server log.
6. **Not done: `application_name`.** Each runtime process connects as its
   own role, so `pg_stat_activity`, `pg_stat_statements` and the server
   log already tell pools apart by user. A `traceparent` comment on traced
   statements, to link `auto_explain` lines to traces, waits for the
   Postgres side.

### Postgres extensions (built 2026-11-28)

`deploy/postgres/Dockerfile` installs `postgresql-18-hypopg` 1.4.5,
`postgresql-18-pg-qualstats` 2.1.4 and `postgresql-18-pg-stat-kcache`
2.3.2 from PGDG, pinned. It preloads
`graph,pg_stat_statements,pg_stat_kcache,pg_qualstats,auto_explain`, and
all of them load on PG 18. The image serves development, CI and the LAN
stack. Production brings its own PostgreSQL, so loading them there is an
operator's choice (`docs/operations/observability.md`).

- **pg_stat_statements** (pg_stat_kcache needs it): time, calls, rows and
  buffer counts per statement. **Correction to the plan:** PG 18 stores a
  statement's text from its first token, so sqlc's leading
  `-- name: X` comment is not in `pg_stat_statements.query`. Of 2,065
  recorded statements, none kept it. Names come from query ids instead:
  - `postgres.Statements()` records the SQL of every generated method by
    calling it against a DBTX that keeps the text and fails.
  - `postgres.StatementIDs()` asks `EXPLAIN (VERBOSE, GENERIC_PLAN)`,
    sent as is over the simple protocol, for each statement's query
    identifier.
  - All 310 distinct statements plan this way, and the identifiers match
    the rows pgx's own executions produce
    (`TestStatementIDsMatchPgStatStatements`). That makes the
    sqlcommenter idea unnecessary for naming.
- **pg_stat_kcache**: CPU time (user and system) and real filesystem
  reads and writes per statement. `shared_blks_read` cannot tell a read
  served from the OS page cache from one that went to disk; this can. It
  answers whether `GetCodeBlob`, which reads possibly TOASTed `bytea` of
  up to 1 MiB, is limited by disk or by CPU, and so whether a blob cache
  pays.
- **pg_qualstats**: samples the predicates statements run, and
  `pg_qualstats_index_advisor()` proposes indexes. It is sampled at 0.01
  with `track_constants=off`. Its advice ignores RLS, so every proposal
  goes through hypopg as `codeboard_app` before it is built.
  - By default PUBLIC may run all its functions, including
    `pg_qualstats_example_queries()`, which returns statement text. `db
    stats-setup` revokes them and its views from PUBLIC and grants them to
    `codeboard_observer` alone.
- **hypopg**: hypothetical indexes, local to one session. Creating one
  inside `WithActorReadTx` and running `EXPLAIN` there plans as
  `codeboard_app` under RLS (`TestLookupPlans`).
- **auto_explain**: logs the plans of statements slower than 250 ms, one
  in ten, with buffers and without per-node timing. It sets
  `log_parameter_max_length=0`: by default, since PG 16, it logs bind
  parameters in full, which would write search queries and grep patterns
  into the server log.

Operator commands:

- `codeboard db stats-setup` (superuser) creates whichever of the four
  extensions the server has and preloads, creates the
  `codeboard_observer` role (`pg_read_all_stats`) and closes
  `pg_qualstats` to everyone else. It is safe to repeat.
  `codeboard db create-login --role observer` gives that role a login.
- `codeboard db top [--limit N] [--advise] [--reset]` lists statements by total
  time, named by sqlc statement, with calls, mean time, rows per call,
  cache hit ratio, CPU time and real disk reads, plus pg_qualstats'
  advice. Its own EXPLAINs are kept out of the statistics. `--reset`
  clears them afterwards, so the next run covers a chosen window.

The first profile of the LAN server (2026-11-28) put
`graph.maintenance()` at about 90% of the database's time: 15.5 s, 12.3 s
of it CPU, rebuilding every repository's projection after one ingest. The
graph worker now waits for a backlog before maintaining
(`code-graph-schema.md`, "Maintenance waits for a backlog"). The LAN
stack also gets `shared_buffers=1GB` (`deploy/lan/compose.yaml`): with
the default 128 MB, only an eighth of the 1 GB of graph tables fit, and
the analytics queries hit 82–90% of reads in cache.

Rules:

- **Optional.** Managed PostgreSQL often lacks pg_qualstats and
  pg_stat_kcache. Codeboard runs without them, and the forward-only
  migrations never create them.
- **Not readable by runtime roles.** No runtime role is a member of
  `codeboard_observer`. Runtime roles can read `pg_stat_statements` rows,
  but not the text of other roles' statements.
- **Not done: a Prometheus export of the top statements.** It would need
  a connection as the observer from a runtime process. Run `db top`
  instead, until a dashboard is worth that.

### Measured: lookups under RLS (2026-11-28)

`TestLookupPlans` runs as `codeboard_app` under forced RLS, on one graph
of 20,000 nodes (this repository has 23,000). Hypothetical indexes come
from hypopg; times are `EXPLAIN ANALYZE`.

| Lookup | Plan | Cost | Time |
|---|---|---|---|
| exact key (`resolveNode`'s first try) | `code_nodes_graph_id_key_key` | 21.5 | 0.07 ms |
| file node by path (`FileBlobOf`) | `code_nodes_graph_file_idx` | 186 | 0.05 ms |
| `lower(name) = $1` (exact tier, `resolveNode`'s name fallback) | **seq scan**: `code_nodes_graph_name_idx` is unusable | 1000 | 6.3 ms |
| substring `LIKE` over name, qualified name and key (`FindCodeNodes`) | **seq scan, sort** | 1202 | 14.5 ms |
| `name = $1`, hypothetical `(graph_id, name)` | index scan | 21.1 | (≈ key) |
| `name >= $1 AND name < $2`, hypothetical `(graph_id, name COLLATE "C")` | index scan | 327 | (range) |
| `name ^@ $1`, same index | index scan | 328 | (range) |

From `pg_proc.proleakproof` on PG 18: `texteq`, `text_lt`, `text_le`,
`text_gt`, `text_ge` and `starts_with` (`^@`) are leakproof, as are the
uuid comparisons. `lower`, `textlike` and `texticlike` are not.

So:

1. The existing `(graph_id, lower(name))` index is dead weight for the
   app role.
2. A stored lowercase column with a `COLLATE "C"` btree serves the exact
   and prefix tiers by index.
3. Substring and fuzzy matching stay scans unless they move behind a
   `SECURITY DEFINER` function.

The scans grow linearly with a graph's size: about 15 ms per `graph_find`
here, about 150 ms at 200,000 nodes. The tests assert the key, path and
equality-index plans, and that `lower(name) =` does not use its index, so
a change in PostgreSQL or in the policies shows up.

## Phase 1: indexing within forced RLS

The rule from `fuzzy-matching.md` still holds: only a leakproof qual can
drive an index for `codeboard_app`. Equality on `uuid` and `text` is
leakproof. `LIKE`, `%` and `lower()` are not.

- **Exact and prefix names**: add stored generated columns
  `name_lc = lower(name)` and `qname_lc = lower(qualified_name)`, with
  indexes `(graph_id, name_lc)` and `(graph_id, qname_lc)`. The exact tier
  then becomes `name_lc = $1`, using the leakproof `texteq`. The prefix
  tier becomes `name_lc ^@ $p` (or a range) on a `COLLATE "C"` btree; both
  are leakproof on PG 18 and plan as index scans (measured above). Drop
  the unused `lower(name)` index.
- **Substring and fuzzy**: move to a `SECURITY DEFINER` function that
  checks access itself, the pattern `cb_grep_graph_source` already uses.
  Inside it a GIN trigram index on `(name_lc, qname_lc)` is usable. Names
  are short, so the index stays small, unlike the trigram index on source
  rejected in `00024`. Only do this if phase 0 shows the per-graph scan
  matters, which is likely above about 50k nodes.
- **Order of tiers**: try exact, then prefix, then substring, then fuzzy
  as separate indexed probes, and stop at the first tier that fills
  `limit`. This replaces one scan that ranks everything.
- **Position lookups** (file and line to the enclosing declaration, for
  grep hits and future `file:line` input): `(graph_id, file_path,
  start_line)`. The existing `(graph_id, file_path)` index may be enough;
  phase 0 decides.

## Phase 2: caching

Blobs are content-addressed and immutable: `(scope_id, sha256)`, with
`CHECK sha256 = sha256(content)`. That makes them the safe thing to cache.
A graph's derived results are immutable within one `state_version`.

1. **Server blob cache**: an in-process LRU with a byte budget (default
   256 MiB), keyed by `(scope_id, sha256)`. Each entry holds the text and
   its line-offset index, so cutting out a declaration is O(lines in the
   declaration) instead of a split of the whole file. Each call still
   checks authorization: `requireFull` plus a single-row `scope_access`
   check at rank 1 or above, in the call's transaction. Only the `bytea`
   fetch is skipped. If a scope's mode is lowered, the next call is
   refused before it reaches the cache, and the cache never outlives the
   purge.
2. **Source mode**: cache `cb_source_mode` per scope, invalidated by
   `LISTEN/NOTIFY` from `scope_source_settings` writes. Without a NOTIFY
   path, keep it uncached: it is a policy check.
3. **Serving from the client**: for `graph_source` and `include_source`
   on files the working tree holds unchanged at the graph's head, the
   daemon can redact the local file with the same code it uses for
   uploads, check `sha256 == attrs.blob`, and cut the range itself.
   `blobRef` already holds that mapping. It serves only what the user's
   checkout already contains, removes a server round trip from every
   read, and still sends a lookup record (phase 3).
   `client-graph-index.md` extends this to the graph itself: a
   memory-mapped snapshot of the daemon's own extraction answers
   `graph_find` and `graph_source` locally, and the daemon records and
   batches the lookups. Built 2026-11-28 behind
   `CODEBOARD_CLIENT_LOCAL_GRAPH=on`, without the records yet.
4. **Result cache keyed on `state_version`** (find, node, neighbors):
   defer until phase 3's records show how often queries repeat. Do not
   build it on a guess.

## Phase 3: tracking lookups

### What is recorded

A `code_lookups` table: a tenant table with RLS enabled and forced,
written in batches and trimmed by retention.

| column | notes |
|---|---|
| org_id, scope_id, graph_id, state_version | which graph and which version of it |
| principal_id, agent_session_id | who asked; ties a lookup to `agent_sessions` |
| tool | `graph_find`, `graph_source`, ... |
| query | the name or key the caller gave, at most 200 characters. For `graph_grep`, only a hash and the length: patterns can be anything |
| tier | key, exact, prefix, substring, fuzzy or none |
| result_keys | the first 10 node keys returned, in order |
| chosen_key | filled in afterwards: the key the same session read next (see below) |
| bytes_out, latency_ms, served_by | served_by is db, cache or client |
| outcome, created_at | |

- **Writing**: never inside the read transaction, which is a read-only
  snapshot. Each lookup goes onto an in-process buffer that a writer
  flushes with `COPY` every second or every 500 rows. If the buffer is
  full the record is dropped and a dropped-records counter goes up; a
  lookup never waits on its own record. The client sends records for
  locally served lookups in batches over the RPC API.
- **Visibility**: per-person records show what a teammate has been
  reading. Raw rows are visible to the principal who made them and to
  maintainers (rank 3). Everyone else sees only the per-node rollups,
  which carry no principal.
- **Retention**: raw rows last 30 days by default, set per scope as
  `code_change_log_settings` does. Rollups are kept.

### Rollups (graph worker)

- `code_node_reads (graph_id, key, reads_7d, readers_7d, sessions_7d,
  last_read_at)`, keyed by node key so it carries across graph versions.
- **Co-read pairs**: two nodes read in the same agent session within N
  minutes. A pair needs at least 3 distinct sessions before it counts,
  as co-change requires repeated commits.
- **Misses**: queries that hit tier `none` or `fuzzy`, ranked by how
  often they occur.

### What the records feed

- **Ranking**: in `FindNodes` and the `graph_query` budget, use
  `reads_7d` as a tie-break after the match tier, beside `degree`. Code
  people actually read outranks code that is merely well connected.
- **Learned aliases**: when a find for query `q` is followed in the same
  session by reading key `k`, record `(q → k)`. Repeated pairs lift `k`
  for `q` within the same scope. Keys are already visible to every
  reader of the graph, so this reveals nothing new.
- **Graph edges**: co-read pairs become `co_read` edges with
  provenance `inferred`, beside co-change (`co-change.md`). They show the
  working sets people actually use, which static extraction misses.
- **Coverage**: frequent misses point at extractor gaps
  (`extraction-coverage.md`) or names agents expect. `graph_report` gets
  a "most read" and "most missed" section.
- **Cache sizing and prefetch**: replaying the log gives the blob-cache
  hit rate for each budget, and how often `graph_find` is followed by a
  `graph_source` of the top hit. If that is common, prefetch that blob.
- **Adoption**: `hook-guard` refusals are recorded on the client as their
  own kind. That counts how often agents still try shell reads, and of
  which files.

## Order of work

1. Done: the `graph_grep` fix (migration 00029).
2. Done: phase 0, Go side (above), and unmapped tool errors logged.
3. Done: phase 0, Postgres side: the extensions, `db stats-setup` and
   `db top`, and the measured plans (above).
4. Phase 3's write path and `code_node_reads`. Start recording early so
   the later phases have data.
5. Phase 1 indexes that pg_qualstats proposed or the lookup records
   point to, each checked with hypopg as `codeboard_app` and each with a
   plan test.
6. Phase 2: the server blob cache, then serving from the client, if
   pg_stat_kcache and the profiles show blob reads are worth caching.
7. Ranking by reads, learned aliases and `co_read` edges, once there are
   enough records.

Security tests (`integration/security/`): another principal's raw
lookups are invisible; inherited readers (rank 0) see no rollups for
source they cannot read; a blob-cache hit is refused after the scope's
mode is lowered or the reader's role is removed; a grep pattern is never
stored in clear.

## Open questions

- Should raw lookups be visible to maintainers, or only to the person
  who made them, with maintainers seeing rollups alone?
- Is serving from the client acceptable? It serves text the server did
  not hand out, from the same redaction code.
- Is 30 days of raw retention right, and should rollups ever age out?
- Should pg_qualstats and pg_stat_kcache stay loaded in production at a
  low sample rate, or only in staging and the LAN stack? Each adds a
  little overhead to every statement.
