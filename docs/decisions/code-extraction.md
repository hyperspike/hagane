# Decision: client-side code extraction

Status: accepted, 2026-11-26. Code: `internal/extract`,
`internal/extract/golang`. CLI: `codeboard graph extract [--json] [DIR]`.

Clients extract the code graph locally and send it to the server
(`docs/code-graph-api.md`). The extractor is a native Go port of
[graphify](https://github.com/Graphify-Labs/graphify)'s model: files and
declarations as nodes; `contains`, `method`, `imports`, `calls`,
`references`, `embeds`, `implements` and `rationale_for` edges; and an
extracted/inferred provenance on every edge.

## Decisions

- **Go source uses `go/parser` and `go/types`, not tree-sitter.**
  - **Precision:** the type checker resolves calls (including method values,
    promoted methods and generic instantiations), embedding and method sets
    exactly. graphify needs about 1,000 lines of name-matching heuristics
    for Go and still marks calls inferred. Here they are `extracted`.
  - **No cgo:** the standard library keeps the client a static binary.
  - **Other languages:** Python and TypeScript will use tree-sitter
    (go-tree-sitter, which needs cgo) behind the same `extract.Extractor`
    interface.
- **Whole-corpus type checking.**
  - Packages are checked from source in dependency order.
  - Imports from outside the repository are empty stand-in packages. No
    module download, `go` command or network is needed, and edges into
    dependencies are simply not emitted.
  - Type errors those stand-ins cause are ignored.
  - In-package tests are checked with their package. External `_test`
    packages are separate units with a `_test` key prefix.
- **Deterministic output on every machine.**
  - Files are selected with a fixed build context (`linux/amd64`, cgo on),
    not the host's. Otherwise OS-specific files would make clients on
    different machines keep replacing each other's graph.
  - Output is sorted, so the same tree gives byte-identical JSON. Clients can
    therefore diff whole extractions to send only changed files.
- **Keys follow Go identity, not files:**

  | Node | Key |
  | --- | --- |
  | Package | `internal/codegraph` (repository-relative directory; `.` for the root) |
  | Declaration | `internal/codegraph::Ingest` |
  | Method | `internal/codegraph::Service.Ingest` |
  | Interface method | `internal/auth::Authenticator.Authenticate` |
  | File | `internal/codegraph/ingest.go` |
  | `init` function | `pkg::init@file.go#N` (there may be several) |
  | Rationale comment | `file.go#L<line>` |

  Moving a function between files keeps its key, so its node id and the
  edges into it survive.
- **Edges go with the file that defines their source.** For example, a
  method edge is listed under the file that declares the receiver type. That
  is what ingest's replace-by-file rule needs. Edges to keys that were never
  emitted are dropped before sending.
- **`implements` is computed conservatively and marked `inferred` (90).**
  - `types.Implements` reports true whenever an involved type is invalid,
    and stand-in packages make some types invalid.
  - So a type implements an interface only if its own pointer method set has
    every method with an identical signature.
  - Types whose underlying type is invalid, or whose methods are promoted
    from types outside the corpus, never match.
- **References are what the source names.** A function's `references` edges
  are the corpus declarations its source mentions; types that only flow
  through inference are not edges.
- **Rationale.** `NOTE:`, `WHY:`, `HACK:` and `IMPORTANT:` comments become
  `rationale` nodes, linked to the declaration they sit in or document, as
  in graphify.
- **Corpus.**
  - Hidden, underscore-prefixed, `vendor`, `testdata`, `node_modules` and
    `third_party` directories are skipped. `Options.Include` narrows further
    (the client will pass git's tracked, non-ignored files).
  - A directory with two non-test packages keeps the first and warns.

## Measured

On this repository (154 files):

| Measure | Value |
| --- | --- |
| Extraction | 0.2 s |
| Nodes | 2,476 |
| Edges | 10,555 |

`integration/extract_test.go` ingests it end to end, with no validation
errors and no unresolved edges.

## Next

- **The client:** watch `.git`, extract, diff against the last ingested
  extraction, then send changed and removed files with the head as base, or
  a full extraction on conflict.
- **tree-sitter extractors** for Python and TypeScript.
- **Calls through interfaces** (`indirect_call` to implementations), if
  agents need them beyond following `implements`.
