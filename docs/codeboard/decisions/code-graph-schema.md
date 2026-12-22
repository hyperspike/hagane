# Decision: code graph schema

Status: accepted, 2026-11-26. Migrations `00010_code_graph.sql` (tables, RLS,
grants) and `00011_code_graph_register.sql` (pgGraph registration).

## Tables

| Table | Holds | Written by |
| --- | --- | --- |
| `code_repos` | A repository in a scope: name only, no remote URL | writers of the scope |
| `code_graphs` | One graph per (repository, ref): head commit, extractor, `state_version`, `analytics_due` | writers (head, version); worker (`analytics_due`) |
| `code_graph_commits` | Append-only log of ingests: commit, base commit, `state_version`, counts, client attribution | writers |
| `code_blobs` | Redacted source files of scopes in `full` source mode, by scope and SHA-256; file nodes name theirs in `attrs.blob` (`00023`; `source-on-server.md`) | writers; purged on mode changes and by the graph worker |
| `code_graph_changes` | Append-only change log of each ingest: nodes and edges added, removed or changed, by key (`00019`; `code-graph-cycles-and-diff.md`); rows past `code_change_log_settings.retention_days` are pruned (`00021`) | the ingest that logged it; the graph worker prunes |
| `code_nodes` | Files, symbols, rationale and document nodes: extractor `key`, kind, name, path, lines, signature, summary, `attrs`, plus analytics columns (`community`, `degree`, `hub_score`) | writers; worker (analytics columns only) |
| `code_edges` | Directed edges: `kind` (graphify relation), `provenance` (`extracted`, `inferred`, `ambiguous`), `confidence` 0-100, `origin_path`, `line` | writers |

## Decisions

- **Branch-head graphs, not per-commit snapshots.**
  - Each (repository, ref) graph tracks that ref's head.
  - On a commit, the client sends the changed files' nodes and edges.
  - Ingest does four things:
    - Upserts nodes by `(graph_id, key)`.
    - Deletes nodes of changed files whose keys disappeared.
    - Replaces edges by `origin_path`.
    - Logs the commit and advances `head_commit` and `state_version`.
  - Because node ids are stable, edges from unchanged files into a changed
    file survive.
  - Storing per-commit copies would multiply storage by history length.
    Temporal validity columns would not model branches. pgGraph cannot
    traverse a row-filtered subgraph (`PG018`) either.
  - Querying the graph as of an older commit is therefore out of scope.
    `code_graph_commits` records which commits each graph went through,
    and `code_graph_changes` what each changed, which is enough to diff
    two commits (`graph_diff` with `since`).
- **Concurrent ingests are serialized optimistically.** An ingest names the
  `state_version` it built on. Two clients pushing the same branch are
  serialized: the loser re-extracts against the new head.
- **One node table and one edge table.**
  - Files are nodes (`kind = 'file'`). Imports, contains and defines edges
    connect files and symbols without a second node table.
  - pgGraph resolves each endpoint through exactly one single-column foreign
    key (`code_edges.src`/`dst` → `code_nodes.id`). It rejects a second,
    composite FK on the same column.
  - "Both endpoints are in the edge's graph" is enforced by the
    `cb_code_edges_same_graph` trigger instead. It is `SECURITY DEFINER`, so
    the check cannot be passed by hiding a node from the caller with RLS.
- **Opaque UUID primary keys.**
  - pgGraph's `graph._sync_log` and `graph._sync_buffer` record the primary
    keys of changed rows across all tenants. RLS does not filter them, and
    every graph reader must be able to SELECT them.
  - So keys never carry paths or names. The extractor's identity is `key`, an
    ordinary RLS-protected column.
- **Same RLS model as memories** (`docs/decisions/rls.md`).
  - Readable scopes (including inherited ancestors) can read graph data.
  - Writes need rank ≥ 2 on the owning scope.
  - The operator bypasses RLS. The worker reads everything and updates only
    analytics columns.
  - Column grants keep `org_id`, `scope_id`, `graph_id`, `key`, `created_by`
    and `src`/`dst` immutable for the app role.
  - Graph rows are a derived projection, not history, so writers may DELETE
    them. The ingest log is append-only for everyone, operator included.
