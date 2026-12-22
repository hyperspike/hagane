# Decision: import cycles, branch diffs and ingest history

Status: accepted, 2026-11-26; ingest history added 2026-11-27. Code:
`internal/codegraph/cycles.go`, `internal/codegraph/diff.go`,
`internal/codegraph/changelog.go`, `internal/codegraph/history.go`.
Migration: `00019_code_graph_changes.sql`. MCP tools: `graph_cycles`,
`graph_diff`.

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

- **Between branches.** `graph_diff` compares two branches of one
  repository: `head` against `base` (default `main` or `master`). That
  answers what a branch changes structurally before it merges. Commits of
  one branch are compared from ingest history (below).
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

## Ingest history

graphify's `graph_diff` compares two snapshots of one corpus. Codeboard
stores one graph per branch head (`code-graph-schema.md`), not a snapshot
per ingest, so the state at an older commit cannot be rebuilt from the
graph. Each ingest therefore logs what it changed.

- **The log.** `code_graph_changes` holds one row per node added, removed
  or changed, and per edge added or removed, by key, under the ingest's
  `code_graph_commits` row.
  - The commit row also gains `state_version`, which orders ingests (two
    ingests racing for a graph can start in either order), and exact
    change counts.
  - A graph's first ingest has nothing to compare with and logs nothing;
    its counts are `NULL`, as are those of ingests from before migration
    00019.
- **What counts as a change** matches the branch diff: a node changed when
  its kind, signature or file changed; edges match by (source key, kind,
  target key); `contains` and `method` edges are not logged.
- **How ingest finds the changes,** in its transaction, after taking the
  graph's lock:
  - Before writing, it reads the nodes the ingest can touch: those in the
    changed files and those whose keys it extracts again.
  - Removed nodes are those the ingest deletes.
  - It streams the edges it can remove: those it replaces by origin, and
    those into or out of nodes of the changed files. An edge is removed
    if an end is removed, or if it is replaced and not extracted again.
  - Each upserted node is new or compared with what was read. Each edge
    the insert returns is new unless it was replaced and is only
    re-extracted.
  - Edges are compared by a 64-bit hash of their key, so a full re-ingest
    holds two hash sets, not every edge, in memory.
- **Keys, kinds and paths only.** The log never holds signatures or
  summaries. It is append-only like the ingest log, so source text in it
  (including any a secret scan missed) could never be removed. A changed
  node says which fields changed and shows its current signature.
- **Bounded.** One ingest logs at most 10,000 changes; its counts stay
  exact and `changes_truncated` is set. `graph_diff` then says the result
  is incomplete.
- **Written only by its own ingest.** The insert policy requires the
  commit row to be the caller's and to have been written in the same
  transaction (`ingested_at = now()`), so nobody can append to an older
  commit's history.
- **`graph_diff` with `since`.** It takes a commit the branch was synced at
  (a full SHA or a prefix of at least 7 digits), instead of `base`.
  - It reads the changes of every later ingest and nets them per key: a
    node added and then removed is not listed. A node removed and added
    again counts as changed, with field `recreated`.
  - The result has the branch diff's shape. `base` is the same graph at
    `since`, and rewired edges are those whose ends were neither added
    nor removed over the range.
  - It refuses a range of more than 200,000 logged changes, a commit
    never ingested on the branch, ranges that include ingests from
    before the log existed, and ranges reaching past the retention
    period (below).

## Measured

Ingest history, on this repository (11,107 nodes and 48,795 edges):

- **Identical full re-ingest:** 5.0 s, against 4.4-4.5 s without the log.
  It reads every node and edge first.
- **Incremental ingest of one file** (23 nodes, 209 edges): 36 ms.
- **`graph_diff` with `since`,** over two ingests that removed 601 nodes
  and 3,961 edges: 14 ms.

Cycles and branch diffs, on this repository (about 6,000 nodes and 30,000
edges per graph):

- **Cycles:** 33 ms, none found. That is expected for Go once tests are
  left out.
- **Diff** between the current tree and an older commit: 0.28 s. It
  found 1,805 added nodes and 5,249 added edges, 18 of them rewired.
- **The Python 3.15 standard library** (660 files, site-packages and
  tests left out): 58 ms, 7 cycles, each of two to four modules: `os`,
  `ntpath`, `posixpath` and `genericpath`; `codecs` and `encodings`;
  `threading` and `_threading_local`; and four pairs in `asyncio`,
  `ctypes`, `idlelib` and `multiprocessing`. Before deferred imports were
  told apart (70 of them), it found 5, one a 91-module component held
  together by hops such as `heapq.py`'s `import doctest` under
  `__main__`.

## Consequences

- **The diff aggregates both graphs' edges,** which is linear in their
  size. On graphs of a million edges, expect seconds.
- **Imports that do not run at import time are not hops.** The Python
  extractor emits `imports_deferred`, not `imports`, for imports under
  `if TYPE_CHECKING:` and `if __name__ == "__main__":` (the `else` of a
  `TYPE_CHECKING` block runs, so it stays `imports`); imports inside
  functions are not import edges at all. `graph_affected` and
  `graph_impact` still follow `imports_deferred`.
- **Change rows expire** (migration 00021). They are kept for
  `code_change_log_settings.retention_days` (default 180) after their
  ingest, then the graph worker deletes them hourly, in batches, through
  `cb_prune_code_graph_changes`. The table stays append-only otherwise: a
  replacement trigger rejects every update and truncation, and every
  delete of a row still within retention, the operator's included.
  `graph_diff` with `since` refuses a range that reaches past retention
  rather than return a partial diff. Ingest rows and their counts are
  kept.
- **A full re-ingest costs about 12% more,** for the reads before it
  writes. Incremental ingests read only their files' nodes and edges.
- **A key change looks like a remove plus an add,** for example a function
  moved between Python modules, whose keys are file-based. Go keys
  follow packages, so moves within a package are not changes.
