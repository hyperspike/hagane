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

- Unresolved imports, in part. Built 2026-12-21 (extractor
  `codeboard/111`): the Python and TypeScript/JavaScript front ends record
  relative imports (`from .x import`, `./x`, `../x`) that match no file.
  The resolver stores the count of such statements as the file node's
  `unresolved_imports`. `graph_report`'s resolution table adds a column
  for it (report format 6), and `graph_node` and `graph_find` show it on
  the file.
  - Not counted:
    - TypeScript imports of assets (styles, images, data);
    - `from . import name` when the package's `__init__.py` exists, since
      it may define the name;
    - imports of dependencies, since a front end cannot tell a missing
      dependency from one it does not see.
  - Rust, Zig and Bash followed on 2026-12-21 (extractor `codeboard/113`).
    - Rust counts `mod x;` with no file. A `use crate::a::b` names an
      item, not a file, and a path that stops short may name a real item,
      so `use` paths are not counted. A `mod` that a `cfg_attr(…, path =
      …)` may place is not counted either.
    - Zig counts `@import("x.zig")` (or `.zon`) of no file in the
      repository. `std`, packages and paths leaving the repository are
      not counted.
    - Bash counts `source` and `.` of a repository path that is no file.
      Not counted: paths it cannot evaluate, `~`, and paths with a hidden
      element (`.env`, `.local/env`), which are usually local, untracked
      configuration.
  - The client's local index stores the count too, so a `graph_find`
    answered locally shows it. It sits in the file node's measures word,
    which a file never otherwise uses, so the index format is unchanged.
  - Measured on this repository: 0 in 40 TypeScript and Python files. In
    its 13 Bash scripts, 3 before hidden paths were left out (`source
    .local/env`), 0 after.
- Go functions passed as values: a function with incoming `references`
  edges may be called through a function value elsewhere. Marking those is
  a possible refinement.