- **One pgGraph graph for all tenants.**
  - The `default` graph covers `code_nodes` and `code_edges`.
  - Traversal stays inside one code graph because edges never cross graphs.
  - Visibility comes from RLS, which pgGraph applies per caller.
  - `graph_id` and `kind` are registered as filter columns.
  - pgGraph's documentation suggests one graph per tenant for hard isolation.
    Reconsider that if one backend's memory for the whole graph
    (`graph.memory_limit_mb`) becomes the constraint.
- **Registration runs outside a transaction** (`-- +goose NO TRANSACTION`).
  `graph.build()` fails with `55P03` while the caller holds write locks on
  registered tables, which `00010`'s transaction would.

## Runtime privileges for pgGraph

- **Read access.** `codeboard_app` has (`00011`; the embedding worker's
  copy was revoked in `00012`):
  - USAGE on schema `graph`.
  - pgGraph's `read` privilege on the `default` graph.
  - SELECT on `graph._graphs`, `graph._sync_log` and `graph._sync_buffer`.
    pgGraph 1.2.1 reads these in the caller's role during traversal, and the
    docs don't mention it.
- **No admin rights for the app.** It cannot register tables, build, vacuum,
  apply sync or run maintenance (`TestCodeGraphWriteBoundaries`,
  `TestGraphRoleIsNarrow`). Only `codeboard_graph` is a graph administrator.
- **Freshness.** Committed writes reach readers through the sync triggers and
  pgGraph's default `query_freshness = apply_pending_sync`.
- **Maintenance must follow each ingest.** Measured with a full ingest of
  32,000 nodes and 60,000 edges (92,000 sync-log rows):

  | Step | Time |
  | --- | --- |
  | Ingest | 6.1 s |
  | `graph.apply_sync()` | 13.7 s |
  | Each traversal while the changes sit in the overlay | ~5.7 s |
  | `graph.maintenance()` (rebuilds the base) | 0.85 s |
  | Traversal afterwards | 145 ms |

  A 20-file incremental ingest takes about 100 ms. Readers must not pay
  for the overlay, so something has to run `graph.maintenance()` after
  ingests. `code_graphs.analytics_due` marks graphs that changed.
- **The sync log must be pruned, and maintenance alone does not do it**
  (verified against 1.2.1, 2026-11-28).
  - `graph._sync_log` keeps a full JSON image of every changed node and
    edge. `maintenance()` folds rows into the base but deletes none.
  - Rows are deleted only by `maintenance()` and `projection_gc()`, and only
    through a floor proven by positive evidence: the lowest
    `applied_sync_id` among unexpired heartbeats in
    `graph._sync_watermarks`. Heartbeats last five minutes and are written
    only by `graph.status()` and `graph.sync_health()`, which Codeboard's
    readers never call. So nothing was ever pruned. On the LAN server the
    log reached 24 million rows and 18 GB in a day and filled the disk.
    `projection_gc()` also removed 656 obsolete generation files (9 GB).
  - The graph worker therefore keeps one connection of its own. Maintenance
    leaves that backend at the head of the log; `sync_health()` there
    records the heartbeat, and `projection_gc()` prunes through it
    (`Maintainer.maintain`).
  - A connection on which maintenance has not run must never heartbeat.
    Its `applied_sync_id` is 0, which blocks every prune for five minutes.
  - pgGraph also keeps rows until the cluster's oldest transaction is
    newer than the published generation (`generation_visibility`), so the
    worker retries the prune on later passes.
  - Readers stay safe. One with a live heartbeat holds the floor down. One
    whose heartbeat expired reloads the generation maintenance published,
    which starts at the floor, before replaying (otherwise it would fail
    with PG022).
  - Migration 00031 grants the graph role what `projection_gc()` does as
    the caller: it reads the retention catalog, deletes log rows and moves
    `graph._graphs.sync_log_pruned_before_id`.
  - Maintenance takes `SHARE NOWAIT` locks on `code_nodes` and `code_edges`,
    so any open write defers it (55P03). Under constant ingests it can
    starve. The worker logs a warning after ten minutes of deferral.
