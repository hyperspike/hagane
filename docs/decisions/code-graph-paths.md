# Decision: paths that turn once

Status: accepted, 2026-11-27. Code: `internal/codegraph/mixedpath.go`,
`internal/codegraph/query.go` (`ShortestPath`). Queries:
`CodePathEdgesFrom`, `CodePathEdgesTo`. MCP tool: `graph_path`.

## Problem

`graph_path` asked pgGraph's `shortest_path` for a directed path, forward
and then reverse. Many questions join two nodes that no directed path
connects, because both point at a third node, or a third points at both.
A front-end request reaches a route, the route its middleware, and the
middleware the metric it records; an alert references that metric too.
From the route, the alert is reached against the last edge, so
`graph_path` answered "not found". pgGraph's `shortest_path` has no
direction argument (its boolean is `hydrate`).

An undirected shortest path is no answer either: through `contains`,
every two declarations in one file are two hops apart, and through a
popular helper, most functions are.

## Decision

When neither directed search finds a path (and `directed` is not set),
`graph_path` looks for one that turns exactly once, at a meet node:

- **Converging,** `a →* m ←* b`: both reach `m`. The route and the alert
  converge on `metric:codeboard_http_requests_total`.
- **Diverging,** `a ←* m →* b`: `m` reaches both, such as a common caller.

The shorter wins; on a tie, converging, since what two nodes share
downstream says more than who calls both. The result's `direction` is
`converging` or `diverging`, `meet` names `m`, and each step whose edge
runs from it back to the previous step is marked `reverse`.

- **Search:** a bidirectional breadth-first search per shape, expanding
  the smaller frontier, along outgoing edges (converging) or incoming ones
  (diverging). A side with nothing left to expand stops, and the other
  goes on until it meets what that side reached. At most 12 hops in all,
  and 20,000 nodes reached per side.
- **Skipped kinds:** `contains`, `method`, `changes_with` and
  `semantically_similar_to`, unless `edge_kinds` names kinds to follow.
- **Access:** the search reads `code_edges` with two sqlc queries in the
  caller's transaction, so row-level security applies as it does to
  pgGraph's reads (`TestCodeGraphPathEdgesFollowScopeAccess`). A path
  through a node the caller cannot read is dropped.

## Not done

- Paths that turn more than once. They grow quickly and say little: two
  turns join most pairs through a shared callee of a shared caller.
- Ranking meet nodes: a utility every function calls is as good a meet
  as a metric. The meet is named, so the caller can judge.
