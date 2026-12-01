# Graph query performance, 2026-12-01

Why `graph_path` and `graph_affected` are slow on the LAN stack, measured
with `research/scripts/graph_perf.sh`. Its results are next to this file.
The **Results** section below gives the answer. The sections before it
are the groundwork, kept because the first numbers in them were partly
wrong (see "A harness artifact").

## Results

Measured on a copy of the LAN database, `codeboard_perf` on the dev
Postgres (pgGraph 1.2.1). The copy leaves out embeddings, advisories and
blobs. Its graph was re-registered as in migration 00011 and rebuilt, so
it starts with no sync backlog. "owner" runs with RLS bypassed. "app" is
`cb_app` as the server runs. Warm is the second run in the same session.

| Experiment | Case | owner cold / warm ms | app cold / warm ms |
| --- | --- | --- | --- |
| Full copy (E2) | traverse_small | 3,320 / 11 | 26,077 / 21,355 |
| | traverse_hub (depth 3) | 3,035 / 17 | > 60 s |
| | path_imports_neg | memory limit (97 MB > 64 MB) | 9,453 / 6,511 |
| Dependency tier removed (E4) | traverse_small | 374 / 4 | 4,461 / 4,035 |
| | traverse_hub | 391 / 11 | > 60 s |
| | path_pos | 378 / 3 | 8,468 / 8,087 |
| | path_neg | 386 / 3 | > 60 s |
| Tier removed, `graph_id` as pgGraph tenant (E5) | traverse_small | 638 / 4 | 5,563 / 4,295 |
| | traverse_hub | 504 / 11 | > 60 s |
| | path_neg | 415 / 4 | > 60 s |

What they show:

1. **pgGraph is fast; its RLS enforcement is not.** With RLS bypassed,
   every query, including the negative path the rules record needs, runs
   in 3 to 17 ms once the graph is loaded. As `cb_app`, the same queries
   take 4 to 26 s, or run past 60 s.
2. **Part of the RLS cost is one scan of everything the caller can see.**
   `graph.rls_mode` defaults to `enforce`, which intersects the topology
   with the caller's visible rows. The LAN's top principal sees all
   1,218,385 nodes and 4,397,853 edges (the dependency tier is readable by
   every tenant). Counting both tables as `cb_app` takes 3.3 s + 11.3 s,
   most of a small traverse's 20 s. Removing the tier (78% of the rows)
   cuts the small traverse from about 21 s to about 4 s.
3. **The rest grows with the search.** The hub traverse and the negative
   path stay above 60 s under RLS even on the smaller copy, though they
   take milliseconds without it. Visibility work seems to scale with the
   nodes expanded, not just once per query. This is pgGraph's behaviour,
   not codeboard's.
4. **pgGraph tenancy isolates graphs, but does not reduce the RLS cost.**
   With `add_table(..., tenant_column := 'graph_id')` and the trusted
   session setting (`graph.tenant_setting`, an explicit tenant argument is
   refused while `graph.enforce_tenant_scope` is on), a traversal stays in
   one graph. Started from a node of another graph it returns only that
   start node. With no tenant set, it refuses. Under `enforce`, the RLS
   cost stays the same (E5).
5. **The load is per backend, and a rollback throws it away.** The first
   query in a session loads the graph (3 to 5 s on the full copy, 0.4 s
   without the tier). A graph loaded inside a transaction that ends in
   ROLLBACK is discarded, so the next query loads it again. The server
   commits successful reads, but every failed read rolls back: timeouts,
   resource-limit errors, and `directedPath`'s savepoint after SQLSTATE
   54000.
6. **The global projection exceeds query memory.** On the full copy,
   `shortest_path` without RLS fails `graph.query_memory_mb` (64 MB) even
   for a two-hop path. Without the tier it does not.

### On the LAN after migrations 00051 and 00052

Through the reader functions as `cb_app`, measured right after a
maintenance run (`lan-after-00052.tsv`; `lan-after-00051.tsv` has the
query-memory failures that 00052 fixed):

| Case | Before (warm) | After (warm) |
| --- | --- | --- |
| Small traverse | about 21 s | 12 ms |
| Hub traverse, depth 3 | more than 60 s | 19 ms |
| Path that exists | 6 to 9 s | 4 ms |
| Path that does not exist | more than 60 s | 5 ms |

A cold backend still loads the graph in about 4.5 s. Between maintenance
runs, reads replayed the pending sync log at about 60 ms a row, and
during one they were refused. `lan-before-00051.tsv` is a run taken
during maintenance, where every query was refused.
`docs/decisions/graph-projection-maintenance.md` takes those two up.

### On the LAN after migration 00053