- **Maintenance waits for a backlog** (2026-11-28).
  - `graph.maintenance()` rebuilds the whole projection, every repository
    on the server, whatever changed. On the LAN server that took 15.5 s,
    12.3 s of it CPU, for 272,000 nodes and 930,000 edges. That was about
    90% of the database's time, and its table locks made ingests wait.
  - A typical incremental ingest changes about 440 rows and adds about
    6,000 sync log rows (edges are rewritten per file); a full ingest adds
    about 225,000.
  - The graph worker now folds pending changes in when any of these hold:
    - the oldest change is `CODEBOARD_GRAPH_MAINTAIN_AFTER` old (default
      2 minutes);
    - `CODEBOARD_GRAPH_MAINTAIN_ROWS` rows are pending (default 20,000,
      about 1.2 s per traversal by the measurement above);
    - `sync_health()` reports `maintenance_recommended`.
  - A full ingest is therefore folded at once, and a burst of incremental
    ones costs one rebuild. Meanwhile traversals replay the pending rows
    (`apply_pending_sync`), so they are never stale.
  - The backlog is read from the worker's own connection, whose engine
    sits where its last maintenance left it. A connection that has not
    maintained is never asked: it would count every row, and its heartbeat
    at 0 would block pruning.
  - Pruning is unchanged: it runs after each maintenance, and the floor
    stays at that maintenance's position.
- **Who can run maintenance (verified against 1.2.1):**
  - pgGraph's per-graph `build` grant is not enough for the `default` graph.
  - A `SECURITY DEFINER` wrapper owned by a superuser also fails with PG002.
    pgGraph appears to check the session's login role rather than the
    effective one.
  - What works is a login role with graph admin (CREATE on schema `graph`),
    table-level SELECT on `code_nodes` and `code_edges`, and an RLS policy
    that reads all rows. It needs no trigger privileges.

## Graph maintenance role (migration 00012)

- **`codeboard_graph`** is a separate login role used only by
  `codeboard graph worker`. It has exactly the privileges above, plus SELECT
  and UPDATE on `code_graphs.analytics_due` and UPDATE on the `code_nodes`
  analytics columns. The analytics privileges `00010` gave the embedding
  worker were moved here, and the worker lost all access to code graphs.
  Migration `00014` later gave it a narrower read-only slice (node text and
  graph versions) to embed symbols; see `code-embeddings.md`.
- **Each pass** of the worker (`internal/codegraph.Maintainer`):
  - claims graphs with `analytics_due` (`FOR UPDATE SKIP LOCKED`, so an
    ingest in progress is skipped);
  - recomputes node degrees and Leiden communities
    (`docs/decisions/code-graph-communities.md`), writing only changed
    values, each graph under its own savepoint;
  - clears the marks of the graphs that succeeded and commits. A graph whose
    refresh fails is rolled back to its savepoint and keeps its mark; it is
    logged (`graph analytics refresh`) and not claimed again for 30 s,
    doubling on each further failure up to 15 minutes. One bad graph used to
    roll back the whole batch every pass, so no graph's analytics finished;
  - runs `graph.maintenance()` outside the transaction.
  It retries maintenance on every pass until it succeeds, including once at
  startup, and treats `55P03` (writers active) as "try again next pass".
- **Hub scores and communities** are filled in by the worker: hub scores
  are PageRank over dependency edges (`code-graph-communities.md`).
  Degree is what graphify's "god nodes" rank by.
- **Planted functions in schema `graph`.** CREATE on schema `graph` also
  lets the role create objects there. A better-matching overload of a
  pgGraph function, such as `graph.traverse(regclass, text)`, would then run
  inside the app role's transactions under the requesting user's identity.
  The `cb_guard_graph_schema_ddl` event trigger rejects DDL in schema `graph`
  unless `current_user` is a superuser. That still allows pgGraph's own DDL,
  because it runs inside pgGraph's `SECURITY DEFINER` functions as the
  extension owner. `TestGraphRoleIsNarrow` covers it; removing the trigger
  makes the test fail.
