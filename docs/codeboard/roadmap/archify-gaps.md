# Gaps found by comparing with Archify

Status: proposal, 2026-12-20. Sections 4 (baselines, with the
architecture rules they need), 6 (unresolved calls), 1 (complexity and
hotspots), 2 (components and drift) and 3 (todos that cite problems)
are built; section 5 is built in part (2026-12-21: Mermaid and SVG
diagrams, in `graph_diff` and `codeboard client diagram`), and its UI will
be Hagane's. Claims about Archify
come from reading its source at `tt-a1i/archify@fdca69d` (v3.4.0,
Apache-2.0), not from running it. Checked again on 2026-12-21: v3.4.0 is
still the latest release, and the commits since (to `35b2230`) change its
website (benchmark pages, a client-side Mermaid editor) and governance,
not the Skill, its rules or its languages.

Baselines for findings and hotspots (section 4) were built 2026-12-21.
So were rules over Rust crates (`crate:api`) and Go standard library
packages (`std:go:os/exec`), see
[architecture rules](../decisions/code-graph-rules.md). Unresolved imports
(section 6) are counted since 2026-12-21 for Python and TypeScript
relative imports, Rust `mod` declarations, Zig `@import` and Bash
`source`; other languages are not yet counted.

## What Archify is, briefly

