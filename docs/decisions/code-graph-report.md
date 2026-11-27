# Decision: a graph report with surprising connections

Status: accepted, 2026-11-26. Code: `internal/codegraph/report.go`. MCP
tool: `graph_report`.

graphify writes `GRAPH_REPORT.md`: god nodes, communities, surprising
connections and suggested questions. Codeboard serves the same as one
read-only tool, so an agent new to a repository can orient itself in one
call before it reads files.

## Decisions

- **One tool, two formats.**
  - `graph_report` returns JSON by default.
  - `format: "markdown"` returns one Markdown document, ready to save as
    `GRAPH_REPORT.md`. Source text in it (keys, labels) is escaped, so it
    cannot close a code span or a table cell.
- **Contents:**
  - **Stats:** files, nodes by kind, edges by kind and provenance.
  - **Hubs:** the ten most-connected declarations.
    - Fields, enum members, test code and generated code (`attrs.generated`,
      such as a sqlc `Queries` struct) are left out. They are plumbing,
      not where a newcomer should start.
    - Extractors mark only a test or generated file's node; ingest copies
      the mark to every declaration in the file (not packages, modules or
      namespaces, which span files). Before that, only nodes marked by
      their extractor were left out, so generated Go and protobuf stubs
      still filled the ranks.
    - `graph_hubs` leaves test and generated code out the same way unless
      `include_plumbing` is set. Fields stay in it.
  - **Communities:** the ten largest, with labels. A label names the
    directory most of the community's ten most-connected members are in,
    not the directory with the most nodes. Generated code such as sqlc
    rows would otherwise name communities whose real centre is elsewhere.
  - **Surprising connections:** see below.
  - **Import cycles:** the count and the three largest, as loops
    (`code-graph-cycles-and-diff.md`).
  - **Questions,** each with the tool call that answers it:
    - what depends on the top hubs (`graph_affected`);
    - what is in the largest communities (`graph_community`);
    - why each top surprise exists (`graph_node`).
- **Surprising connections are bridges between communities that are
  otherwise apart.**
  - A community pair is a candidate when:
    - it has at most 3 edges between its communities;
    - that is at most half what a configuration-model graph with the same
      node degrees expects (`K_a · K_b / Σ K`, with `K` a community's
      summed degree).
  - The 40 pairs furthest below expectation are kept.
  - Each candidate edge scores
    `ln(1 + expected / edges) · confidence / 100 · (1 + tree distance)`.
    - Tree distance is the share of directory levels the two files do not
      share: 0 for the same directory, 1 for different top-level
      directories.
    - So a sure edge between distant directories that are barely linked
      ranks first. An `ambiguous` guess between neighbours ranks last.
  - One edge per community pair is shown, top ten overall.
  - **Excluded:**
    - test code, which reaches across the code base by design, and generated
      code;
    - `contains` and `method` edges, which say where a declaration is;
    - `imports`. Import edges join file and package nodes, which sit in
      whichever community their neighbours pull them into, and repeat what
      the importing declarations' own edges already say. With them, most
      surprises were `x.go imports pkg`.
- **Computed when read.**
  - Hubs and communities come from the worker's columns.
  - Surprises need two aggregate queries over the graph's edges, plus one
    to fetch the candidate edges.
  - No migration was needed.

## Measured

On this repository: 207 files, 6,176 nodes, 30,363 edges. Ingest took
2.5 s, the worker 1.5 s and the report 0.3 s.

The top surprises were real links between subsystems, for example:

- `internal/server::New` calls `internal/codegraph::NewService` (wiring);
- the MCP handler references `internal/auth::ErrInsufficientScope`;
- code graph validation references `internal/secrets::Finding.Field`.

## Consequences

- **Cost grows with edges.** The pair query scans the whole graph's edges
  on every report. If reports on graphs of a million edges get slow,
  store pair counts in the worker.
- **Surprises depend on communities,** so they inherit their limits. On a
  single-cluster repository, the "communities" are files, and surprises
  are links between files.