Reads use the last built projection. Measured in three rounds while
`graph.maintenance()` was running (`lan-after-00053-r1..3.tsv`), where
before the deploy every read was refused or took up to 46 s
(`lan-before-00053.tsv`):

| Case | Warm | Cold (graph load, competing with maintenance) |
| --- | --- | --- |
| Small traverse | 14 to 21 ms | 3.2 to 5.8 s |
| Hub traverse, depth 3 | 24 to 40 ms | 3.2 to 6.2 s |
| Path that exists | 7 to 14 ms | 3.2 to 6.6 s |
| Path that does not exist | 6 to 12 ms (one 6.2 s, a reload) | 3.8 to 5.3 s |

The graph worker recorded the projection's watermark after its first
maintenance, and `graph_affected` through MCP answered without `stale`.

### What follows

- **Do access control in codeboard, and let tenancy bound the search.**
  Graph reads already resolve the graph under RLS, which proves the
  caller can read that `graph_id`, and they load the result nodes under
  RLS (`CodeNodesByID`). The traversal between those two steps could run
  with topology RLS bypassed (`graph.rls_mode = legacy_bypass` for a
  dedicated role, set by `ALTER ROLE`, since `cb_app` may not set it) and
  be confined to the one graph by pgGraph tenancy, with the server setting
  the tenant as it sets `app.principal_id`. That is owner-mode speed:
  milliseconds. It moves a trust boundary, so it needs a decision record
  and adversarial tests in `integration/security/`: a tenant that is not
  the resolved graph, a start node from another graph, the setting unset.
- **Keep the dependency tier out of tenant projections, or in its own.**
  Most of the scan, load time and query memory is the tier's.
- **Bound every read (done).** `codegraph.Service.read` sets
  `statement_timeout` and `graph.operation_timeout_ms` per read
  (`DefaultQueryTimeout`, 60 s) and a context deadline. It reports
  `ErrQueryTimeout` and `ErrGraphBusy` (55P03) as such. This stops
  runaways and does nothing for speed.

### A harness artifact

The first version of `graph_perf.sh` rolled back each run. Because of
finding 5, every "warm" run then reloaded the graph, which made a
2.7 to 3.3 s "floor" look like part of every query. The harness now uses
read-only transactions that commit, and the tables above use that
version. The LAN numbers further down (`graph-perf-20261201-smoke-20s.tsv`,
`graph-perf-20261201-traverse-small-120s.tsv`) come from the old version:
their cold column holds, their warm column does not.

### The copy

`codeboard_perf` on `codeboard-postgres-1` now has the tier removed,
`graph_id` registered as the tenant column and
`ALTER DATABASE codeboard_perf SET graph.tenant_setting =
'app.graph_tenant'`. Drop it with
`docker exec codeboard-postgres-1 psql -U codeboard -d postgres -c 'DROP DATABASE codeboard_perf'`.

## Groundwork

### What happened

- `graph_path` from `internal/memory` to `internal/mcp`, with edge kinds
  `contains` and `imports`: no path exists, which is the expected answer
  for a layering rule (`docs/decisions/code-graph-rules.md`). The MCP call
  gave up at 120 s. The backend ran `graph.shortest_path` for 27 more
  minutes.
- `graph_affected` on `internal/codegraph::File` (degree 294): the MCP
  client gave up at 1,800 s. The backend ran `graph.traverse` for 30
  minutes.
- Each backend used about 27 CPU-minutes and 1.6 GB of RSS before I
  cancelled them (`pg_cancel_backend`). The query text is in
  `runaway-queries-2026-12-01.txt`. A concurrent MCP call got a 502 in the
  meantime.
- `pg_stat_statements`, since 2026-11-28, counts only completed calls.
  `shortest_path` had 7 calls with a mean of 28 s and a maximum of 99 s.
  `traverse` had 2 calls with a mean of 22 s.

### Why nothing stopped them

| Setting | LAN value |
| --- | --- |
| `statement_timeout` | 0 |
| `graph.operation_timeout_ms` | 0 |
| `client_connection_check_interval` | 0 |
| nginx `proxy_read_timeout` | 1 h |

pgx cancels a query when its context ends. The request context stayed
alive, so no cancel was sent: either nginx's hour had not run out, or the
MCP handler does not end the request when the client goes away. This
needs checking in `internal/mcp`. `codegraph.Service.Grep` is the only
graph read that sets a `statement_timeout` (5 s).

### First measurements (`graph_perf.sh`)

Each case runs in a rolled-back transaction, under a deadline, twice in
one session (cold includes loading the graph into the backend; warm does
not). It runs in two modes: `owner` is the superuser, so RLS does not
apply; `app` is `cb_app` with `app.principal_id`, `app.org_id` and
`app.auth_method` set, as `postgres.WithActorTx` does.

