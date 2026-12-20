# Decision: graph reads that do not wait for maintenance, and a projection without the dependency tier

Status: accepted, 2026-12-01, in two parts. Part 1 (reads from the last
built projection, with a staleness flag) is built: migration `00053`. Part
2 (the dependency tier in its own projection) is built: migrations `00054`
to `00056`, not yet deployed (see "Part 2 as built"). It follows `graph-
reader-functions.md`, which removed pgGraph's per-query RLS cost. The
measurements are in `research/perf/graph-queries-2026-12-01.md`.

## Problem

After migrations `00051` and `00052`, a graph read on the LAN stack takes
12 to 19 ms once the graph is loaded and its pending changes are applied.
Three costs remain, and they are now what agents see.

1. **Pending changes are replayed by every reader.** pgGraph's default
   `graph.query_freshness = apply_pending_sync` makes each backend apply
   the sync log rows written since the last `graph.maintenance()` before
   it reads. On a copy of the LAN database that cost about 60 ms per row:

   | Rows pending since maintenance | First read in a backend | Second read |
   | --- | --- | --- |
   | 0 | 2.9 s (loading the graph) | 12 ms |
   | 1,000 | 62 s | 13 ms |
   | 5,000 | more than 120 s | not reached |

   The graph worker lets up to 20,000 rows or 2 minutes accumulate before
   it maintains (`CODEBOARD_GRAPH_MAINTAIN_ROWS`, `_AFTER`), and a pooled
   connection that has not read for a while replays all of them.
