# Decision: code graph communities with Leiden

Status: accepted, 2026-11-26. Code: `internal/codegraph/leiden.go`,
`internal/codegraph/communities.go`. MCP tool: `graph_community`.

graphify groups a graph into Leiden communities and labels them without a
model. Codeboard does the same in the graph worker, so agents can see which
subsystem a symbol belongs to and how far it reaches.

## Decisions

- **Leiden, written in Go.**
  - There is no maintained Go implementation, and pgGraph does not provide
    one. graphify uses graspologic's.
  - The implementation follows Traag, Waltman and van Eck (2019): fast local
    moving, refinement into well-connected subcommunities, and aggregation,
    repeated until nothing moves. Each pass starts from the last, until
    modularity stops improving (at most 10 passes).
  - **Refinement merges greedily.** Leiden picks among improving merges at
    random. Codeboard takes the best one. Merges still need a
    well-connected node and target, so communities stay connected (a test
    checks this).
  - It maximises modularity at resolution 1 (`CommunityResolution`).
- **The input graph.**
  - Edges are undirected and weighted by confidence / 100. `ambiguous`
    (25) and `inferred` edges bind less than `extracted` ones.
  - All edge kinds count, including `contains`, so a file and its
    declarations tend to stay together.
  - Nodes without edges get no community (`NULL`).
- **Deterministic.** Nodes are read in key order and the visiting order
  comes from a fixed seed, so the same graph always gets the same
  partition.
- **Stable numbers.**
  - Recomputing a graph keeps each community's number where it can: each new
    community takes the old number it shares the most nodes with, largest
    overlaps first. The rest take the smallest unused numbers.
  - Only nodes whose community changed are written. That keeps pgGraph's
    sync log small, as for degrees, and lets agents reuse a number between
    calls.
  - A number can be reused for a different community after its old one
    disappears.
- **When.** The graph worker recomputes communities with degrees, in the
  same transaction, for each graph an ingest marked `analytics_due`.
  - While it runs, it holds the graph's claim, so an ingest of that graph
    waits.
  - No migration was needed: `code_nodes.community` and the
    `codeboard_graph` grants already existed (`00010`, `00012`).
- **Summaries are computed when read, not stored.** Each community reports:
  - its size and number of files;
  - the directory most of its nodes are in;
  - its five most-connected non-file members;
  - a label made from the directory most of its ten most-connected
    members are in, plus the names of the top three, e.g.
    `internal/codegraph: Service, Ingest, Traverse`. The label uses the
    members' directory, not the directory with the most nodes, because
    generated code (sqlc rows) can outnumber a community's real centre.

  Reads go through the app role and RLS like every other graph read.
- **`graph_community`.**
  - Without arguments, it lists the largest communities.
  - With `community` (a number) or `node` (key or unambiguous name), it
    lists that community's members, most-connected first, and up to 10
    communities it has edges to, with edge counts.
  - For a node with no edges, it says so (or that analytics are still
    pending).

## Measured

Leiden alone, on graphs from `codeboard graph extract`, on a Ryzen 9 5950X:

| Graph | Nodes | Edges | Time | Communities | Modularity |
| --- | --- | --- | --- | --- | --- |
| This repository (Go) | 2,758 | 11,591 | 18 ms | 25 | 0.75 |
| libkrun (Rust) | 4,713 | 12,334 | 16 ms | 29 | 0.88 |
| Python 3.15 incl. site-packages | 194,759 | 773,891 | 2.0 s | 818 (420 isolated nodes) | 0.89 |

On the largest graph, the biggest communities hold 5,000 to 20,000 nodes.

## Consequences

- **Small or single-cluster graphs split by file.** Modularity always
  prefers some split when it has positive gain. A repository with one
  dense cluster comes back as a few file-sized communities, not one.
- **Large communities on very large graphs** are too big to read as a
  unit. graphify's graspologic offers hierarchical Leiden with a maximum
  cluster size; splitting large communities recursively is the natural
  next step if agents need it.
- **Hub scores** (`hub_score`, `internal/codegraph/hubscore.go`, added
  2026-11-27) are computed in the same pass as communities: weighted
  PageRank (damping 0.85) over dependency edges (`DependencyKinds`), each
  from the dependent to what it depends on and weighted by confidence,
  with edges out of test and generated code left out. Scores are scaled so
  the average node is 1 and rounded to three decimals, so an unchanged
  graph writes nothing. `graph_hubs` and the report rank by score, then
  degree; `by_degree` ranks by degree alone, as graphify's god nodes do.
  On this repository the top hubs by score are tree-sitter's `Tree` and
  `Node`, the graph's `Node`, `Edge` and `File`, and `extract.Ref`; by
  degree, fields such as `Node.Kind` and `Node.Text` and a package node
  make the top ten.
