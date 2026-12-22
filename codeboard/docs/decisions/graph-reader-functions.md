# Decision: graph traversal through reader functions

Status: accepted, 2026-12-01. Built in migration `00051`
(`cb_graph_readable`, `cb_graph_traverse`, `cb_graph_shortest_path`, owned
by `codeboard_graph_reader`); `internal/codegraph` traverses and finds
paths only through them. Adversarial tests:
`integration/security/graph_tenancy_test.go`. The measurements behind it
are in `research/perf/graph-queries-2026-12-01.md`.

## Problem

pgGraph answers a loaded graph in milliseconds when the reading role
bypasses row-level security. Codeboard reads as `cb_app`, which does
not, and pgGraph's default `graph.rls_mode = enforce` intersects the
topology with the caller's visible rows on every query. On the LAN copy:

| | RLS bypassed | `cb_app` |
| --- | --- | --- |
| Small traverse | 11 ms | 21 s |
| Hub traverse, depth 3 | 17 ms | over 60 s |
| `graph_path` with no path | 3 ms (without the dependency tier) | over 60 s |

That is why `graph_path` and `graph_affected` time out, and why the rules
proposed in `code-graph-rules.md` cannot be checked through the graph.

## What does not work

- **`graph.rls_mode = legacy_bypass` for the app role.** pgGraph refuses
  it to any non-superuser at query time ("Permission denied for table
  configuration parameter"), even with its `admin` grant.
- **pgGraph tenancy alone.** With `graph_id` as the tenant column,
  traversals stay in one graph, but under `enforce` the RLS cost does not
  change.
- **A `graph_id` filter.** It made no difference.

## Proposal

Traversal and shortest path go through `SECURITY DEFINER` functions
owned by a `NOLOGIN BYPASSRLS` role. As tested:

1. **The function checks access itself** (`cb_graph_readable`), with the
   predicates of the policies it bypasses: `code_graphs.app_select`
   (`scope_access` for `cb_principal()`), `scope_access.app_select`
   (`cb_org_ok`) and `app_select_reference` (the dependency tier). A graph
   the caller cannot read, an unknown graph id and a missing identity
   are all refused with `insufficient_privilege`, which reveals nothing
   about which graph ids exist.
2. **The function names the tenant itself.** It sets `app.graph_tenant`
   to the graph it has just checked, so nothing upstream chooses it.
3. **It pins the settings a caller could relax.** `graph.tenant_setting`,
   `graph.enforce_tenant_scope` and `graph.enabled` are user-settable, so
   the function sets them in its own definition (`SET` clauses), which
   override what the calling transaction set.
4. **pgGraph tenancy keeps the search in the graph.** `code_nodes` is
   registered with `tenant_column := 'graph_id'` (migration 00011's
   registration otherwise).
5. **It drops what is not in the graph.** Traversal results are joined
   to `code_nodes` of that graph. A shortest path that leaves the graph
   anywhere is discarded whole: pgGraph 1.2.1 does not apply tenancy to
   `shortest_path` (it followed an edge into another tenant's graph in
   the test), and dropping just the foreign nodes would leave a
   misleading partial path.
6. **The app role keeps RLS.** It gets `EXECUTE` on the two traversal
   functions only. It cannot call the access check directly, become the
   owner role, or redefine the functions. Calling pgGraph directly still
   applies its RLS.

On the copy, through the functions as `cb_app`, the hub traverse takes
12.7 ms warm, and a shortest path 4 to 8 ms.

## The adversarial tests

`graph_tenancy_test.go` builds the design in its own database: it plants
an edge from one tenant's graph into another's (with the
`code_edges_same_graph` trigger briefly disabled), registers the graph
with tenancy and installs the functions. Then:

- **`TestGraphReaderConfinesTraversal`:** traversal and shortest path
  stay in the graph across the planted edge, and a seed from another
  graph reaches nothing.
- **`TestGraphReaderAccessMatchesRLS`:** for every principal and graph,
  the function allows exactly what RLS on `code_graphs` allows. This is
  what catches the copied predicates drifting from the policies.
- **`TestGraphReaderResistsTheCaller`:** the caller setting the tenant
  to another graph, relaxing `enforce_tenant_scope`, renaming or
  clearing `tenant_setting`, or turning pgGraph off changes nothing.
  Impersonation through `app.principal_id` still works, as it already
  does under RLS (`TestIdentityVariableIsTheTrustBoundary`): the
  functions add no boundary below it, and no weaker one.
- **`TestGraphReaderOwnerIsOutOfReach`:** `SET ROLE`, `SET SESSION
  AUTHORIZATION`, redefining the access check and `ALTER ROLE …
  BYPASSRLS` all fail for the app role.
- **`TestPgGraphShortestPathIgnoresTenancy`:** pins the pgGraph
  behaviour that point 5 works around, so an upgrade that fixes it
  shows.

Two mutations were checked: an access check that always passes fails two
tests, and functions that do not pin the settings fail three.

## Costs and risks

- **The access check is a copy of the policies.** Any change to
  `code_graphs`, `scope_access` or the reference-tier policies must change
  `cb_graph_readable` too. `TestGraphReaderAccessMatchesRLS` fails when
  they diverge, but only for the principals in the test's world. Add
  principals to that list when new access paths appear.
- **A `BYPASSRLS` role exists.** It cannot log in, owns only these
  functions, and the app cannot assume it. A bug in a function body is a
  cross-tenant read, so each function stays small and is covered here.
- **Tenancy changes every direct pgGraph call.** With a tenant column,
  pgGraph refuses tenant-less queries. Every `graph.traverse` and
  `graph.shortest_path` call in `internal/codegraph` has to move to the
  functions in the same change, and the existing traversal security
  tests (`TestCodeGraphTraversalFollowsScopeAccess`) move with them.
- **The dependency tier stays in the projection.** It is still 78% of
  the rows. It no longer costs RLS time, but it still costs load time
  (3 to 5 s per backend) and query memory (`shortest_path` without RLS
  needed 97 MB on the full copy, over pgGraph's 64 MB).

## As built

- **Migration `00051`** re-registers `code_nodes` in place
  (`remove_edge`, `remove_table`, `add_table` with the tenant column,
  `add_edge`, `build`), so the grants on the default graph stay. It
  creates the owner role, or, where migrations run as a non-superuser,
  checks the one a superuser created (`docs/operations/deploy.md`), and
  refuses a role with any attribute but `BYPASSRLS`.
- **`cb_graph_shortest_path` takes edge kinds** (`NULL` for all), as
  `shortestPathKindsSQL` did, and returns its steps in order.
- **`internal/codegraph`:** `traverseSQL` and the shortest-path queries
  call the functions with the graph `read` resolved. No code calls
  `graph.traverse` or `graph.shortest_path` directly; `graph.search`,
  which nothing in the server calls, is refused without a tenant.
- **Tests:** `graph_tenancy_test.go` attacks the migration's functions;
  `TestGraphReaderPrivileges` pins the role's attributes, the functions'
  owner and that only `codeboard_app` may execute the two traversal
  functions. The older traversal tests (`TestCodeGraphTraversalFollowsScopeAccess`
  and the integration fixture's `reachable`) go through the functions.
- **Upgrade order:** once `00051` has run, a server that still calls
  pgGraph directly gets refusals for traversals and paths until it is
  upgraded.

- **`TestExtractAndIngestThisRepository`** runs in about 32 s, down from
  128 to 355 s, without the `QueryTimeout` opt-out it needed. Its "no
  directed path" checks now name code edge kinds: once nothing cut the
  search short, pgGraph found a real 12-hop path through containment and
  a decision record that names the alert.

- **Migration `00052`** gives `cb_graph_shortest_path` 256 MB of pgGraph
  query memory (`graph.query_memory_mb`, default 64). pgGraph's path search
  reserves memory for the whole projection, not the path: on the LAN's
  1.2 M nodes every search wanted about 97 MB, so after `00051` each one
  failed at once. Under RLS the same searches had returned, slowly.
  `TestGraphReaderPrivileges` checks the function's settings.

Still to do: measure on the LAN after deploying.