| Case | Mode | Cold ms | Warm ms | Result |
| --- | --- | --- | --- | --- |
| `traverse_small`: `extract/link.go`, in, depth 1 | owner | 2,709 | 2,737 | 5 nodes |
| | app | 20,974 | 23,002 | 5 nodes |
| `path_pos`: `internal/mcp` → `internal/memory`, two hops | owner | 2,672 | 2,686 | **query memory limit**: 97 MB needed, 64 MB allowed |
| | app | > 20,000 | > 20,000 | timeout |

- **About 2.7 s floor without RLS,** even warm and for 5 nodes. (Wrong:
  an artifact of the harness rolling back; see "A harness artifact".)
- **About 20 s more with RLS,** whatever the result size. The visibility
  cost looks proportional to the projection, not to the traversal.
- **A two-hop path exceeds `graph.query_memory_mb` (64)** without RLS.
  `directedPath` turns SQLSTATE 54000 into `errQueryLimit` ("limited"),
  so a resource limit and "no path" can look alike to a caller. Check
  what `graph_path` reports when `Limited` is set.

### The likely cause: one projection for every graph

`graph.list_graphs()` shows one projection, `default`: global,
`csr_readonly`, with no tenant. It is built over all of `code_nodes` and
`code_edges`:

| | Nodes | Edges |
| --- | --- | --- |
| Whole projection | 1,218,350 | 4,397,659 |
| Reference tier (dependency graphs) | 953,874 (78%) | |
| `codeboard` main | 27,932 (2.3%) | 125,880 (2.9%) |

Each query pays for a projection 40 times the size of the graph it is
asking about, and under RLS that cost is paid again for visibility.
`graph.tenant_setting` is empty and `graph.enforce_tenant_scope` is on,
so pgGraph's tenancy is available but unused. Partitioning the projection
by `graph_id` (or by org) would bound each query by its own graph.

### Graph busy during maintenance

While `graph.maintenance()` runs after an ingest, pgGraph refuses
queries with SQLSTATE 55P03 ("Another graph maintenance operation or
registered source transaction is active") after about 3 s, whether or not
`graph.operation_timeout_ms` is set. Seen at 12:00 UTC, with maintenance
2 minutes into a full re-ingest. Every graph tool fails for the whole
maintenance window. `codegraph.Service.read` now reports this as
`ErrGraphBusy` ("try again in a minute"), not as a timeout.

Full re-ingests were frequent this morning for a reason outside the
server. The client daemon started on 30 Nov runs a binary from before
extractor 103. It logged "a newer client connected; draining" at 06:04
but kept syncing this worktree for another session, and since the
server's graph was at 103, each of its syncs was a full re-ingest at 102
(06:54, 06:57). Clients at two extractor versions on one worktree make
the graph flip, and every flip pays a full ingest and maintenance.

### Hypotheses for the diagnostic

The outcomes are in Results: 1 holds; 2 holds for the size-bound part
but tenancy does not cut the RLS cost; 3 holds only under RLS; 4 is done.
A fifth, filtering on `graph_id`, made no difference.

1. **RLS visibility is evaluated across the whole projection on every
   query.** Test: `traverse_small` in app mode against graphs of different
   sizes, and with the reference tier's rows excluded (on a copy of the
   database, not the LAN stack).
2. **The global projection sets the 2.7 s floor and the path memory.**
   Test: pgGraph tenancy keyed on `graph_id` (`graph.tenant_setting`), on
   a copy. Expect the floor and `query.paths` memory to scale with the
   graph's size.
3. **Negative searches run until a limit, and the limits are high.** A
   path that does not exist explores up to `graph.query_work_limit` (10 M
   expansions) or `graph.max_nodes` (100 k) on a 1.2 M-node projection.
   Test: `path_neg` with `TIMEOUT_MS` at 60 s and 300 s, and the work
   counters, if pgGraph exposes them.
4. **No deadline reaches the database.** Independent of 1 to 3. Set
   `SET LOCAL statement_timeout` and `graph.operation_timeout_ms` per tool
   call (as `Grep` does), and `client_connection_check_interval`. Check
   that the MCP request context is cancelled when the client disconnects.

### Running it

```sh
research/scripts/graph_perf.sh                     # every case, 60 s deadline
TIMEOUT_MS=300000 research/scripts/graph_perf.sh path_neg
EXPLAIN=1 research/scripts/graph_perf.sh traverse_small   # writes .plan files
GRAPH=<uuid> research/scripts/graph_perf.sh        # another graph, e.g. forgejo
```

Every case costs up to 4 × `TIMEOUT_MS` of one CPU on the shared LAN
database (two modes, cold and warm). The full default run is at most 20
minutes. Run hypotheses 1 and 2 on a copy: they change the projection.
