# Decision: groups (hyperedges)

Status: accepted, 2026-11-27. Code: `internal/codegraph/groups.go`,
`internal/extract/remote.go` (flows), `internal/extract/cochange.go`
(change sets). Queries: `CodeGroupsOf`, `CodeGroupMembers`. Surfaced by
`graph_node`, `graph_affected` and `graph_impact` as `groups`.

graphify records hyperedges, relations among three or more nodes that no
edge between two says, which an LLM proposes from documents and code
(`graphify-parity.md`, gap 5). Codeboard sends no source to a model, so
its groups come from what the extractors already know.

## Decisions

- **Representation:** a group is a node, with a `member` edge (inferred)
  to each member, as change pairs are (`co-change.md`). No schema change.
  `member` is not a dependency kind; degree, communities, hub scores,
  the change log, graph diffs, surprising connections and mixed paths
  leave it out, and `graph_hubs` and the report leave group nodes out.
- **Endpoint flows** (`flow`, in `.codeboard/flows`, key
  `flow:<endpoint key>`): for each rpc, OpenAPI operation or route that
  code outside tests calls, the endpoint, its handlers, its callers (at
  most 50) and the middleware of the routes serving it, from the same
  resolution remote-call linking uses (`LinkRemote`). It is the request
  path across languages in one record: a front-end function, the route,
  the Go handler and the middleware that records its metrics. Edges carry
  no attributes, so the node names the endpoint, handlers and middleware,
  and every other member is a caller.
- **Change sets** (`change_set`, in `.codeboard/history`, key
  `changeset:<a>|<b>|...`): three to twelve files every two of which are
  a change pair, that changed all together in at least 4 counted commits.
  Each is a maximal clique of the pair graph (Bron-Kerbosch with
  pivoting); a clique the history never shows changing whole stays as its
  pairs. Confidence is the share of the busiest member's commits that
  touched the whole set, in steps of 10, at most 90. A key over 1,024
  bytes is hashed.
- **Where they show:**
  - `graph_node`: the groups the node is a member of, with each member's
    role (`caller`, `endpoint`, `middleware`, `handler` in a flow, `file`
    in a change set), callers first.
  - `graph_affected`: the node's flows and its file's change sets.
  - `graph_impact`: the flows a change's declarations take part in, and
    the change sets of its files that it leaves members of alone
    (`untouched`); a change covering a whole set needs no warning.
  - At most 20 groups and 60 members each.

## Measured

- This repository: 13 flows, one per Connect RPC the Go client calls
  (`internal/client::API.Heartbeat` to `codeboard.v1.AgentService.Heartbeat`
  to `internal/rpc::agentService.Heartbeat`); the TypeScript end-to-end
  tests' requests are tests, so their routes have no flow.
- Gitea: 16 flows from its front end (`web_src/js/features/stopwatch.ts::
  updateStopwatch` to `GET /user/stopwatches` to
  `routers/web/user::GetStopwatches`).
- Most flows have three members, and say what the caller's `calls` edge
  to the handler already does; their worth is the endpoint and middleware
  in one place, and a change listing the flows it touches.

## Not done

- Groups from documents (a design record and the code it governs), and
  implementation sets (an interface and all its implementations), which
  restate existing `implements` edges.
- Middleware of rpc endpoints served through a mounted handler
  (`mux.Handle(rpc.Prefix, ...)`), which are not route nodes.
