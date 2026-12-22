# Decision: architecture rules checked against the code graph

Status: accepted in part, 2026-12-20. Built: the rules file and its three
kinds, rule nodes, `graph_rules`, the report's rules section,
`codeboard client rules check`, baselines (see "Baselines") and declared
components (see "Components and drift"). Violations a
change introduces and fixes are in `graph_diff` (as `rules`, and drawn
with `diagram`), `graph_impact` in graph mode (as `rules`, counted in its
summary, so also in `pr_impact` and `pr_triage`) and `codeboard client
diagram` (`module-diff-diagram.md`). Both compare the head's rules against
each branch's module graph, each the other's baseline (`RuleChanges`). A
`graph_diff` from ingest history (`since`) has none, as an older commit's
module graph cannot be rebuilt. `graph_node` on a package or file lists
the rules that name its module or that it breaks (an `allow` rule names
only the modules allowed), with the violations involving it
(`RulesForModule`); declarations carry none, so that the common lookup
does not read the whole module graph. The MCP prompts are built
(`internal/mcp/prompts.go`, mirrored by the client proxy; see "MCP
prompts"). The signal on introduction is built (see below). Code:
`internal/codegraph/rules.go` (parsing and evaluation, shared by server
and client), `internal/codegraph/rules_read.go`, `internal/extract/rules`,
`internal/client/rules.go`, `cmd/codeboard/client_rules.go`. The
repository's own rules are in `.codeboard/rules`. It reuses the module
graph behind `graph_cycles` (`code-graph-cycles-and-diff.md`), sits beside
[findings](code-graph-findings.md) and [pull request impact](pr-impact.md),
and proposes MCP prompts so that agents and people ask these questions
without having to know the tools.

## Problem

Repositories state their layering in prose, and an agent reads it as
advice. This one says the same rule in five places:

- `AGENTS.md`: "Keep `internal/memory` independent of `internal/mcp`."
- `CONTRIBUTING.md`: "`internal/memory` must not import `internal/mcp`."
- The `internal/memory` package comment: "It must not depend on any
  transport adapter (MCP, HTTP)."
- The `internal/mcp` package comment: "It depends on internal/memory,
  never the reverse."
- `docs/handoff/01-foundation.md` and `docs/release-checklist.md`, which
  point at the test.

Two such rules are enforced, each by a test written for that one rule:

- `internal/memory/imports_test.go` runs `go list -deps` and forbids
  `internal/mcp` and the MCP SDK.
- `internal/mirror/noexec_test.go` parses every Go file and forbids
  `os/exec` outside an exemption list.

That works, but every rule costs a bespoke test. The tests are Go only.
They run in CI, after the agent has finished. An agent learns a rule
exists when it breaks it.

The graph already holds the answer, but asking for it is unreliable.
Measured on 2026-12-01 at `54d5c5d`:

| Call | Result | Truth (`go list`) |
| --- | --- | --- |
| `graph_path` `internal/memory` → `internal/mcp`, `edge_kinds: [imports]`, directed | not found | no path: correct, by accident |
| `graph_path` `internal/mcp` → `internal/memory`, same | **not found** | `internal/mcp/server.go` imports it |
| `graph_path` `internal/mcp` → `internal/memory`, `[contains, imports]` | found in two hops | correct |
| `graph_path` `internal/memory` → `internal/mcp`, `[contains, imports]` | still running after 120 s; a concurrent call got a 502 | no path |

`imports` edges run from a file to a package, and a package reaches its
files through `contains`, so a package-to-package question needs both
edge kinds. Asked with `imports` alone, every rule appears to hold. Asked
correctly, a rule that holds, which is the usual case, is the most
expensive query `graph_path` can get: it has to exhaust the search before
it can say "not found". An agent checking a rule this way gets either a
false pass or a timeout. (The backend ran on for 27 minutes after the
call gave up; `research/perf/graph-queries-2026-12-01.md` has why, and why
even short paths are slow under RLS.)

## What exists to build on

- **The module graph.** `importCycles` (`internal/codegraph/cycles.go`)
  folds files into their packages with `CodePackageFiles`, reads
  `CodeImportEdges`, and leaves out test code, Rust and dependency nodes.
  This repository has 3,008 import edges. A reachability check per rule
  over that graph costs microseconds, not a recursive SQL search.
- **Dependency nodes.** Imports of modules outside the repository resolve
  to nodes such as `dep:go:github.com/modelcontextprotocol/go-sdk`. Only
  `internal/client` and `internal/mcp` import it today (`go list`).
- **Standard library imports were not in the graph.** `os/exec` had no
  node, so `TestNoProcessExecution` could not be expressed as a rule.
  They now are, for rules only (see "Standard library imports").
- **Repository configuration.** `.codeboard/config` holds `key = value`
  lines (`repoConfigValue`, read from the commit, inside the root only).
  `codeboard:mirrors` (`co-change.md`) is the precedent for authors marking
  intent in the repository rather than on the server.

## Proposal

### Rules live in the repository

The rules go in a file, `.codeboard/rules`, one rule per line. It is
versioned with the code it governs, reviewed in pull requests, and the
same on every branch that has it. A trailing comment is the rule's
reason, and it is shown with every violation.

```
# .codeboard/rules
forbid internal/memory -> internal/mcp            # AGENTS.md: the engine has no transport
forbid internal/memory -> dep:go:github.com/modelcontextprotocol/*
allow  dep:go:github.com/modelcontextprotocol/* <- internal/mcp internal/client
acyclic internal/**
```

There are three kinds of rule:

- **`forbid A -> B`:** no module matching `A` reaches a module matching
  `B` through imports, directly or transitively. `forbid direct A -> B`
  checks direct imports only.
- **`forbid A -> B except C ...`** (built 2026-12-21): as `forbid`, but
  modules matching `C` are exempt. They are not checked as importers, and
  a chain through one does not count, so the modules behind a trusted
  boundary (`internal/shim`) may use it. A `C` that is itself a target
  is still reported. `except` works with `forbid direct` too, `with tests`
  may come before or after it, and it is part of the rule's identity, so
  adding it re-baselines the rule.
- **`allow B <- A1 A2 ...`:** only the listed modules may import `B`
  directly.
- **`acyclic A`:** no import cycle among the modules matching `A`. This
  makes `graph_cycles` enforceable for part of a repository.

Patterns are globs over module keys: a Go package, another language's
file, `dep:ecosystem:name`, `crate:NAME` (a Rust crate) or
`std:ECO:path` (a standard library module of Go, Python or Rust; see
"Standard library imports"). In `std:` and `dep:` patterns the
`std:ECO:` part is a segment of its own, so `std:python:**` matches all
of Python's standard library and `dep:go:**` every Go dependency. They match what `graph_cycles` already
treats as modules. Test code is left out, as it is for cycles, unless a
rule says `with tests`.

A line that does not parse, or a pattern that matches no module, is
itself reported. A rule about a package that has been renamed should
fail loudly, not pass forever.

### The extractor records them; the server evaluates them

The client reads `.codeboard/rules` from the commit, like
`.codeboard/config`, and adds one `rule` node per line to that file's
graph, with its line and reason. Rules are therefore deterministic from
repository content and versioned with the extractor. The server
evaluates them on read, over the module graph `importCycles` builds,
because the server needs the whole graph and the client may have sent an
incremental ingest.

Rules are nodes, but findings are not (`code-graph-findings.md`), because
rules are few and fixed. `graph_node` and documents can name them, and a
rule node adds negligible weight to communities. Violations are not
stored: they are computed on each read, and they change with every
commit.

A violation names the rule and gives one shortest chain of imports from
`A` to `B`, with the file and line of each import, the same shape as
`ImportCycle.Path`.

### Surfaces

- **`graph_rules`:** each rule with its status (holds, violated or
  invalid) and, for a violation, its chain. It takes `ref`, so it can be
  run on a branch.
- **`graph_report`:** a rules line (held, violated, invalid), with the
  violations listed before the hubs. A violated rule is more urgent than
  a surprise.
- **`graph_diff` and `pr_impact`:** violations introduced and fixed
  between two branches. The rule that a pull request breaks is a better
  review comment than its blast radius.
- **`graph_node`:** for a module, the rules that name it, so an agent
  about to add an import sees the boundary first.
- **A signal on introduction.** When a sync makes a rule fail that held
  on the previous ingest of that branch, the agent whose session synced
  it (`client-attribution.md`) gets a signal naming the rule, the chain
  and the reason. That is the fastest feedback available: seconds after
  the commit, while the change is fresh, not in CI.
  Built 2026-12-21. When the graph has rules, or the sync writes the
  rules file, the ingest keeps the module graph from before it writes
  and, in the same transaction, checks the rules as they are after it
  against both (`RuleChanges`), so a rule added together with the code
  it forbids counts as introduced. The result's `rules_introduced` holds
  at most 20 violations. `AfterIngest` (`internal/server/rulesignal.go`)
  signals them to the syncing agent, or else to the syncer's agents
  present in the scope; nobody present is not an error. A graph without
  rules pays one lookup of the rules file per ingest. The client's sync
  output does not show them yet: the RPC response has no field for them.
- **`codeboard client rules check`:** evaluates the rules over the
  client's own extraction of the working tree, without the server. It
  exits non-zero on a violation, for CI and pre-commit hooks. This needs
  the evaluation to be a pure function over the module edges, shared by
  client and server.

The bespoke tests can stay. Once the rules are built, the
`internal/memory` test becomes two lines in `.codeboard/rules`, and the
test can be retired or kept as a cross-check.

### Baselines

A repository with existing violations cannot turn a rule on without
fixing all of them first, so a check can compare against a **baseline**:
another revision of the same repository. The rules are always the checked
tree's; they are evaluated against the baseline's module graph too, and a
violation whose key the baseline also gives is marked `in_baseline` and
not counted as new. A check fails only on an invalid rule or a new
violation, so the number of violations can only go down: a ratchet.

A violation's key is the rule's identity (kind, patterns and `with
tests`, not its line or reason) and the modules involved: `from>to` for
`forbid` and `allow`, the cycle's members for `acyclic`. Lines are left
out so a baseline survives unrelated edits. The baseline is computed from
the graph at that revision, never stored by hand, so it cannot go stale.

- `graph_rules` takes `baseline`, a branch synced to the server (`""`
  for the repository's main or master graph).
- `codeboard client rules check --baseline origin/main` extracts that
  commit locally, so CI needs no server. It exits 1 on an invalid rule or
  a new violation and 2 when the check cannot run.

Archify's `review.json` (`docs/roadmap/archify-gaps.md`) prompted this;
Archify stores a baseline file, which goes stale as the code moves.

### Components and drift

Pairwise rules say what must not happen; they do not say what the
architecture is. Archify (`docs/roadmap/archify-gaps.md`, section 2) has
people declare components and fails a pull request when the code drifts
from them. Two more kinds of line do that here:

```
component store   internal/postgres/**
component service internal/memory internal/codegraph
component edge    internal/mcp internal/rpc/**
depends service -> store
depends edge -> service store     # the transports call the engine, never the reverse
```

- **`component NAME PATTERN...`** names the modules its patterns match.
  A component's check is **drift**: a direct import from one of its
  modules into a module another component holds, which no `depends`
  line allows. Each violation says which components the import joins
  (`why`) and gives the import's file and line. `with tests` counts test
  imports, as for other rules.
- **`depends A -> B C`** lists the components `A` may import. It holds
  once every name in it is a declared component. It may come before the
  components it names.
- A module two components match belongs to the first (by line); the
  later component reports it as a violation, since the declaration is
  ambiguous. A second line with a name already used is invalid, as is a
  `depends` naming an undeclared component.
- **Unmapped** modules are the repository's own modules that no
  component holds but that import, or are imported by, a module one
  does: code next to the declared architecture but outside it, such as a
  new package. `graph_rules` and `rules check` list them, and the report
  counts them. They are not a failure, so a repository can declare its
  components one at a time. Modules with no connection to any component
  (documents, Dockerfile stages, dependencies) are left out: on this
  repository the unfiltered list had 100 entries, mostly those.

Drift is checked on direct imports, unlike `forbid`: a layered design
allows `edge -> service -> store` without `depends edge -> store`, and a
transitive check would demand it. Violation keys are the component's
identity (name and patterns) and the import's two modules, so baselines
work as for the other kinds.

Tried on this repository with seven guessed components (platform,
store, extract, engine, transport, client, cli), the check found 50
drifting imports in three components. The guesses, not the code, were
wrong, for example `internal/extract` imports `internal/codegraph` for
its types. That is the intended use: write down the architecture you
believe in, and read what the code says back. The repository's own
`.codeboard/rules` does not declare components yet.

Not built: comparing declared components with the discovered
communities in `graph_report` (a community spread across components, or
a component split across communities).

### What the module graph holds

The same function builds the module graph on the server (from the stored
graph) and on the client (from an extraction): `contains` folds files
into Go packages, then `imports` edges join modules. Imports from
manifests (`go.mod`, `go.work`, Cargo manifests, MSBuild `.props`, any
node marked `manifest`) are left out: they declare dependencies, and an
`allow dep:go:x <- internal/mcp` rule would otherwise fail on `go.mod`.
Imports between dependency nodes (lockfiles) are left out too. Unlike
cycles, Rust is kept: a rule about layering inside a crate is meaningful.
A pattern must match a module that imports or is imported, or a package.

### Rust crates

A Rust file is its own module, so layering between modules inside one
crate stays expressible (`forbid crates/core/src/domain/** ->
crates/core/src/infra/**`). A pattern `crate:NAME` also matches every file
module of a crate (built 2026-12-21). `NAME` is the crate's name;
hyphens and underscores are alike, and it may be a glob (`crate:api_*`).

```
forbid crate:api -> crate:db      # go through core
allow  dep:cargo:sqlx <- crate:db
component web crate:api crate:web_*
```

A file belongs to the crate whose manifest directory is the deepest one
holding it (`RustCrates`). The manifests are the `package` nodes of
`Cargo.toml` files, which the extractor already emits. The client reads
them from its extraction and the server with `CodeCargoPackages`, so no
extractor change was needed. Folding files into crates, as Go folds files
into packages, was the alternative. It was rejected because rules could
then no longer reach inside a crate. A `crate:` pattern that matches no
module makes the rule invalid, as a path pattern does.

### Standard library imports

Built 2026-12-21, extractor `codeboard/112`, for Go. A pattern
`std:go:PATH` matches a Go standard library package:

```
forbid cmd/** internal/** -> std:go:os/exec except cmd/codeboard-shim internal/shim
forbid internal/memory -> std:go:net/**
```

This repository's `.codeboard/rules` now holds the first rule, the
imports half of `TestNoProcessExecution`. It was first an `allow` rule,
which only checks direct imports and had to list `research/**`. With
`except` it covers every package under `cmd` and `internal`, as the test
does, transitively. The test stays, because it
also forbids calls such as `syscall.Exec`, which a rule over imports
cannot see.

The open question was how many edges recording them would add.
`research/scripts/stdlib-import-count` measured this repository on
2026-12-21:
- 4,054 file-level standard library imports (1,486 from tests) of 89
  packages;
- against 3,311 `imports` edges and 149,000 edges in all.

As edges they would more than double the imports. They would also make
`strings` (525 files) and `context` (431) the largest hubs, and pull
communities around them. Dependency nodes were no option either:
migration `00047` fetches every Go `dependency` node as a reference
graph, and advisories and upgrade impact read them.

So they are a file attribute, `attrs.std_imports`, a list of
`"path:line"`. A rule check reads it from the extraction on the client
and with `CodeStdImports` on the server. It becomes `ModuleGraph.Std`:
- edges from the file's module (its package) to `std:go:PATH` modules;
- read only by the rule evaluator;
- left out of cycles, module diffs, diagrams and the report.

Three details:
- **A `std:` pattern that matches nothing does not make a rule
  invalid.** `forbid … -> std:go:os/exec` holds best where nothing imports
  it. A misspelt package would then pass silently. So `codeboard client
  rules check` warns, in its text and as `pattern_warnings` in its JSON,
  on a `std:` pattern that matches nothing the standard library has:
  - Go: against the embedded package list;
  - Python: the top-level module, against `sys.stdlib_module_names`;
  - Rust: the crate and its top module, against a list in
    `internal/client/stdpatterns.go`.

  It also warns on an ecosystem with no recorded imports (`std:java:`).
  These are warnings, not rule results, so the client and the server
  never disagree on a rule's status. The server has no catalogue and
  does not warn.
- **Bounds.** Each path is listed once, paths over 64 bytes are skipped,
  and at most 128 are kept per file. A file cannot then push its
  attributes past the 16 KiB limit, which would fail the whole ingest.
- **Not shown.** `graph_node` and other views do not show the list, and
  `graph_neighbors` cannot answer who imports `os/exec`. `graph_rules`
  can, with a rule.

Python and Rust followed the same day (extractor `codeboard/114`):
- **Python, `std:python:os/path`.**
  - The module path is written with slashes.
  - It counts when its top-level name is in `sys.stdlib_module_names`
    and no repository module resolves it. A local `logging.py` is not
    the standard library.
  - Imports inside functions count too, since lazy imports are common.
  - The list is CPython 3.15's (`internal/extract/python/stdlib.go`,
    regenerated with `research/scripts/python-stdlib.py`). A module a
    later Python adds is missed until then, which leaves a rule
    unchecked, never wrong.
- **Rust, `std:rust:std/process`.**
  - The key is the crate (`std`, `core`, `alloc`) and its top module.
  - It comes from `use` declarations. A path written out in full at a
    call (`std::process::Command::new`) is not an import, and is not
    seen.
  - A workspace crate or a name in scope called `core` is not the
    standard library.

`codegraph.StdEcosystems` maps a file's language to the key's ecosystem.
Both the client and the server read the list from file nodes only. The
first Go version also put it on every declaration, because a Go file's
attributes are shared with its declarations; that was fixed in
`codeboard/114`. This repository has 4,066 entries in 870 Go files and 18
in 4 Python files: 53 KB in all.

## MCP prompts: asking the questions

Built 2026-12-21 as the table below describes. Arguments are filled in as
one-line code spans, so a typed value cannot end the span or add a
paragraph of instructions. A unit test checks that every tool a prompt
names exists. `why-linked` tries `graph_lookup`'s call chain first.

The rules, and most of what the graph can answer, are only used by
people who already know the tool names. `graph_report` already ends with
suggested questions, each with the tool call that answers it, and
`hook-guard` already adds a hint before shell reads. The next step is a
set of **MCP prompts** that package the common questions. Claude Code
lists a server's prompts as `/mcp__codeboard__<name>` commands, and other
MCP clients list them in their own ways, so one implementation reaches
every client.

| Prompt | Arguments | Tools it directs the agent to |
| --- | --- | --- |
| `before-change` | node or file | `graph_affected` (dependents, tests, monitors, `changes_with`, documents), `graph_rules` for its module |
| `review-branch` | branch | `graph_diff`, rules introduced or fixed, new surprising connections, `pr_impact` |
| `orient` | none | `graph_report`, then the two largest communities |
| `check-rules` | ref (optional) | `graph_rules`; for each violation, `graph_node` at the import |
| `upgrade` | dependency, version | `graph_advisories`, `graph_upgrade_impact`, then `graph_affected` on the use sites for the tests |
| `why-linked` | two nodes | `graph_path` with the edge kinds that answer it (`contains` and `imports` for packages) |

The prompts carry the knowledge that the measurements above show agents
lack, such as which edge kinds a package question needs. They are served
by `internal/mcp` and versioned with the server. The client's MCP proxy
(`internal/client/mcpproxy.go`) reconciles tools, resources and resource
templates from the server today, but not prompts, so it needs the same
reconciliation for prompts.

A shipped Claude Code skill (`SKILL.md`) is the alternative. It would
work only in Claude Code and would need installing and updating per
repository. The skills stage of the roadmap
(`docs/roadmap/experience-loop/prompts/04-skills.md`) packages approved
memories for that path. These prompts are product behaviour, not team
knowledge, so they belong in the server.

## Alternatives considered

- **Tell agents to use `graph_path`.** Without a tool, the measurements
  show false passes and timeouts, and nothing is recorded or reported.
- **Rules on the server, edited in the portal.** This makes rules
  per-scope rather than per-commit, so a branch cannot change a rule
  together with the code it governs, and nothing is reviewed in the pull
  request.
- **Existing tools** (go-arch-lint, depguard, import-linter,
  dependency-cruiser). They are good and specific to one language. A
  repository can keep using them. Codeboard's rules are for agents that
  have no CI in the loop, and for boundaries that cross languages and
  dependencies.

## Open questions

- **Standard library imports.** Answered 2026-12-21: about 4,000
  edges in this repository. Recorded as a file attribute instead (see
  "Standard library imports").
- **Rules beyond imports.** For example, "no route reaches
  `internal/postgres/db` without passing `internal/memory`". That is a
  path constraint over calls, closer to findings' graph rules (built:
  `code-graph-findings.md`, which walk calls from entry points on the
  client), and much more expensive on the server. Imports first.
- **Exemptions.** Answered 2026-12-21: `forbid` takes `except`. `allow`
  only checks direct imports and cannot say "everything here except
  these", which is what `noexec_test.go`'s exemption list says.
- **Rule nodes from prose.** Could the five prose statements of this
  repository's rule be proposed as rules automatically? Probably not: the
  phrasing varies too much. A prompt that asks the agent to draft
  `.codeboard/rules` from `AGENTS.md` is cheaper and reviewed.