- **Residual risks:**
  - As a graph administrator, the role can still call pgGraph's admin
    functions (`reset`, `remove_table`, `remove_edge`, …). Misuse breaks
    traversal until an operator re-runs migration `00011`'s registration;
    it does not expose data, since topology reads still apply the caller's
    RLS.
  - The event trigger needs a superuser to create. Deployments that migrate
    as a non-superuser must create it by hand (`docs/operations/deploy.md`).
  - Server code that calls pgGraph should pass arguments with the exact
    declared types (`oid`, `text`, …) as defence in depth.

## Dropping a graph

Added 2026-11-28 (migration `00033`, `internal/codegraph/drop.go`). A scope
maintainer can drop a repository's graph at one branch, or at every branch,
from the portal (`POST /graphs/drop`).

- **What goes.** The graph's nodes are deleted, and with them its edges,
  external references and embeddings. Its stored layout is deleted too.
- **What stays.** The `code_graphs` row stays with no head commit, its
  extractor cleared and its state version advanced. `code_graph_commits`
  and `code_graph_changes` refer to the row and are append-only, so the
  ingest history is kept. The change log is kept until its retention runs
  out, as for any graph. `code_repos` rows stay as well.
- **Hidden, not refused.** `ListCodeGraphsInScope` leaves out graphs with no
  head commit, so listings and graph tools treat a dropped graph as absent.
  Nothing stops a client from syncing it again. Its next incremental ingest
  conflicts on the empty head, so it sends a full extraction and the graph
  returns with the same id. Stopping a repository from syncing is a separate
  decision, not yet made.
- **Authorization.** The service requires maintainer on the owning scope;
  inherited roles are refused, as for ingest. At the database level a writer
  may already replace a graph's contents, so the deletes run under the
  existing writer policies. The layout stays the graph worker's to write, and
  the app role still has no `DELETE` on `code_graph_layouts`. The SECURITY
  DEFINER function `cb_drop_code_graph_layout` deletes one graph's layout,
  only when that graph has no head commit and the caller is a writer on its
  scope.
- **Concurrency.** The drop locks the graph rows as ingest does, so a drop
  and an ingest of the same graph run one after the other.

## Next steps

- **pgGraph quirks the query layer works around.**
  - `shortest_path` with a NULL edge-type list matches nothing, so
    unrestricted paths call the overload without one.
  - Traversal rejects edge kinds it has never seen, so requested kinds are
    first narrowed to those present in the graph.
  - Both calls pass every argument with its exact declared type.
- **Helm chart.** Add a Deployment for `codeboard graph worker` (one
  replica), like `deployment-mirror.yaml`.
- **Edge diffing.** Ingest currently deletes and reinserts a changed file's
  edges, giving them new ids and sync-log rows even when they are unchanged.
  Diffing would cut sync churn.
- **Re-resolving unchanged files is the client's job.** Edges from unchanged
  files whose targets did not exist before are not re-resolved by the server.

## Tests

`integration/security/codegraph_test.go`:

- **Traversal and shortest paths** through pgGraph never reach:
  - another tenant;
  - a sibling project;
  - a project under a non-cascading team membership;
  - a principal with no membership.
- **`graph.search`** stays inside the caller's scopes too.
- **Organization access.** A cascading organization maintainer can read a
  project's graph.
- **Freshness.** Rows committed after the migration's build are visible
  without a rebuild.
- **Writes** need writer rank on the owning scope. Attribution cannot be
  forged, edges cannot cross graphs or scopes, and identity columns cannot be
  changed.
- **Ingest log.** It cannot be updated, deleted or truncated, even by the
  operator.
- **Worker** writes analytics columns only.

Mutation check: replacing the node and edge read policies with `USING (true)`
fails all isolation assertions in `TestCodeGraphTraversalFollowsScopeAccess`.