2. **Maintenance refuses reads.** While `graph.maintenance()` runs, a read
   under `apply_pending_sync` fails with SQLSTATE 55P03 ("Another graph
   maintenance operation or registered source transaction is active")
   after about 3 s. `codegraph.Service.read` reports it as `ErrGraphBusy`.
3. **Maintenance rebuilds everything.** It rebuilds the whole projection
   for any change: 1.2 million nodes and 4.4 million edges, of which the
   dependency tier is 78%. On the copy that took about 90 s, and 2 to 3
   minutes on the LAN while it was serving. In `maintain.go` the same
   operation is recorded at 15 s for 272,000 nodes, before the tier
   existed. One busy session committing every few minutes kept the LAN
   in maintenance most of the time (13:44 to 14:00 on 2026-12-01).

## Part 1: read the last built projection

The reader functions set `graph.query_freshness = off` alongside the
tenancy settings they already pin. A read then uses the projection the
last maintenance built and replays nothing. On the copy, during a
running maintenance:

| | Default freshness | `query_freshness = off` |
| --- | --- | --- |
| Read during maintenance | refused (55P03) after 3.3 s | 3.4 s cold, 18 ms warm |

**What a stale read returns.** It returns the topology as of the last
maintenance, joined to the graph's current `code_nodes`:

- Nodes deleted since are dropped by the join.
- Nodes added since are missing.
- Edges changed since are as they were.

The answer is never another graph's (tenancy still applies) and never a
node the caller cannot read. It can be up to one maintenance cycle old.

**Reporting it.** An agent must know when an answer may lag. After each
`graph.maintenance()`, the graph worker records how far the projection
reaches in the sync log, in `code_graph_projection`. It reads this from
its own connection's `graph.sync_health()`, where maintenance leaves the
backend at the head of what it folded. pgGraph itself keeps it only in the
generation's manifest on disk: `graph._projection_generations` was empty
in a test database and on the copy. `cb_graph_stale(graph)` is true when
a sync-log row past that point inserts or deletes one of the graph's
nodes or changes one of its edges. Node updates are the worker's analytics
columns and do not count. It takes 4 ms on the LAN. `graph_traverse`,
`graph_affected` and `graph_path` return `stale: true`, and their
descriptions say what it means.

**A node the projection does not have yet.** pgGraph raises `Node not
found` (P0002) for a seed or a path end added since the last maintenance.
The reader functions return nothing for it, and the read is marked
stale.

**Tests.** Test databases set `codeboard.graph_freshness =
'apply_pending_sync'` (`internal/testdb`), which the reader functions
honour, so tests that query straight after an ingest need no graph
worker. `TestGraphReadsLastProjection` covers the production path for its
own role: before maintenance a read misses the new call and is stale;
after a graph worker pass (`Maintainer.RunOnce`) it has it and is not.
The setting can only make a transaction's own reads slower and fresher.

Considered and rejected:

- **Fall back to `off` only on 55P03.** This keeps freshness when it is
  cheap, but cost 1 (minutes of replay) remains in every gap between
  maintenances, which is most of the time.
- **Maintain after every change** (`MAINTAIN_AFTER=0`). With today's
  projection this is 90 s or more per change, and it refuses reads all
  the while. Part 2 makes it cheaper; it is not a fix on its own.

## Part 2: the dependency tier in its own projection

pgGraph splits a projection only by registered table:
`graph.create_row_predicate_subgraph` is not implemented (it always fails
with 0A000/PG018, "row-predicate subgraphs are not supported"), and its
documentation says to use separate source tables when rows must be
filtered. A named graph (`graph.create_graph`, `graph.add_table_to_graph`)
over the tier's own tables would leave the default projection with about
265,000 nodes. On the copy without the tier:

- the graph loaded in 0.4 s instead of 3 to 5 s;
- `shortest_path` fit in the default 64 MB;
- `graph.build()` took 20 s.

Maintenance should scale the same way, to roughly a fifth or a sixth.

Ways to give the tier its own tables:

- **Partition `code_nodes` and `code_edges` by tier.** Postgres requires
  the partition key in every unique constraint, so `code_nodes.id` loses
  its own primary key. Every foreign key to it (`code_edges`,
  `code_external_refs.resolved_node`, embeddings, callback summaries)
  would have to carry the key too.
- **Separate tables for the tier** (`reference_nodes`,
  `reference_edges`). The reference worker writes only there, and tenant
  graphs never contain tier rows. External references already point from
  tenant nodes to tier nodes. That foreign key would point at the new
  table.

**A backend loads one graph at a time.** pgGraph's
`graph.select_graph()` is per session and clears the backend's loaded
engine when the graph changes. Dependency tools (`graph_node` with a
`dependency`, upgrade impact) would need their own connection pool, or
pooled connections would reload a graph on every switch.

### Measured (2026-12-01, `research/scripts/tier_projection.sh`)

On the `codeboard_perf` copy, with the tier's rows moved into their own
tables and registered as a named graph `reference`
(`research/perf/tier-projection-2026-12-01.txt`):

| | Full projection (today) | Default graph without the tier | Tier as named graph |
| --- | --- | --- | --- |
| Size | 1.22 M nodes, 4.40 M edges | 267 k, 913 k | 954 k, 3.49 M |
| Build | not timed | 17 s | 63 s |
| `graph.maintenance()`, 1,000 pending | 94 s, 89 s | 18 s, 20 s | not applicable |
| `graph.maintenance()`, 20,000 pending | not timed | 17 s | not applicable |
| First read in a backend (load) | 3 to 5 s | 0.45 s | 2.1 s |
| Warm read | 12 to 19 ms | 4 ms | 8 ms |

Default maintenance stays at 15 s with the tier graph registered, even
when only the tier has changed: it does not rebuild the tier. The tier
graph is maintained separately, with `graph.maintenance_graph('reference')`
(63 s), and only the reference worker changes it. Fetching is off by
default.

Switching a backend between the graphs costs `select_graph` (20 to 60 ms)
and then a reload of the graph switched to: 2.1 s for the tier, 0.38 s
back to the default. Dependency reads therefore need their own
connections.

### Which tables: partitions, not separate tables

A survey of the code (2026-12-01) found that the tier has no code path of
its own:

- Ingest, graph-worker analytics, the embedding and similarity workers,
  and every MCP graph tool that takes `dependency` run on tier graphs
  through the same queries as tenant graphs: about 75 of the 93 queries on
  `code_nodes` and `code_edges`, in about 35 Go files.
- Five foreign keys point from tenant rows at tier nodes:
  `code_external_refs.resolved_node`, `code_callback_summaries.func_node`
  and `slot_node`, `code_edge_vias.via_node`, and the embeddings key.

Separate tables would split every one of those paths in two.
**Partitioning `code_nodes` and `code_edges` by tier**, one partition for
the reference organization's rows and one for everything else, leaves
every query on the parent tables as it is. (This section is the plan as
first written, by `org_id`. What was built partitions by a boolean and
keys the partitions differently: see "Part 2 as built".)

Checked with pgGraph 1.2.1, on small partitioned tables in the copy:

- Each partition registers as a source of its own named graph. pgGraph
  installs its sync triggers on the partitions.
- A row inserted through the parent is routed to its partition and lands
  in that partition's sync log.
- A traversal of each graph sees only its own partition.
  `maintenance_graph` maintains one graph alone.

What partitioning costs:

- **Primary keys.** Postgres requires the partition key in every unique
  constraint on the parent, so `code_nodes` becomes `PRIMARY KEY (id,
  org_id)`. Each partition can still have `UNIQUE (id)`, which pgGraph's
  single-column endpoints and per-partition foreign keys need.
- **Foreign keys.** Those from `code_edges` stay within a partition: an
  edge never leaves its graph, so it never leaves its tier. They move to
  the partitions. Those from other tables reference `(id, org_id)` on the
  parent, or the reference partition directly where a trigger already
  forces a tier node (`resolved_node`, `via_node`).
- **The reader functions.** `cb_graph_traverse` and
  `cb_graph_shortest_path` name the tenant partition for tenant graphs.
  For a dependency graph they select the `reference` graph, on a
  connection pool kept for dependency reads.
- **The migration rewrites both tables:** 1.3 GB and 1.8 GB on the LAN
  stack, with their indexes and foreign keys. It needs a maintenance
  window. Graph ingests and reads stop while it runs. Memory itself is
  unaffected.
- **The reference organization must exist** before a partition can name
  it, and `reference.InitTier` creates it after migrations. This is why
  the build partitions by a boolean set from `org_id` instead.

### Part 2 as built

**Migrations.**

- `00054` unregisters `code_nodes` from pgGraph.
- `00055` rebuilds `code_nodes` and `code_edges` in one transaction, as
  tables partitioned by a boolean `reference`. Writers set it from
  `org_id`: `org_id IS NOT DISTINCT FROM cb_reference_org()`. `org_id`
  itself cannot be the partition key, because the tier's organization
  does not exist until `reference.InitTier` runs, after migrations.
  Trigger `cb_code_partition_check` refuses a row of the wrong
  organization in either partition.
- `00056` registers `code_nodes_tenant` and `code_edges_tenant` as the
  `default` graph, and the `_reference` partitions as the graph
  `reference`. It also moves the projection watermark to
  `code_graph_projections`, one row per graph.

**Code.**

- The reader functions select the graph for the graph's tier.
- `codegraph.Service.DependencyPool` keeps dependency reads on their own
  connections. `serve` gives it four, from the app pool's configuration.
- The graph worker maintains `reference` when the tier's rows change,
  under the same `MaintainAfter` and `MaintainRows` gates.
- The six statements that write the tables set the tier flag, and their
  `ON CONFLICT` targets include it.

Measured on a copy of the LAN database (1.23 M nodes, 4.42 M edges, at
`00053`):

- `00055` took about 80 s and `00056` about 105 s. Building `reference`
  took 85 s of that, and `default` 19 s.
- Graph ingests and graph reads stop for those three minutes or so.
  Memory search, the portal's other pages and signals do not.

Found while building it:

- **Each partition needs its own single-column primary key.** With the
  parent's `(id, reference)` inherited, pgGraph logged composite keys,
  and its incremental replay ignored their deletes: a deleted edge stayed
  until the next full maintenance. The parents have unique keys and no
  primary key; each partition has `PRIMARY KEY (id)`.
- **pgGraph checks SELECT on a graph's source tables for the session's
  role**, not the function owner. Through the reader functions that is
  the app's login. So the app holds SELECT on the partitions. It has no
  policy there, so it reads no rows from them
  (`TestPartitionsShowTheAppNothing`).
- **pgGraph checks graph grants against the exact role, not its members.**
  A `user`-kind graph granted to `codeboard_graph` is invisible to the
  graph worker's login. `reference` is `global`, as `default` is.
- **`graph.maintenance()` maintains the selected graph.** The worker
  selects `reference`, maintains it (61 s on the copy), and selects
  `default` again. `graph.maintenance_graph()` also writes pgGraph's
  catalog, which the graph role may not.
- **Dependency graphs have through edges too.** The graph worker computes
  them for every graph. So `code_edge_vias` carries the edge's tier
  (`edge_reference`) for its foreign key, as `code_external_refs` does
  (`src_reference`).
- **`code_node_embeddings` keeps no foreign key to `code_nodes`.** A tier
  column there would mean updating 765,000 rows on the LAN, each through
  the HNSW index: 2.6 ms a row measured, over half an hour. Triggers keep
  the integrity instead. Deleting a node deletes its embeddings, and an
  embedding must name a node of its graph and scope, locked as the
  foreign key would have.

**Tests.**

- `TestDependencyGraphProjection` covers the production path:
  - the worker maintains `reference` once, and not again while the tier
    is unchanged;
  - a dependency read and a tenant read alternate on one connection;
  - a tier change makes only dependency graphs stale, until the worker
    maintains `reference`.
- The reader security tests, `TestPartitionsShowTheAppNothing` and the
  full suite pass.

### Next

1. Deploy in a maintenance window of about five minutes on the LAN.
2. Measure maintenance and freshness on the LAN with the tier split out.

## Consequences

- Graph reads stop waiting for maintenance and stop replaying the sync
  log. Their cost is the load per backend plus milliseconds.
- Answers can be one maintenance cycle old, and say so.
  `CODEBOARD_GRAPH_MAINTAIN_AFTER` becomes the freshness bound, and Part 2
  is what makes a short one affordable.
- `ErrGraphBusy` should no longer occur for reads through the reader
  functions. It stays for anything else that meets 55P03.
