# Decision: documents linked to code by history

Status: accepted, 2026-11-29 (codeboard/90). Proposed 2026-11-28 with a
second, statistical edit rule; re-measured on six repositories and
simplified before it was built (see Measurements). Code:
`internal/extract/doclinks.go`, `internal/client/history.go`
(`Repo.Units`), `internal/codegraph/doclinks.go`. Query: `CodeDocLinks`.
Builds on [files that change together](co-change.md), which it shares the
history cache and a synthetic file with, and on
[extraction coverage](extraction-coverage.md). The prototype is
`research/scripts/doclinks.py`.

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

The client derives `documents` links from which files each change touched
and added, by two rules. It reads no diffs, no file contents other than
the documents' own text, and no commit messages.

### Units of history: one per merged change

A unit is one commit on the first-parent line of the synced commit, diffed
against its first parent (`Repo.Units`). A merge commit is then the whole
pull request it merged; a squash-merged or rebased history is unchanged,
since each commit is already one change.

Forgejo merges pull requests, and a release note is usually its own commit
inside one. Per commit, 50 of the 59 notes created in the window arrived
with no code; per merged change, 45 of them link to the pull request's
code (see Measurements).

Change pairs keep their own walk: every non-merge commit, newest first
(`Repo.History`, `co-change.md`). Both walks share the history cache,
whose entries are a commit's diff with its first parent either way. The
window is the newest `CoChangeWindow` (1,000) units.

### Created with the document

Some documents are written in the change that builds what they describe:
decision records, a spike's README, a pull request's release note.

- **Focused change:** the unit that added the document touches at most 50
  files and adds at most 12 target files. The document links to each target
  file the unit added.
- **Bundled change,** larger than that:
  - Each added target file goes to one document the unit adds or edits,
    the one whose text names it best. A file name counts 3. A stem counts 2
    (`groups` for `groups.go`, `code_layout` for `00025_code_layout.sql`).
    Otherwise the score is the share of the stem's words the text
    contains.
  - A file whose stem's words are all common in file names (`test`,
    `config`, `user`, `service`, `install` and the like, `docLinkStopWords`)
    scores 0 that way: `install_test.go` is not about a design record that
    says "install" and "test".
  - A file needs a score of at least 1 and a single best document, or it
    links to none.
  - Documents at the repository root take no bundled links. A root
    `README.md` or `CLAUDE.md` mentions everything, so it would win
    everything.
  - A bundled change can give a file to a document it only edits. That is
    how `hubscore.go` reaches `code-graph-communities.md`.
- **Confidence:** 80 for a focused change, 60 for a bundled one.

### Edited with the document

Some documents are written after the code and then kept up to date with it.
Voucher's package READMEs and draw.io diagrams were written in one docs-only
commit, then edited by the feature commits that changed their package.

- **Which documents:** those in a directory below the root.
- **Candidates:** target files under the document's directory.
- **Counted units:** those touching at most 50 files, other than the one
  that created the document.
- **Kept if** the document and the file changed together in at least 2
  counted units, and Jaccard ≥ 0.3: co / (n(doc) + n(file) − co), over
  counted units.
- **Confidence:** Jaccard in percent, rounded down to a step of 10, at
  most 90.

### Documents and targets

- **Documents** are files whose node has language `markdown`, `mdoc` or
  `drawio`. HTML pages are left out (an app's `index.html` is code, and on
  memos it took `theme.ts`), and so is SVG that is not a draw.io diagram
  (`favicon.svg` took `branding.ts`). Also left out:
  - documents in fixtures (`testdata/`, `fixtures/` and the like);
  - repository meta (issue and pull request templates);
  - convention files that change in most commits (`CHANGELOG.md`,
    `NEWS.md`, `CHANGES.md`, `HISTORY.md`, `RELEASE_NOTES.md`).
