# Decision: function complexity, and hotspots

Status: accepted in part, 2026-12-20. Built: the measurements
(`internal/extract/complexity`, extractor `codeboard/107`) and their
reporting on every node listing. Not yet built: change frequency and
hotspots (see "Hotspots, planned"). Prompted by
`docs/roadmap/archify-gaps.md`, section 1.

## Problem

`graph_hubs` ranks code by how connected it is, not by how hard it is to
change. Archify measures every Python, JS/TS and Java function's complexity
and nesting and checks them against thresholds. Codeboard's symbol nodes
had no size or complexity at all, so an agent could not ask which of the
functions a change touches are the risky ones.

## Measurements

The extractor records two node attributes on functions and methods. In
the tree-sitter languages a function is measured on the innermost
declaration around it that is not a type, so a variable declared as a
function (`const f = () => ...`) carries them too:

- **`complexity`**: McCabe's cyclomatic complexity. 1, plus 1 for each
  `if` and `else if`, each loop, each case or match arm that is not a
  default or `_` wildcard, each `catch` or `except`, each conditional
  expression, and each short-circuit operator (`&&`, `||`, `??`, `and`,
  `or`). Python's comprehension clauses count as loops and filters.
- **`nesting`**: the deepest nesting of control structures (`if`, loops,
  `switch` or `match`, `try`; Rust's `loop`). 0 for straight-line code. An
  `else if` chain does not nest, in any language.

What is not counted, on purpose:

- **Early exits**: `return`, `break`, Rust's `?`, Go's `defer`. They do
  not add a path through the function's body that a test must cover
  separately from the statement they end.
- **Closures and nested functions**: each is measured on its own. A nested
  function that is a declaration gets its own attributes. A closure inside
  a function that is not a declaration (a callback passed to a call) is
  recorded nowhere, which keeps it out of the enclosing function's count.
- **Straight-line functions** (complexity 1, nesting 0) carry neither
  attribute: absent means trivial, which keeps every ingest smaller.

Lines need no attribute: nodes already carry their start and end lines.

The values depend only on the syntax tree, so extraction stays
deterministic and versioned (`codeboard/106` for the first five
languages, `codeboard/107` for every tree-sitter language).

### Languages

- **Go**: from `go/ast` (`complexity.Go`), on the declaration the Go
  extractor already has.
- **Every tree-sitter language**: Python, TypeScript and JavaScript (Vue
  scripts included), Java, Kotlin, C#, Swift, C and C++, Rust, Zig, Lua
  and Bash. Each has a table of its grammar's node kinds
  (`complexity.Rules`, `languages.go`). The front end calls
  `complexity.Measure` on each parsed file. Measure matches each
  function's syntax node to the innermost declaration whose byte span
  contains it, so no front end's declaration code changed.
- **Grammar differences** the tables absorb:
  - Kotlin and Swift give each `&&` and `||` a node of its own
    (`conjunction_expression`, `disjunction_expression`), not an
    `operator` field. Their `?:` and `??` nodes count as branches too, as
    `??` does in TypeScript and C#.
  - Bash joins commands with `&&` and `||` as unnamed tokens in a `list`
    (`Rules.OperatorTokens`). `until` parses as `while`, and a `*)` case
    item is the default.
  - Swift's `guard`, Zig's `catch` and `orelse`, and C#'s `when` guards
    are branches. Defaults are Kotlin's `else ->`, C#'s section without a
    pattern and `_ =>` discard, Swift's `default:` and Zig's `else =>`.
  - C and C++ share one table. Preprocessor conditionals are not counted:
    they choose code at build time, not paths at run time.
- **Not measured**: languages without a tree-sitter grammar here (SQL
  functions, Go and x86 assembly, configuration formats). Complexity
  means little there, and there is no syntax tree to count from.

### Where it shows

- `NodeView` carries `complexity` and `nesting`, so every server listing
  (`graph_find`, `graph_node`, `graph_neighbors`, `graph_affected`, ...)
  reports them.
- The client's local index does not yet: its node record has no spare slot
  left since `unresolved-calls.md` used it. Carrying them there needs a
  snapshot format change.

### Measured on this repository, 2026-12-20

Extraction took 8 seconds. 5,113 of 6,868 Go functions and methods
have branches. The 90th percentile is complexity 16; 599 functions are at
15 or more and 181 at 25 or more. The most complex are the hand-written
lexers and scanners (`x86asm` scanners at 81, `asn1.lex` at 76,
`sql.parser.scan` at 72) and the resolvers (`linker.resolve` 68,
`Corpus.use` 65). Integration tests rank high as well (up to 76), from their
`if err != nil` checks: ranking must leave test code out.

## Hotspots, planned

A function that is complex and changes often is a hotspot. Archify reads
one revision and cannot compute this; the client already walks the
history for [co-change](co-change.md).

- **Change frequency** comes from the same walk, with the same rules: the
  newest 1,000 ancestors, merges and commits over 50 files skipped, renames
  followed. It is per file. Per-function counts would need a line diff of
  every commit.
- **Storage**: counts move with every commit, so, as with change pairs,
  they live in `.codeboard/history`, not on file nodes, which would resend
  every touched file. One `churn` node per file changed in at least 4
  counted commits, with `attrs.commits` rounded down to a power of two, and
  a `churn_of` edge to the file. That one file is resent only when a file
  crosses a step.
- **Ranking** is on the server, in `graph_report`'s new hotspots section
  next to the hubs: non-test, non-generated functions with complexity at
  least 10, scored by complexity times their file's commits, top 20.
  `graph_node` shows a function's file churn, and `graph_affected` flags
  hotspots in a change's blast radius.
- **Open**: whether thresholds belong in `.codeboard/config` or in the
  rules file; and whether the rules gain a `complexity` limit, with
  baselines, as Archify's shared thresholds are.
