# Decision: documents linked to code by history

Status: proposed, 2026-11-28. Not built. Builds on
[files that change together](co-change.md), which it shares a history walk and
a synthetic file with, and on [extraction coverage](extraction-coverage.md).

## Context

A document reaches code in the graph only when its text names that code:

- **Markdown:** links and backtick spans that are paths, symbols, commands,
  environment variables or configuration keys (`internal/extract/markdown`).
- **Diagrams:** labels that name paths or symbols, and class or entity names
  that match types and tables (`internal/extract/diagram`, `xmldoc`).
- **Comments:** comments that name a document, and a README's link to the
  packages in its directory (`comments.go`).

Much of what a document describes goes unnamed. `code-graph-paths.md` names
`mixedpath.go` and `query.go`, but also `ShortestPath`, `CodePathEdgesFrom`
and `graph_path`, which resolve to nothing. `co-change.md` names three files
and leaves out `client/history.go` and `extract/cochange.go`, which it was
written with. Voucher's `server/server.drawio.svg` names no Go files at all.
`graph_impact` can't say "this change touches code `co-change.md`
describes" when no edge says so.

The history shows these links. `changes_with` (`co-change.md`) can't find
them, because it drops these pairs on purpose:

- At least 4 shared commits. Most decision records change 1 to 5 times.
- A ratio over the more often changed file. That drops "a design record or a
  test written beside busy code": the code changes without the record.
- Hubs with more than 10 partners.

Pairing a document with every file in its commits is noise too. Commits
bundle features. The commit that added `code-graph-paths.md` touched 69
files: Zig, groups, hub scores and hooks.

## Decision

The client derives `documents` links from the history it already walks for
change pairs, by two rules. Each rule fits a different way of writing
documents (see Measurements).

### Created with the document

Some documents are written in the commit that builds what they describe:
decision records, a spike's README, a pull request's release note.

- **Focused commit:** the commit that added the document touches at most 50
  files and adds at most 12 linkable files. The document links to each
  linkable file the commit added.
- **Bundled commit,** larger than that:
  - Each added file goes to one document the commit adds or edits, the one
    whose text names it best. A file name counts 3. A stem counts 2 (`groups`
    for `groups.go`, `code_layout` for `00025_code_layout.sql`). Otherwise
    the score is the share of the stem's words the text contains.
  - A file needs a score of at least 1 and a single best document, or it
    links to none.
  - Documents at the repository root take no bundled links. A root
    `README.md` or `CLAUDE.md` mentions everything, so it would win
    everything.
  - A bundled commit can give a file to a document it only edits. That is
    how `hubscore.go` reaches `code-graph-communities.md`.
- **Confidence:** 80 for a focused commit, 60 for a bundled one.

### Edited with the document

Some documents are written after the code and then kept up to date with it.
Voucher's package READMEs and draw.io diagrams were written in one docs-only
commit, then edited by the feature commits that changed their package.

- **Which documents:** only those in a directory below the root, and only
  with at least 100 commits counted, as for change pairs.
- **Candidate files:** files under the document's directory that changed in
  at least 2 of the commits editing the document. Its creation and commits
  over 50 files don't count.
- **Kept if:**
  - lift ≥ 3: co · N / (n(doc) · n(file)), as in `co-change.md`;
  - Jaccard ≥ 0.1: co / (n(doc) + n(file) − co).
- **Limit:** the best 10 by Jaccard per document.
- **Confidence:** Jaccard in percent, rounded down to a step of 10, between
  10 and 90.

### Never linked

- **Targets:**
  - documents (links between documents stay with the Markdown extractor);
  - images (`.png`, `.svg` and the like; a PNG beside a diagram is its
    render, not code it describes);
  - data files (`.jsonl`, `.log`, `.csv`, `.tsv`);
  - lock files: the `co-change.md` list plus `.terraform.lock.hcl`;
  - repository meta: `LICENSE`, `NOTICE`, ignore files, `CODEOWNERS`, issue
    templates;
  - fixtures (`testdata/`, `fixtures/`).
- **Sources:** documents in fixtures, and convention files that change in
  most commits (`CHANGELOG.md`, `NEWS.md` and the like).
