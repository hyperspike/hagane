# Decision: semantically_similar_to edges from symbol embeddings

Status: accepted, 2026-11-27. Code: `internal/codegraph/similar.go`.
Migration: `00020_code_similarity.sql`. Extractor: Go files marked
generated (`codeboard/9`).

graphify adds `semantically_similar_to` edges between concepts that "solve
the same problem without any structural link". Its LLM extraction proposes
them, with confidence 0.6–0.95; there is no embedding step. They are stored
as ordinary edges, feed clustering, and score 1.5× as surprising
connections.

Codeboard has no LLM extraction but already embeds every declaration's
name, signature, doc comment and path (`code-embeddings.md`). Nearest
neighbours over those vectors give the same relation deterministically.

## Decisions

- **The graph worker computes them,** as derived analytics like degrees
  and communities.
  - It runs on graphs whose newest embedding (for the model `graph_search`
    uses) is newer than its last pass and has been unchanged for 30 s, so
    a graph still being embedded is not recomputed repeatedly.
  - Each graph is one transaction holding the graph's row; an ingest of it
    waits, and a graph an ingest holds is retried next pass.
  - Only differences are written, to keep pgGraph's sync log small.
  - Configuration is `serve`'s embedding settings. The model's default
    threshold applies, or `CODEBOARD_CODE_SIMILAR_THRESHOLD` (0 turns the
    edges off). Unknown models have no default, so no edges.
- **Candidates:** functions, methods, types (class, struct, interface,
  trait, type, enum, protocol, record), SQL queries, rpcs, messages and
  services. Fields, constants, variables and document sections are left
  out: they would match mostly on their names. Tests and generated code
  are left out too.
- **Pairs:**
  - For each candidate, its K = 3 nearest candidates by exact cosine
    similarity, at or above the threshold.
  - Only nodes in other files: same-file neighbours are already in front
    of the reader.
  - Only nodes no other edge joins: a sqlc query and its generated method,
    or an interface and its implementation, are already linked.
  - One undirected edge per pair, stored from the node with the smaller
    key, with that node's file as its origin.
  - `inferred`, with confidence the similarity in percent, at most 95.
- **Exact and quadratic.** Graphs with more than 30,000 candidates are
  skipped with a warning. On this repository's 3,200 candidates it is well
  under a second.
- **Kept out of structure.** Degrees, communities, surprising connections,
  the ingest change log and `graph_diff` ignore the edges: they describe
  how code is built, and the edges are recomputed rather than extracted.
  Traversals, `graph_neighbors` and `graph_query` follow them like any
  other edge, weighted by their confidence.
- **Ingest leaves them alone.** Replacing a file's edges by origin skips
  them: they depend on embeddings, not on the file's extraction, and a
  body-only change re-embeds nothing, so a deleted edge would not come
  back. They go with their nodes when those are deleted.
- **Only the graph worker writes them.** Migration 00020 grants it INSERT
  and DELETE on `code_edges` with policies for this kind (and `inferred`)
  only. The app role's insert policy refuses the kind, and ingest
  validation rejects it with a clear error.
- **Generated code is marked at extraction.** The Go extractor sets
  `attrs.generated` on every node of a file with the standard
  `// Code generated ... DO NOT EDIT.` comment (`ast.IsGenerated`). That
  needed an extractor version bump (`codeboard/9`).

## Measured

This repository: 3,204 candidates once generated code is left out, 2,545
of them outside tests. Each node's best neighbour, with the filters above:

| Threshold | bge-small-en-v1.5 | nomic-embed-text |
| --- | --- | --- |
| 0.85 | 933 | 1,098 |
| 0.88 | 538 | 614 |
| 0.90 | 344 | 355 |
| 0.92 | 161 | 180 |
| 0.94 | 47 | 64 |

The distributions are compressed: half of all declarations have a
neighbour above 0.83 (bge). What the bands hold:

- **Above 0.94:** mostly one interface method across implementations
  (`Extractor.Name` in every extractor), which K = 3 keeps in check, and
  real duplicates: `cb_sync_idp_grants` defined in migrations 00003 and
  00005, `truncate` in `cmd/codeboard` and `loadtest`, `isDigit` in the
  SQL and ASN.1 extractors.
- **0.90–0.94:** parallel helpers worth knowing about (`isTest` in the
  Python and TypeScript extractors, `doc.finish` in YAML and HTML),
  implementations side by side (`TxGuard.TraceQueryEnd` and
  `PGXTracer.TraceQueryEnd`), and rpc handlers with their `.proto`
  definitions, which the graph does not link otherwise.
- **0.88–0.90:** mixed. `createIn` ~ `graphHubsIn` and similar input
  structs are noise.

Both models' defaults are 0.90.

## Consequences

- **Names dominate.** The text embedded is names, signatures and doc
  comments, so two undocumented functions with unrelated names are never
  similar, and same-named methods of one interface often are. Body
  embeddings (`source-on-server.md`) would change that.
- **Interface implementations cluster.** Ten `Name()` methods form a
  dense neighbourhood. They are joined to each other only where no
  `implements` edge already links them, and only three each.
- **Large graphs get none** until the comparison uses the HNSW index or a
  partitioned search.
- **Thresholds were chosen on one repository** and are starting points.
