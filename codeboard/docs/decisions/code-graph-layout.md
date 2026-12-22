# Decision: a stored layout for whole-graph views and drawn exports

Status: accepted, 2026-11-28. Code: `internal/codegraph/layout.go`,
migration `00025_code_layout.sql` (table `code_graph_layouts`). API: `GET /graph/layout`; exports
`svg` and `canvas` (`internal/codegraph/export`).

`web-ui.md` left "very large graphs" open: the explorer laid out at most a
few hundred nodes in the browser (ForceAtlas2 on the main thread, since the
CSP admits no blob: workers), so a whole graph could not be drawn. graphify
draws its whole graph (`graph.html`, `graph.svg`), and its SVG and canvas
exports need positions too.

## Decisions

- **The graph worker lays out every graph and stores the positions.**
  - One row per graph in `code_graph_layouts`, holding node ids and
    coordinates as parallel arrays, under forced RLS: readable with the
    graph, written only by the graph role, whose rows the foreign key ties
    to the graph's own scope.
  - It runs in the same transaction as community detection, after it, on
    the same structural edges (similarity, co-change and group edges are
    left out, as for communities), so a layout always matches the
    communities it is drawn with.
  - Coordinates are rounded to 0.01, and an unchanged layout is not
    rewritten.
  - Per request, a view or an export reads positions; nothing is laid out
    while a person waits.
  - **Why one row, not columns on `code_nodes`.** The first version stored
    `layout_x`/`layout_y` per node. On this repository (21,849 nodes) the
    layout computed in 0.44 s, but writing it took 1.9 s, as each of the
    other analytics' writes does. Unlike degrees or hub scores, a layout
    moves most nodes whenever any community changes, so that write would
    recur on every sync: about 20 s for a graph of 200,000 nodes, holding
    the claim on the graph. One row is one write.
- **Two levels, both deterministic.**
  1. Each community is laid out on its own by Fruchterman-Reingold over its
     internal edges, from a golden-angle spiral, with repulsion
     approximated by Barnes-Hut (θ = 1.2). Repulsion over the whole range
     is needed: a version limited to near neighbours through a grid
     collapsed every community to a dense blob (up to 660 neighbours within
     2 units on a 3,000-node community), which also made it slow.
  2. Communities, as discs sized by their layouts, are placed largest
     first, each at the free spot nearest the weighted centre of the
     already-placed communities it has edges to (weights damped with
     log1p), searched along a spiral. Discs never overlap, so a community
     reads as one cluster, and linked subsystems sit near each other.
  - The unit is the ideal edge length. Nodes outside every community (no
    structural edges, or dependency nodes) have no position.
  - Cost: about 4 s for 200,000 nodes and 400,000 edges in 540
    communities, on top of community detection's 2 s (a test bounds it),
    and 0.44 s for this repository.
- **The whole-graph view** (`GET /graph/layout`, the explorer's "Draw whole
  graph") returns the most connected laid-out nodes (10,000 by default,
  100,000 at most), the structural edges between them (at most six per
  node, edge kinds as indexes into a list) and up to 500 community labels.
  The browser draws them where they are, without layout.
- **Exports that draw** use the same positions:
  - **SVG**: circles coloured by community and sized by degree, edges
    batched into paths, labels for the 30 largest communities and the 40
    top hubs, a `<title>` per node. It is plain SVG with no script, link or
    external reference; every string is escaped XML text. At most 100,000
    nodes and 200,000 edges.
  - **JSON Canvas** (`.canvas`, jsoncanvas.org, read by Obsidian): a map of
    files rather than symbols. Each of the 200 largest communities is a
    group holding a card per file (4,000 in all, those with the most
    symbols first), in layout order; groups are placed from the layout and
    never overlap; at most 1,500 edges count dependency edges between
    files. A canvas of thousands of cards is not usable, so it says when
    it is truncated and points to GraphML or JSON.
  - GraphML carries `x` and `y` (the names Gephi reads), and node-link JSON
    a `position` per node.

## Alternatives

| Option | Why not |
| --- | --- |
| Lay out in the browser | Seconds of main-thread work per view, no worker under the CSP, and nothing for the SVG and canvas exports |
| Lay out per export request | Repeats seconds of work per download, holding a read transaction |
| Run ForceAtlas2 over the whole graph at once | Communities blur into one another; a two-level layout keeps them apart and costs less |
| Graphviz `sfdp` | A C dependency in a `CGO_ENABLED=0` binary |
| Grid-limited repulsion | Collapses communities (measured above) |

## Consequences

- A sync's analytics take longer: about 0.5 s on this repository, 4 s for
  200,000 nodes, plus one row write.
- Positions change when communities change; a layout is a map of the
  current graph, not a stable coordinate system across commits.
- Very large graphs are still drawn partially in the browser (100,000 nodes
  at most), most connected first.