- **Every link** must have lift ≥ 3. That drops a `Makefile` that changes in
  most commits, which paired with 25 of voucher's documents without it.
- **Already linked:** the server keeps an extracted link from the
  document's text over an inferred one for the same pair, as it keeps a
  `codeboard:mirrors` mark over a history pair.

### Where they live

As change pairs do, and for the same reason: history moves with every
commit, so storing these edges under their own files would resend those
files on every commit.

- **Storage:** each link is a `doc_link` node in `.codeboard/history`, keyed
  `doclink:<document>|<file>`, with `attrs.rule` (`created` or `edited`) and
  `attrs.confidence`. It has a `documents` edge to the file node and a
  `documented_in` edge to the document's file node.
- **Provenance:** `inferred`.
- **Bare file nodes:** a linked file no extractor produced gets one, as a
  change pair's does.
- **Not dependencies:** neither kind is in `DependencyKinds`. Degree,
  communities, hub scores, surprising connections, graph diffs and the
  change log leave them out, as they do `changes_with`.
- **History cache:** the creation rule needs to know which files a commit
  added. The client's cache (`<state>.history.json`) records changed paths
  and renames only. Each change gains an `added` flag. A cache written
  before that has no flags and is rebuilt once.

### Reading them

- **`graph_affected`** on a file lists the documents that describe it
  (`documented_in`), each with rule and confidence. On a document, it lists
  the files the document describes.
- **`graph_impact`** lists, for each changed file, the documents describing
  it that the change leaves alone: "you changed `mixedpath.go`;
  `code-graph-paths.md` describes it". Only links from creation, or with a
  confidence of 30 or more, count there. Weak edit links appear in
  `graph_affected` only.
- **`graph_neighbors`** on a document shows the `doc_link` nodes.

## Measurements

A prototype ran both rules against seven repositories. They were checked
out locally, and five of them were the ones `co-change.md` was measured on.
It reads the newest 1,000 non-merge commits with renames followed, as the
client does. It is deterministic: runs with different hash seeds give
identical output.

**First, which ranking fits.** For codeboard's 46 documents with history,
the files each one names were the answer key, which the rankers never saw:

| Ranker (commits ≤ 50 files) | P@1 | R@5 | MRR |
|---|---|---|---|
| co / n(doc), every file in the doc's commits | 0.11 | 0.35 | 0.31 |
| weighted by 1 / commit size | 0.17 | 0.34 | 0.35 |
| Jaccard | 0.30 | 0.40 | 0.45 |
| added with the doc, then size-weighted | 0.39 | 0.55 | 0.53 |

These figures understate precision: many correct files are not named.
Voucher reversed the order. The creation commit scored worst there (P@1
0.12) and Jaccard best (P@1 0.38). That is why there are two rules.

**The rule as proposed:**

| Repository | Commits | Docs | Docs linked | Links | Created | Bundled | Edited | Already named |
|---|---|---|---|---|---|---|---|---|
| codeboard | 216 | 155 | 47 | 192 | 94 | 97 | 1 | 68 |
| voucher | 243 | 37 | 18 | 108 | 2 | 23 | 83 | 22 |
| infra | 21 | 13 | 10 | 59 | 38 | 21 | – (under 100 commits) | 13 |
| business | 155 | 57 | 5 | 5 | 4 | 0 | 1 | 5 |
| utopia | 993 | 103 | 45 | 162 | 122 | 30 | 10 | 13 |
| forgejo | 1,000 | 112 | 9 | 16 | 14 | 2 | 0 | 0 |
| falco | 1,000 | 21 | 0 | 0 | 0 | 0 | 0 | 0 |