- **Targets** are corpus files, apart from:
  - documents (links between documents stay with the Markdown extractor);
  - images, data, archives, fonts and media (a PNG beside a diagram is its
    render, not code it describes);
  - files marked generated (`generated`: protoc and sqlc output is where
    nobody makes the change);
  - lock files (the `co-change.md` list);
  - repository meta: licences, ownership files, dotfiles (ignore and
    attribute files, `.envrc.example`), issue and pull request templates;
  - fixtures, and files inside a git repository kept as test data
    (forgejo's `tests/gitea-repositories-meta/user2/lfs.git/objects/`).

  A target no extractor read (forgejo's `.tmpl` templates, voucher's
  `APKBUILD`s, a systemd unit) gets a bare file node, as a change pair's
  does.
- **Already linked:** the server keeps an extracted link from the
  document's text over an inferred one for the same pair, as it keeps a
  `codeboard:mirrors` mark over a history pair.

### Where they live

As change pairs do, and for the same reason: history moves with every
commit, so storing these edges under their own files would resend those
files on every commit.

- **Storage:** each link is a `doc_link` node in `.codeboard/history`, keyed
  `doclink:<document>|<file>`, with `attrs.rule` (`created` or `edited`),
  `attrs.document`, `attrs.file` and `attrs.confidence`. It has a
  `documents` edge to the file's node and a `documented_in` edge to the
  document's file node. A link found by both rules is the creation link.
- **Provenance:** `inferred`.
- **Not dependencies:** neither kind is in `DependencyKinds`. Degree,
  communities, hub scores, surprising connections, graph diffs and the
  change log leave them out, as they do `changes_with`. `doc_link` is a
  synthetic node kind: hubs and the report leave it out.
- **History cache:** the creation rule needs to know which files a change
  added. Each cached change gains an `added` flag, and merges get entries
  (their diff with the first parent). The cache file gains a version; one
  written before has none and is rebuilt once.

### Reading them

- **`graph_affected`** lists `documents`: on a file's node, the documents
  that describe that file; on a document's node, the files it describes.
  Each has its rule (`created`, `edited`, or `named` for a document whose
  text references the file), provenance and confidence.
- **`graph_impact`** lists `documents`: for each changed file, the
  documents describing it that the change leaves alone. "You changed
  `mixedpath.go`; `code-graph-paths.md` describes it". It counts history
  links and documents whose text references a node of the file (`named`),
  since `co-change.md` drops the change pairs that used to give that
  warning once the document names the code.
- **`graph_neighbors`** on a document shows the `doc_link` nodes.

## Measurements

`research/scripts/doclinks.py` implements the rules over `git log`
(`--first-parent --simple-edit --stopwords` is the rule as built). It reads
the newest 1,000 units with renames followed and the documents' text at
HEAD, as the client does. It is deterministic.

**First, which ranking fits** (from the proposal). For codeboard's 46
documents with history, the files each one names were the answer key,
which the rankers never saw:

| Ranker (commits ≤ 50 files) | P@1 | R@5 | MRR |
|---|---|---|---|
| co / n(doc), every file in the doc's commits | 0.11 | 0.35 | 0.31 |
| weighted by 1 / commit size | 0.17 | 0.34 | 0.35 |
| Jaccard | 0.30 | 0.40 | 0.45 |
| added with the doc, then size-weighted | 0.39 | 0.55 | 0.53 |

Voucher reversed the order: the creation commit scored worst there (P@1
0.12) and Jaccard best (P@1 0.38). That is why there are two rules.

**The proposal's rules, per commit,** re-run on 2026-11-29. "New" links
are ones the document's text does not name:

| Repository | Units | Docs | Docs linked | Created (new) | Bundled (new) | Edited (new) |
|---|---|---|---|---|---|---|
| codeboard | 261 | 132 | 56 | 135 (79) | 121 (52) | 1 (0) |
| voucher | 243 | 37 | 16 | 0 | 26 (15) | 92 (48) |
| forgejo | 1,000 | 112 | 9 | 14 (14) | 2 (2) | 0 |
| memos | 1,000 | 32 | 21 | 25 (19) | 109 (94) | 30 (13) |
| owncast | 1,000 | 34 | 2 | 1 (1) | 0 | 5 (2) |
| falco | 1,000 | 20 | 0 | 0 | 0 | 0 |

**Precision, judged by hand** on random samples of 12 new links per rule
per repository:

- **Created:** nearly all right everywhere: codeboard about 11 of 12
  (`client-daemon.md` → `peercred_linux.go`, `hook-guard-daemon.md` →
  `hook_test.go`), forgejo 12 of 12 (each `release-notes/<PR>.md` → that
  pull request's templates and tests), memos 12 of 12
  (`api-abuse-controls.md` → `ratelimit.go`, `clientip.go`).
- **Bundled:** codeboard 12 of 12 (`web-ui.md` → `router.ts`), voucher 12
  of 12 (`desktop/README.md` → its crates), memos about 8 of 12. Stem
  matches were right in every repository. Word-share matches were about 7
  of 8 on codeboard and 8 of 8 on voucher, but 5 of 8 on memos, where
  common words did it: `unique-email.md` → `scripts/install_test.go`,
  `declarative-configuration.md` → `core/user/user_test.go`. Scoring 0 for
  a stem made only of common words drops 1 link on codeboard, 2 on voucher
  and 5 on memos, mostly those, and adds none.
- **Edited, as proposed** (lift ≥ 3, Jaccard ≥ 0.1, best 10, 100 commits):
  links only on voucher and memos. Voucher's 11 new links at confidence
  30 or more were about 10 right (`server/README.md` → `leader.go`,
  `packaging/README.md` → `voucher-charon.initd`); its 37 below 30 about
  half (`admin/CLAUDE.md` → `SettingsView.vue`). The proposal kept those
  weak links out of `graph_impact` by a confidence floor of 30.
- **Edited, as built** (co ≥ 2, Jaccard ≥ 0.3): 23 links on voucher, all
  that looked right (`server/CLAUDE.md` → `api.go`, `gateway/CLAUDE.md` →
  `dns.go`, `packaging/README.md` → `APKBUILD`); 14 on memos, about 7 of
  9 new ones right (`store/migration/README.md` → each new migration;
  wrong: `docs/design/api-abuse-controls.md` → a sibling project's
  `docs/design/memo-export/*.schema.json`); 1 on codeboard and owncast's
  4, right. It needs no commit floor,
  lift, limit or floor in `graph_impact`: everything it keeps clears 30.
- **No signal:** falco's proposals and owncast's documents arrive in
  docs-only changes, and owncast's history is a third bot commits. Zero
  links is the right answer there.

**Per merged change:** codeboard, voucher, memos and owncast squash or
rebase, so their units are their commits and nothing changed. Forgejo went
from 9 documents and 16 links to 24 and 58 (45 created, 12 bundled, 1
edited), as precise as before; its bundled links are
`release-notes/4212.md` → the quota feature's models, routers and
services.

**The rule as built**, per merged change:

| Repository | Docs linked | Links | Created | Bundled | Edited |
|---|---|---|---|---|---|
| codeboard | 56 | 256 | 135 | 120 | 1 |
| voucher | 13 | 47 | 0 | 24 | 23 |
| forgejo | 23 | 57 | 45 | 12 | 0 |
| memos | 20 | 143 | 25 | 104 | 14 |
| owncast | 2 | 5 | 1 | 0 | 4 |
| falco | 0 | 0 | 0 | 0 | 0 |

The prototype ran in under 2 seconds on each.

**The extractor** (`codeboard graph extract`) against the prototype, on
codeboard, voucher, forgejo and memos: every link the extractor makes,
the prototype makes. The prototype's extra ones are what the target rules
leave out on purpose: generated files (codeboard's
`internal/postgres/db/*.sql.go`, memos' `proto/gen/api/*.pb.go`), a
`.wasm` build output, dotfiles and forgejo's git object fixtures. On
forgejo, generated files no longer counted toward the 12 added files make
`release-notes/3334.md`'s change focused rather than bundled.

| Repository | Docs linked | Links | Created (80) | Created (60) | Edited |
|---|---|---|---|---|---|
| codeboard | 56 | 250 | 132 | 117 | 1 |
| voucher | 13 | 47 | 0 | 24 | 23 |
| forgejo | 21 | 53 | 43 | 10 | 0 |
| memos | 20 | 140 | 25 | 101 | 14 |
| owncast | 2 | 5 | 1 | 0 | 4 |
| falco | 0 | 0 | 0 | 0 | 0 |

## Consequences

- **Deterministic:** with the same history it gives the same links, as the
  ingest dedupe in `sync.go` requires. Creation links never change once the
  document exists. Edit links move only when a pair crosses the threshold
  or a confidence step, so `.codeboard/history` is rarely resent.
- **Shallow clones** see less history: a document created before the clone's
  depth has no creation links, and the walk stops where parents are
  missing.
- **Directory-sized links remain** where a document arrives with a whole
  component: infra's `docs/restore.md` with `terraform/env/corp`, memos'
  `multi-spaces.md` with 38 files of that feature. These are defensible,
  but `graph_impact` will name the document for any change there.
- **Merge diffs cost one tree diff each** on the first sync, then come from
  the cache.
- **Server side:** a node kind, two edge kinds and the `documents`
  sections. No migration: kinds are free-form.
- **Names in the text come first.** Bare names in prose resolve
  (`extraction-coverage.md`, "Bare names in prose"), so much of what
  history finds is "already named"; the server prefers the extracted link.
  MCP tool names (`graph_path`) still don't resolve.

## Alternatives considered

- **The proposal's edit rule** (lift ≥ 3 and Jaccard ≥ 0.1, the best 10
  per document, 100 counted commits, confidence floor of 30 in
  `graph_impact`): four thresholds and a floor for links on one
  repository in six, most of them weak. One Jaccard threshold keeps the
  good ones.
- **Per non-merge commit only,** as change pairs walk: misses every
  document written in its own commit inside a merged pull request.
- **Every file in the document's commits** (co / n(doc)): the first ranker
  above. Bundled commits make most of it noise.
- **Widening `changes_with`** for documents: its symmetric ratio is what
  makes change pairs mean "must change together". Documents describe code
  without that obligation, so they get their own kind and rules.
- **Commit messages:** extractor versions (`codeboard/65`) appear in both
  commit messages and Status lines here. They identify the same commits as
  the creation rule, with the same bundling, so they add nothing on this
  repository. Not measured on repositories without that convention.
- **An LLM reading documents:** document bodies count as source
  (`extraction-coverage.md`), and history is enough for most of it.
