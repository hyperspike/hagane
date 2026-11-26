# Decision: import cycles and branch diffs

Status: accepted, 2026-11-26. Code: `internal/codegraph/cycles.go`,
`internal/codegraph/diff.go`. MCP tools: `graph_cycles`, `graph_diff`.

graphify has `find_import_cycles` and `graph_diff` (between two
`graph.json` snapshots). These were the analytics gaps left after
communities and the report (`graphify-parity.md`).

## Import cycles

- **Modules:**
  - Go: packages. Each file maps to its package through the `contains`
    edge.
  - Other languages: files, which are their modules.
  - An `imports` edge between two files of one package is not a hop.
- **A cycle is a strongly connected component** of more than one module
  (Tarjan, iterative, so a long import chain cannot overflow the stack).
  - Each cycle lists its members.
  - It also shows one shortest loop from its first member back to it,
    with the file and line of each import. Where two modules have several
    imports between them, the first by file and line stands for them.
- **Left out:**
  - **Imports from test code.** Go allows test files to close a cycle, and
    a test importing what it tests is not a design problem.
  - **Rust.** Modules of one crate may use each other freely (`mod` one
    way, `use crate::` back), and Cargo already rejects cycles between
    crates. Counting module cycles would report every crate.
- **Computed when read,** from the graph's `imports` edges, which are a few
  percent of all edges.
- **In `graph_report`:** the count, and the three largest cycles as loops.

## Branch diffs

- **Between branches, not commits.** Codeboard stores one graph per branch
  head (`code-graph-schema.md`), not a snapshot per ingest, so a diff
  between two ingests of one branch cannot be rebuilt.
  - `graph_diff` compares two branches of one repository instead: `head`
    against `base` (default `main` or `master`). That answers what a
    branch changes structurally before it merges, graphify's before and
    after.
  - Recording per-ingest change sets would need a table and changes to
    ingest; that can come later if agents need history.
- **Matched by key.**
  - **Nodes** are added, removed, or changed. Changed means the kind or
    signature differs; moved lines alone do not count.
  - **Edges** are added or removed, matched by (source key, kind, target
    key). `contains` and `method` edges are left out, since they follow
    from node changes.
- **Rewired edges come first.** An edge is rewired when both its ends exist
  in both graphs: a new or dropped dependency in existing code, which is
  what a reviewer looks for. Most other edge changes just come and go
  with added or removed nodes.
- **Counts are complete; lists are capped.**
  - Node and edge changes are listed up to `limit` each (default 50).
  - Files are listed most changed first, up to 50.
  - `capped` says something was left out of the lists.
- **Different extractor versions** give a warning, since some differences
  are then the extractor's.
- Both graphs are resolved in one read transaction as the caller, so RLS
  applies to each.

## Measured

On this repository (about 6,000 nodes and 30,000 edges per graph):

- **Cycles:** 33 ms, none found. That is expected for Go once tests are
  left out.
- **Diff** between the current tree and an older commit: 0.28 s. It
  found 1,805 added nodes and 5,249 added edges, 18 of them rewired.
- **The Python 3.15 standard library** (662 files, site-packages left
  out): 65 ms, 5 cycles. They include `os` → `ntpath` → `genericpath` →
  `os`, `codecs` ↔ `encodings`, and a 91-module component.

## Consequences

- **The diff aggregates both graphs' edges,** which is linear in their
  size. On graphs of a million edges, expect seconds.
- **Lazy imports count as imports.** The Python extractor does not mark
  imports inside functions or `if __name__ == "__main__":` blocks, which
  do not run at import time. One hop of the standard library's
  91-module cycle is `heapq.py`'s `import doctest` under `__main__`.
  Marking such edges at extraction (an attribute, or a lower confidence)
  would let cycles skip them.
- **A key change looks like a remove plus an add,** for example a function
  moved between Python modules, whose keys are file-based. Go keys
  follow packages, so moves within a package are not changes.