**Precision, judged by hand** on random samples of new links (ones the
document doesn't name), 10 per rule per repository:

- **Created with the document:** nearly all right.
  - Codeboard: `co-change.md` → `client/history.go`, `extract/cochange.go`;
    `client-attribution.md` → `memory/attribution.go` and its migration.
  - Utopia: `0026-a-decision-records-why.md` → `a_decision_records_why.rs`
    and `0038_a_decision_records_why.sql`.
  - Infra: each benchmark results page → the code written for that run.
  - Forgejo: each `release-notes/<PR>.md` → that pull request's templates
    and tests.

  The misses were documents inside fixtures (4 of codeboard's 10, 1 of
  utopia's), now left out as sources.
- **Bundled:**
  - Codeboard 10 of 10: the `docs/handoff/0N-*.md` phase records get their
    phase's code and migration, `code-graph-paths.md` gets `mixedpath.go`.
  - Voucher 10 of 10: `packaging/README.md` → the `APKBUILD`s,
    `desktop/macos/README.md` → `Renewer.swift`, `KeychainStore.swift`.
  - Utopia about 6 of 10: user documentation in `web/src/docs/ingest.md`
    took weakly related store files.

  Before root documents were left out, voucher's `CLAUDE.md` took
  `clamd.go` and `VPN.swift`, and utopia's `README.md` took `Members.tsx`
  and `checks.yml`.
- **Edited with the document:**
  - Voucher about 9 of 10: `server/README.md` → `leader.go` (its Raft
    quorum edit), `server/server.drawio.svg` → `api.go`, `configstore.go`,
    `gateway/gateway.drawio.svg` → `dns.go`.
  - Utopia 1 of 8: `web/DESIGN.md` → every page a restyle swept through.

  Requiring Jaccard ≥ 0.2 instead of 0.1 dropped all of voucher's diagram
  links and kept the `DESIGN.md` ones, so the low threshold stays and
  confidence carries the difference (DESIGN.md's links score 20).
- **No signal:** in falco, documents never arrive with code. Business has
  almost no code; its four links (`finance/model.py` with the three finance
  documents, a patch with its review) are right.

The prototype is a Python script over `git log`. It ran in under a second
on every repository but voucher (9 seconds). The built rule adds no walk:
it reads the commits the change-pair walk already caches.

## Consequences

- **Deterministic:** with the same history it gives the same links, as the
  ingest dedupe in `sync.go` requires. Creation links never change once the
  document exists. Edit links move only when a pair crosses a threshold or
  a confidence step, so `.codeboard/history` is rarely resent.
- **Shallow clones** see less history: a document created before the clone's
  depth has no creation links. The client counts commits as for change
  pairs, and edit links need 100.
- **Directory-sized links remain** where a document arrives with a whole
  component: infra's `docs/restore.md` with `terraform/env/corp`. These are
  defensible (the runbook restores that environment), but `graph_impact`
  will name the document for any change there.
- **Sweeps** like utopia's `DESIGN.md` give weak edit links. They stay out
  of `graph_impact` by the confidence floor of 30.
- **Server side:** a node kind, two edge kinds and the new impact sections.
  No migration: kinds are free-form.
- **Names in the text come first.** Bare names in prose now resolve
  (`ShortestPath`, `CodePathEdgesFrom`, `mixedpath.go`, a Rust port's
  "the Go `inspect` package's scan.go"; `extraction-coverage.md`, "Bare
  names in prose"). That added about 1,000 links per repository measured,
  so more of what history finds is "already named". MCP tool names
  (`graph_path`) still don't resolve.
- **Change pairs between a document and code** disappear once the
  document names that code: `co-change.md` leaves out pairs the graph
  already connects. On utopia, 11 such pairs went, among them `auth.rs`
  with `docs/design/access-and-audit.md`. Those were the only warnings
  that a change left a document behind. The `documented_in` section of
  `graph_impact` restores that warning for every document link, named or
  inferred, so it should count `references` from documents as well as
  `doc_link` nodes.

## Alternatives considered

- **Every file in the document's commits** (co / n(doc)): the first ranker
  above. Bundled commits make most of it noise.
- **Widening `changes_with`** for documents: its symmetric ratio is what
  makes change pairs mean "must change together". Documents describe code
  without that obligation, so they get their own kind and rules.
- **Commit messages:** extractor versions (`codeboard/65`) appear in both
  commit messages and Status lines. They identify the same commits as the
  creation rule, with the same bundling, so they add nothing here.
- **An LLM reading documents:** document bodies count as source
  (`extraction-coverage.md`), and history is enough for most of it.
