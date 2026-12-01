# Graph query performance: prep notes, 2026-12-01

The groundwork for diagnosing slow `graph_path` and `graph_affected` calls
on the LAN stack. Nothing has been changed on the server. The harness is
`research/scripts/graph_perf.sh`. The results it wrote are next to this
file.

## What happened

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

## Why nothing stopped them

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

## First measurements (`graph_perf.sh`)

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

- **About 2.7 s floor without RLS,** even warm and for 5 nodes. Loading
  the graph is not the cost.
- **About 20 s more with RLS,** whatever the result size. The visibility
  cost looks proportional to the projection, not to the traversal.
- **A two-hop path exceeds `graph.query_memory_mb` (64)** without RLS.
  `directedPath` turns SQLSTATE 54000 into `errQueryLimit` ("limited"),
  so a resource limit and "no path" can look alike to a caller. Check
  what `graph_path` reports when `Limited` is set.

## The likely cause: one projection for every graph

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

## Hypotheses for the diagnostic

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

## Running it

```sh
research/scripts/graph_perf.sh                     # every case, 60 s deadline
TIMEOUT_MS=300000 research/scripts/graph_perf.sh path_neg
EXPLAIN=1 research/scripts/graph_perf.sh traverse_small   # writes .plan files
GRAPH=<uuid> research/scripts/graph_perf.sh        # another graph, e.g. forgejo
```

Every case costs up to 4 × `TIMEOUT_MS` of one CPU on the shared LAN
database (two modes, cold and warm). The full default run is at most 20
minutes. Run hypotheses 1 and 2 on a copy: they change the projection.
