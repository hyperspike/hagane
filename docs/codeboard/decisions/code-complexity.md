# Decision: function complexity, and hotspots

Status: accepted, 2026-12-20. Built: the measurements
(`internal/extract/complexity`, extractor `codeboard/107`) and their
reporting on every node listing; change frequency (`churn` nodes,
extractor `codeboard/108`) and hotspots in `graph_report`, `graph_node`
and `graph_affected`. Prompted by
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
- The client's local index carries both too (snapshot format 2: one more
  field in its node record), so `graph_find` answered locally matches the
  server's answer.

### Measured on this repository, 2026-12-20

Extraction took 8 seconds. 5,113 of 6,868 Go functions and methods
have branches. The 90th percentile is complexity 16; 599 functions are at
15 or more and 181 at 25 or more. The most complex are the hand-written
lexers and scanners (`x86asm` scanners at 81, `asn1.lex` at 76,
`sql.parser.scan` at 72) and the resolvers (`linker.resolve` 68,
`Corpus.use` 65). Integration tests rank high as well (up to 76), from their
`if err != nil` checks: ranking must leave test code out.

## Hotspots

A function that is complex and changes often is a hotspot. Archify reads
one revision and cannot compute this; the client already walks the
history for [co-change](co-change.md).

### Change frequency

- **From the same walk**, with the same rules: the newest 1,000 ancestors,
  merges and commits over 50 files skipped, renames followed, lock files
  left out, and nothing with fewer than 100 commits counted. It is per
  file: per-function counts would need a line diff of every commit.
- **Storage**: counts move with every commit, so, as with change pairs,
  they live in `.codeboard/history`, not on file nodes, which would resend
  every touched file. Each extracted file changed in at least 4 counted
  commits gets one `churn` node, keyed `churn:<path>`, with `attrs.file`
  and `attrs.commits`: the count rounded down to a power of two (4, 8, 16,
  ...). The history file then changes only when a file crosses a step. It
  is written even when no files pair.
- **No edges**: the server joins a churn node to the file's declarations
  by key (`churn:` and the declaration's file path), so no edge kind needs
  leaving out of degree, communities, paths and diffs.
- **Kept out of the way**: churn is a synthetic node kind (exports leave it
  out unless asked), never a hub, never changed code in `graph_impact`, not
  embedded, and not in `graph_find` unless `kinds` names it: it is named by
  its file's path and would otherwise match every search for the file.

### Between branches

Built 2026-12-21. `graph_diff` between branches adds `hotspots`, each list
riskiest first, at most 50 per list with totals:
- **new**: a head hotspot whose base complexity was under the threshold,
  or which was not there;
- **worse**: a head hotspot whose complexity rose;
- **fixed**: a base hotspot whose head complexity is under the threshold,
  or which is gone.

The comparison is by complexity alone. A hotspot also needs churn, and
churn moves with history, not with the code, so a declaration does not
become new because its file crossed a commit-count step.
`codeboard client check` lists new and worse hotspots, and fails on
them only with `--hotspots-block`.

### Ranking

`graph_report` has a hotspots section (stored report format 4), after the
hubs, in its JSON, its Markdown and the portal's report view:

- Functions and methods with complexity of at least 10, outside test and
  generated code, in files with a churn node.
- Ranked by complexity times the file's commits, highest first, then by
  key. Top 20, at most 3 from one file: a file's functions share its
  count, so one busy file of complex functions would fill the list.
- Each entry has the function, its file and lines, complexity, nesting,
  the file's commits and the score.

`graph_node` gives every node its file's `file_commits` (0, and left
out, without a churn node) and marks `hotspot: true` on a function the
report's rule would rank. `graph_affected` lists `hotspots`: those among
the node and its dependents, riskiest first, at most 20 and without the
per-file limit, since a blast radius is already narrow. They are what a
change reaches that is hardest to change safely. Both use the report's
query (`CodeHotspots`, with its `keys` filter), so the three never
disagree.

### Measured on this repository, 2026-12-20

Extraction with history took 11 seconds. 157 files have churn nodes (89 at
4, 43 at 8, 20 at 16, the rest up to 128), which put 438 nodes and 227 KB
in the history file. 281 functions qualify. Before the per-file limit,
`internal/extract/link.go` (32 commits) held 10 of the top 20. The top
entries are `linker.resolve` (complexity 68 × 32), `Corpus.use` (65 × 16)
and `linker.span` (31 × 32): the code that resolves references, which
most extractor changes pass through.

### Limits

- **File-level counts** credit every function in a file with the file's
  changes. `internal/extract/extract.go` reaches 64 because each extractor
  change bumps its `Version` line, so `SkipDir` (complexity 10) ranks as a
  hotspot. Per-function counts from line diffs would fix this.
- **Shallow clones** count less history, as for change pairs.
- **Open**: whether the thresholds belong in `.codeboard/config` or in the
  rules file, and whether the rules gain a `complexity` limit with
  baselines, as Archify's shared thresholds are.
