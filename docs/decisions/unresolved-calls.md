# Decision: say what the graph could not resolve

Status: accepted, 2026-12-20. Code: `internal/extract/resolve/resolve.go`
(`dropped`), `internal/extract/golang/emit.go` (`dynamicCall`),
`internal/codegraph/query.go` (`CallersNote`), `internal/codegraph/report.go`
(`Resolution`). Query: `CodeResolutionByLanguage`. Prompted by
`docs/roadmap/archify-gaps.md`, section 6.

## Problem

Edges carry `extracted`, `inferred` or `ambiguous`, but a call the
extractor could not link leaves no trace. An agent asking `graph_affected`
or `graph_neighbors` for a method's callers cannot tell "no callers" from
"callers the graph cannot see". Archify names a call model per capture and
documents what it leaves unresolved; Codeboard said nothing.

## What is recorded

Two node attributes, set by the extractor, so they are deterministic and
versioned with it (`codeboard/105`):

- **`unlinked_calls` on a declaration** (languages through
  `internal/extract/resolve`: Python, TypeScript and JavaScript, Rust, Java,
  Kotlin, Swift, C#, C and C++, Zig, Lua, Bash). A call on a receiver of
  unknown type is matched by method name. One candidate is `inferred`, two
  or three are `ambiguous`, and more were dropped silently. Now each
  candidate of a dropped call counts it, as does a bare-name call with
  several same-named functions (`NameFallback`). These are exactly the
  declarations whose callers are incomplete.
- **`unresolved_calls` on a file node**: the calls in the file that were
  dropped that way, and in Go the calls through function values (a
  parameter, variable or field holding a function), whose target the type
  checker cannot know. Go method calls through named interfaces are already
  `indirect_call` edges and are not counted.

Calls whose name no corpus declaration has are not counted: they go to
code outside the repository (a library, a builtin) and cannot hide a
caller of anything in it. Counts are per distinct call path in a
declaration, as uses are recorded, not per textual call site.

## Where it shows

- `NodeView` carries both counts, so every listing (`graph_find`,
  `graph_node`, `graph_neighbors`, `graph_affected`, ...) does, including
  the client's local index, which keeps the count in its node record's
  spare slot (no format change: older snapshots read 0).
- `graph_node`, `graph_neighbors` and `graph_affected` add `callers_note`
  when the node has `unlinked_calls`.
- `graph_report` has "What the graph cannot see": per language, files,
  call edges, unresolved calls and declarations with unlinked calls.
  Stored report format 3.

Measured on 2026-12-20: this repository has 2,153 Go calls through
function values in 773 files and no dropped calls elsewhere; authentik's
Swift code has 34,626 dropped calls, and its generated protobuf
`traverse` methods are each named by 4,187 of them.

## Not covered

- Unresolved imports: front ends mark an import outside the corpus with no
  file, and cannot tell a dependency from a broken relative import.
- Go functions passed as values: a function with incoming `references`
  edges may be called through a function value elsewhere. Marking those is
  a possible refinement.
