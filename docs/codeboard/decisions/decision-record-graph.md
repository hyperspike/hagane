# Decision: a DAG of decision records in the portal

Status: accepted, 2026-11-28. Code: `internal/codegraph/decisions.go`,
`internal/postgres/queries/decisiongraph.sql`, `web/src/lib/dag.ts`,
`web/src/views/graph/DecisionsView.vue`. Portal API: `GET /graph/decisions`.
Builds on `decision-record-memories.md` and `web-ui.md`.

## Context

A repository's decision records cite one another: "Builds on `client.md`",
"Supersedes …", "see `rls.md`". The code graph already holds those citations
as `references` edges from a record's sections to other records' files
(`extract/markdown`). A bare file name in backticks resolves as `inferred`,
at confidence 60, and a Markdown link as `extracted`, at 100. In this
repository the 51 records have 149 links between them, 42 of them
`extracted`, and only 3 records have none. The Explore view shows them,
but mixed in with code, and a force layout does not show which records
the others rest on.

## Decision

- **Records:** Markdown files under `docs/decisions/` (one level) and
  `docs/adr/` (any depth), plus any file of the repository imported as a
  memory. The server does not read the repository's `.codeboard/config`,
  so imported memories stand in for custom patterns.
- **Each record** carries its first heading (with a leading `Decision:`
  dropped) and its own status. The status is the first word of its
  `Status:` line, mapped to accepted, proposed, superseded, rejected,
  deprecated or other. The memory imported from the record comes with its
  trust and status, read under memory RLS like everything else.
- **Links:** one per ordered pair of records, from any node of one
  record's file to any node of another's, keeping the highest confidence
  and the number of mentions. `Status: superseded by X.md` adds a
  `superseded_by` link.
- **Drawing:** a layered DAG in SVG, drawn in the browser (`lib/dag.ts`).
  A record sits one layer below the lowest record it cites, so the
  foundations are at the top. Citations can run both ways, so edges a
  depth-first search finds going back are reversed for layering and drawn
  dashed. Each layer is ordered by barycenter sweeps to cut crossings.
  Records with no links are listed below the drawing instead.
- **Controls:** a toggle hides links inferred from bare names, another
  hides superseded records, and choosing a record shows what it builds on
  and what builds on it.

## Alternatives considered

- **Sigma and ForceAtlas2, as Explore uses.** A force layout clusters
  records but loses direction, which is the point here. Fifty-odd nodes do
  not need WebGL.
- **Laying out on the server.** That would make the layout part of the API
  for no gain: the graph is small, and the browser re-lays it out when a
  filter changes.
- **Only `extracted` links.** That drops 107 of 149 links in this
  repository, because records mostly cite each other by bare name. They
  are shown by default, drawn thinner, and can be hidden.
