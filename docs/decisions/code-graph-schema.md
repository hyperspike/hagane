# Decision: code graph schema

Status: accepted, 2026-11-26. Migrations `00010_code_graph.sql` (tables, RLS,
grants) and `00011_code_graph_register.sql` (pgGraph registration).

## Tables

| Table | Holds | Written by |
| --- | --- | --- |
| `code_repos` | A repository in a scope: name only, no remote URL | writers of the scope |
| `code_graphs` | One graph per (repository, ref): head commit, extractor, `state_version`, `analytics_due` | writers (head, version); worker (`analytics_due`) |
| `code_graph_commits` | Append-only log of ingests: commit, base commit, counts, client attribution | writers |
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
    `code_graph_commits` records which commits each graph went through.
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

- **Read access.** `codeboard_app` and `codeboard_worker` have:
  - USAGE on schema `graph`.
  - pgGraph's `read` privilege on the `default` graph.
  - SELECT on `graph._graphs`, `graph._sync_log` and `graph._sync_buffer`.
    pgGraph 1.2.1 reads these in the caller's role during traversal, and the
    docs don't mention it.
- **No admin rights.** Neither role is a graph administrator. They cannot
  register tables, build, vacuum or apply sync; `TestCodeGraphWriteBoundaries`
  checks `graph.build()` is refused.
- **Freshness.** Committed writes reach readers through the sync triggers and
  pgGraph's default `query_freshness = apply_pending_sync`.
- **Maintenance still to do.** Periodic `graph.run_scheduled_maintenance()`
  is not yet wired up, and needs a `build`-privileged connection.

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
