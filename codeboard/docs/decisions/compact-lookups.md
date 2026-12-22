# Decision: compact answers to point lookups

Status: accepted, 2026-12-21. Code: `internal/mcp/graph_lookup.go`. MCP
tool: `graph_lookup`.

graphify added terse lookup commands in v0.9.127: `def`, `callers`,
`callees`, `chain`, `importers`, `tests` and `outline`, which answer in
`file:line` lines as a cheaper alternative to its `query`
(`graphify-parity.md`, gap 5). Codeboard's tools answer the same
questions (`graph_find`, `graph_neighbors`, `graph_node`, `graph_path`,
`graph_affected`), but in JSON. Each node carries its key, kind,
language, lines, signature, summary, degree, hub score, community and
complexity, and each edge its kind, provenance and confidence. That suits
a caller who needs the metadata and wastes tokens on one who only wants
to know where to look next, which is most navigation.

## Decisions

- **One tool, seven operations.** `graph_lookup` takes `op`, `node` (and
  `to` for `chain`) and `limit` (default 30, at most 200). One tool rather
  than seven keeps the tool list, which every session pays for, short.
- **Plain text, one answer per line, `file:line` first.** Fields are
  separated by two spaces: location, kind, qualified name, then a
  signature (`def`, `outline`), a provenance mark (`[inferred 60]`), the
  framework (`tests`) or the edge followed (`chain`). A `#` header names
  the question, the graph (`repo@ref` and commit) and how many answers
  came, and says when the limit cut them.
- **Where each answer points.**
  - `callers` and `importers` point at the call or import itself (the
    edge's line), which is where a reader goes.
  - `def`, `callees`, `outline` and `chain` point at declarations.
  - `callers` keeps `graph_neighbors`' warning when incoming calls may be
    incomplete (`CallersNote`).
  - `tests` lists the test cases that reach the node, as `graph_affected`
    finds them, and the commands that run just those.
- **It builds on the existing service calls** (`FindNodes`, `Neighbors`,
  `Affected`, `ShortestPath`). Answers, ranking and access are therefore
  those of the JSON tools; only the format differs. Edge kinds:
  - calls are `calls`, `indirect_call` and `invokes`;
  - imports are `imports`, `imports_deferred` and `imports_from`;
  - `outline` follows `contains`.
- **Untrusted text stays on its line.** Names and signatures come from
  the repository, and in plain text there is no JSON quoting to hold them.
  - The first line is a short untrusted-data notice. The result also
    carries `codeboard/untrusted-content`, as the JSON tools' results do.
  - Control characters and Unicode line and paragraph separators in any
    value become spaces, so a name cannot start a line of its own and pass
    for an answer, a header or the notice. A test checks this with hostile
    names.

## Measured

On this repository's graph (2026-12-21, from the JSON tools' output and
the compact text for the same answers):

| Question | JSON | Compact |
| --- | --- | --- |
| Callers of `codegraph.Service.Diff` (3) | about 2,800 characters | about 420 |
| Declarations matching `ModuleDiff` (8) | about 4,300 characters | about 1,100 |

That is 4 to 7 times fewer characters. Signatures are most of what
remains of a `def` answer. These are two hand-measured samples, not the
benchmark `token-benchmark.md` plans, which should also say whether
agents answer as well from the compact form.

## Not done

- **Served by the client's local index.** `client-graph-index.md`
  answers `graph_find` and `graph_source` from a local snapshot.
  `graph_lookup` goes to the server for now.
- **Hook hints.** `hook-guard` still suggests the JSON tools. Switching
  them should wait for the benchmark.
- **Line numbers for tests.** `tests` gives each test case's file, not its
  line, since `graph_affected`'s test cases carry none.