[Archify](https://github.com/tt-a1i/archify) is an Agent Skill that turns an
idea, plan or repository into one standalone interactive HTML diagram. It
has two halves:

- **Diagrams.** The agent writes a typed JSON description and a
  deterministic renderer draws it. The renderer's golden tests require
  byte-identical output. The diagram's content is whatever the model
  wrote, so the same request gives a different diagram each time.
- **Code analysis** (`archify/modules/code-analysis`). Static, with no LLM.
  It extracts imports, symbols and calls for JS/TS, Python, Java, Kotlin,
  Go, Rust and C/C++. It groups files into modules and runs rules:
  import cycles, module cycles, hubs, concentration, function complexity,
  duplicates and declared layer boundaries. Findings become "AI tasks" for
  an agent to fix.

Archify has no server, no persistent graph, no multi-user model and no
agent coordination. Codeboard's graph is broader in almost every respect:
languages, edge kinds, communities, paths, co-change, monitors, exports
and PR impact. The gaps below are the few places where Archify does
something Codeboard does not, or has not built yet.

Already covered by existing proposals, so not repeated here:

- Declared layer boundaries: [architecture rules](../decisions/code-graph-rules.md).
- Lint and SAST results: [findings](../decisions/code-graph-findings.md).
- Near-duplicate code: [similarity](../decisions/code-graph-similarity.md)
  already joins declarations whose embeddings are close.

## 1. Function complexity, and hotspots

**Built** 2026-12-20, for Go and every tree-sitter language, with
hotspots in `graph_report`, `graph_node` and `graph_affected`: see
[function complexity](../decisions/code-complexity.md).

**Archify:** every Python, JS/TS and Java function carries complexity and
nesting measurements from the extractor, checked against shared thresholds
(`evaluate/rules/complexity/`).

**Codeboard:** symbol nodes have no size or complexity measurements.
`graph_hubs` ranks by connectivity, not by how hard a function is to change.

**Proposal:**

- The extractor records, for each function and method, its line count,
  cyclomatic complexity and maximum nesting depth. Go uses `go/ast`, and
  the tree-sitter languages use a per-grammar list of branch node types.
  These values depend only on the source, so they stay deterministic.
- The graph worker combines complexity with change frequency from the
  history that [co-change](../decisions/co-change.md) already walks.
  A function that is complex and changes often is a **hotspot**. Archify
  cannot compute this, because it reads only one revision.
- Surfaces: `graph_node` shows the measurements. `graph_report` gets a
  hotspots section next to the hubs. `graph_affected` flags a hotspot in a
  change's blast radius.

**Open:** whether thresholds belong in `.codeboard/config` or in the rules
file, and which grammars need special handling (`match` arms, `?`
operators, short-circuit operators).

## 2. Intended architecture, and drift

**Built** 2026-12-20: see "Components and drift" in
[architecture rules](../decisions/code-graph-rules.md). The comparison with
communities was built 2026-12-21 (`CompareComponents`). `graph_report`
lists two cases, worst first, at most five of each:
- a component of 10 or more nodes spread over 3 or more communities, none
  of which holds half of it (`component_splits`);
- a community of 10 or more nodes in which two or more components each
  hold a fifth (`community_spreads`).
Drift is checked on direct imports between components, rather than
compiling `depends` to transitive `forbid` rules, so layers need not
list what they reach only through another layer.

**Archify:** a person or agent declares components, the analyzer maps them
to code modules, and modules with no component are listed. The
`archify-action` GitHub Action fails a pull request when the code drifts
from the declared architecture.

**Codeboard:** communities are *discovered* (Leiden), and the proposed
rules are *pairwise* (`forbid A -> B`). Nothing records the intended
components and their allowed dependencies as one model.

**Proposal:** extend `.codeboard/rules` with component declarations:

```
component engine   internal/memory/** internal/postgres/**
component adapters internal/mcp/** internal/rpc/**
depends   adapters -> engine          # adapters call the engine, never the reverse
```

- `depends` lines are the only dependencies allowed between components;
  any other dependency between components is a violation. They compile to
  `forbid` rules, so they reuse the same evaluator.
- A module matched by no component is reported as **unmapped**, and one
  matched by two components is reported as ambiguous.
- `graph_report` compares the declared components with the discovered
  communities: a community spread across several components, or a
  component split across many communities, is worth looking at.
- `codeboard client rules check` (already proposed) is the CI drift
  guard. No separate action is needed.

## 3. Findings become todos, with pinned evidence

**Built** 2026-12-20, with the todos themselves, which did not exist yet
(this section said they did): see [todos](../decisions/todos.md). Rule
violations, cycles, hotspots and findings imported from SARIF
([findings](../decisions/code-graph-findings.md), a first cut built for
this) can be cited. Evidence is the problem's facts rather than a hash of
its source, because the server holds source only in full source mode. A
sync or upload that changes a claimed todo's check signals its claimant.

**Archify:** each finding becomes a Markdown "AI task" built by fixed
templates. The evidence is pinned by a SHA-256 of the exact source range.
Before a task is copied, the evidence is checked again against the working
tree, and a later run says "no longer detected" instead of "fixed".

**Codeboard:** planned shared [todos](../decisions/codeboard-architecture.md#todos)
with claims, but nothing turns a rule violation, cycle, hotspot or finding
into one, and nothing checks whether a todo's reason still holds.

**Proposal:**

- `todo_create` accepts a `source` link to a rule violation, cycle,
  hotspot or finding. It stores the subject nodes and a hash of each cited
  source range at the commit where the problem was found.
- `todo_claim` and `todo_list` re-check those hashes against the branch
  head. When the cited code has changed, the todo is marked **stale**.
  When the problem is gone from the graph, it is marked **no longer
  detected**. Both statuses report what changed, not that the problem
  was fixed.
- One todo per problem. A problem that comes back reopens its todo
  instead of creating a duplicate. The key is the rule and subject, not
  the message text.
- A signal goes to whoever claimed the todo when its evidence changes.

This uses the one thing Archify does not have: several agents sharing one
queue of claimable work.

## 4. Baselines, so CI fails only on new problems

**Built** 2026-12-20, with the rules: see "Baselines" in
[architecture rules](../decisions/code-graph-rules.md). Findings and
hotspots followed on 2026-12-21:
- `graph_findings` takes `baseline` and marks each finding `in_baseline`
  ([findings](../decisions/code-graph-findings.md));
- `graph_diff` lists new, worse and fixed hotspots
  ([complexity](../decisions/code-complexity.md));
- `codeboard client check --base main` is the server-backed CI gate for
  all three. It fails only on what the branch adds: findings at or above
  a level and in chosen categories, and hotspots only when asked. Archify
  fails at a configured severity in the same way.

**Archify:** `review.json` compares each run with a saved baseline. The CI
check fails only on findings at or above a configured severity, and the
summary counts suppressed findings.

**Codeboard:** `graph_diff` and `pr_impact` compare two branches, but
there is no recorded baseline. An existing repository with fifty cycles
cannot turn on `acyclic` without fixing all fifty first.

**Proposal:** a baseline is the set of problem keys (rule and subject,
as in section 3) recorded at a named ref. `rules check --baseline main`
fails only on keys missing from the baseline. `graph_report` counts how
many baseline problems remain, so the number can only go down (a ratchet).
The baseline is computed from the graph at that ref, not stored by hand,
so it cannot go stale.

## 5. A diagram of what a pull request changes

**Built in part** 2026-12-21: the module diff and its Mermaid and SVG
drawings, from `graph_diff` with `diagram: mermaid|svg` and from
`codeboard client diagram --base REV` without a server. See
[module diff diagrams](../decisions/module-diff-diagram.md). The SVG is
laid out in layers by the renderer, not from the stored layout, which
the proposal below assumed. `pr_impact` and `pr_triage` return a pull
request's diagram with `diagram: true`. They are read-only: the proposal
below assumed `pr_triage` posts a comment, and it does not. Posting the
diagram to GitHub, and a portal view, are not built.

**Archify:** the `archify-pr` skill attaches a diagram of a pull request's
architectural change to the GitHub PR or GitLab MR.

**Codeboard:** `pr_impact` and `graph_diff` return text, and the layout
exports (SVG, JSON Canvas, GraphML) draw the whole graph or a
neighbourhood. Nothing draws a diff.

**Proposal:** an `svg` (and Mermaid, for Markdown comments) export of the
module-level diff: the modules a PR touches, the dependencies it adds or
removes, and the rules it breaks or fixes, laid out from the stored
layout so positions are stable between pushes. `pr_triage` can attach it
when it comments (it does not comment; see the status above). Because it is drawn from the graph rather than written
by a model, two runs on the same PR give the same picture, which
Archify's model-written diagrams cannot.

graphify added a Mermaid call-flow export in v0.9.132
(`docs/decisions/graphify-parity.md`, gap 4); the same export closes that
gap too.

## 6. Say what the graph does not know

**Built** 2026-12-20: see [unresolved calls](../decisions/unresolved-calls.md).
Imports that match no file are counted since 2026-12-21: relative imports
in Python and TypeScript, Rust `mod` declarations with no file, Zig
`@import` of a missing file and Bash `source` of a missing repository
path. Other languages' imports are not.

**Archify:** every capture names its call model (for example
`js-ts-lexical-v5`), and its documents list exactly what each model leaves
unresolved. "An empty array without a recognized model does not establish
that calls were collected."

**Codeboard:** edges carry `EXTRACTED`, `INFERRED` or `AMBIGUOUS`, but
`graph_report` does not say how much was left unresolved per language. An
agent cannot tell "no callers" from "callers we cannot see" (dynamic
dispatch, reflection, unresolved imports).

**Proposal:** the extractor counts call sites and imports it could not
resolve, per language and file. `graph_report` shows the counts.
`graph_affected` and `graph_neighbors` add a note when a node's file has
unresolved calls, so "no callers" comes with a warning attached.

## Not adopting

- **Host toolchains in the extractor.** Archify's Go, C/C++ and Java
  adapters call the host's `go`, `libclang` and JDK, the Java pass has a
  wall-clock budget, and results differ by machine. Codeboard's in-process
  `go/types` and tree-sitter-in-WASM design avoids this; keep it that way.
- **Model-written diagrams.** Codeboard draws from the graph. If a person
  wants an explainer, an agent can pass Codeboard's graph output to
  Archify.

## Suggested order

1. Baselines (4), because rules are not usable on existing repositories
   without them. Build them with the rules.
2. Unresolved counts (6): small, and they make every other answer more
   trustworthy.
3. Complexity and hotspots (1).
4. Findings to todos (3), once rules and findings exist to feed it.
5. Components and drift (2), as an extension of rules.
6. PR diff diagrams (5). Mermaid, SVG and `pr_impact`/`pr_triage` done;
   posting to GitHub and the portal next.
