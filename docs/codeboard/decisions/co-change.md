# Decision: files that change together

Status: accepted, 2026-11-27 (codeboard/65; walk, ratio and document links
revised in codeboard/66 after measuring utopia). Builds on [the client](client.md),
[extraction coverage](extraction-coverage.md) ("Generated files") and
[PR impact](pr-impact.md). Requires go-git ([git library](git-library.md)).

## Context

Some files must change together, but nothing in either file says so.
Voucher's examples:

- **Ports:** `inspect/scan.go` and `desktop/crates/voucher-inspect/src/scan.rs`,
  with the filetype and ICAP parts.
- **Copies:** `apps/apps.txt` and the copy in `voucher-inspect`.
- **Pinned values:** the renewal message, pinned in Go, Rust and Swift.

A change to one side that misses the other is a bug the graph could have
warned about. `generated_from` (codeboard/63) covers generated code, where
the header or a `go:generate` directive names the source. Ports and copies
have no such marker, but their history shows the link: they keep changing
in the same commits.

## Decision

The client derives `changes_with` links from the history of the ref it
syncs. They also come from explicit marks in files. `graph_affected` and
`graph_impact` list a changed file's partners that the change does not
touch.

### From history

- **Window:**
  - The newest 1,000 of the extracted commit's ancestors (itself
    included), by committer time and then hash. History up to a commit
    is fixed, so extraction stays deterministic.
  - Each commit is compared with its parent.
  - Merge commits are skipped: what they bring in is counted in the
    commits they merge. Utopia merges its `dev` branch into `main` in
    27 release merges, each over 50 files. Its `main` first-parent chain
    has 158 commits, so a first-parent walk counted 140 of its 1,052
    commits and never saw the rest.
- **Skipped commits:**
  - Commits touching more than 50 files: bulk renames, formatting,
    vendoring and dependency bumps would otherwise pair everything.
- **Files counted:**
  - Files with a node in the extraction, and other regular corpus files
    outside skipped directories (`apps.txt`, `falco.service`). A paired
    file no extractor produced gets a bare file node, as a link to it
    would.
  - Lock files (`go.sum`, `package-lock.json`, `Cargo.lock` and the like)
    never pair: they change with every dependency bump, beside the
    manifest that says why.
- **Pair rule:** files A and B pair when all of these hold:
  - They changed together in at least 4 commits.
  - Those shared commits are at least half of the commits of the file
    that changed more often: co(A,B) / max(n(A), n(B)) ≥ 0.5. Each file
    then usually changes when the other does. A port, a copy or a
    translation changes with its original both ways. A design record or
    a test written beside busy code changes only with it, but the code
    mostly changes without it.
  - Their lift is at least 3: co(A,B) · N / (n(A) · n(B)) ≥ 3, with N
    the commits counted. This drops files that change in most commits
    (`CHANGELOG.md`, a README updated by convention), which the ratio
    alone pairs with almost everything.
- **Pairs left out:**
  - Files that the graph already connects: one reaches the other within
    3 file-to-file hops along dependency edges (`DependencyKinds`:
    calls, imports, references, tests, `generated_from` and the rest).
    A direct import alone is not enough: code that depends on other
    code at second or third hand also changes with it.
  - A link from one document (Markdown, HTML) to another does not
    connect them for this rule. `README.md` links to `README.zh-CN.md`,
    and the translation still has to change with it. A document's link
    to code does count: the document describes that code.
  - Two files in one directory, unless each is the other's only partner
    there. A copy beside its original (`Dockerfile` and
    `Dockerfile.rootless`) pairs. Siblings with several partners are
    files a change swept through together, like a set of e2e tests.
- **Hubs:** a file with more than 10 partners after these filters gets
  none. Dropping a hub's pairs, rather than keeping its top 10, keeps
  out documents that mention everything.
- **Confidence:** the ratio above (over the more often changed file), in
  percent, at most 90, rounded down to a step of 10. Provenance is
  `inferred`.
- **Too little history:** with fewer than 100 commits counted, there are
  no pairs, and the client logs why.
- **Renames:** go-git's rename detection is followed, so a pair survives
  one side moving. Older commits name a file by the name it has at the
  extracted commit.

### Explicit marks

A comment `codeboard:mirrors <path>` in either file states the pair. For
example, `// codeboard:mirrors desktop/crates/voucher-inspect/src/scan.rs`
in `scan.go`. The path resolves as comment paths do (`comments.go`). The
link is an `extracted` `changes_with` edge from the marking file's node to
the named file's, under the marking file. It ignores the thresholds and the
window, so marks don't churn. When a mark and history name the same pair,
the impact tools report the mark.

### Where the links live

An edge belongs to its source's file, and incremental ingest resends only
files whose hash changed. History shifts a little with every commit, so
edges stored in each file would resend many unchanged files every time.
Instead:

- **Storage:**
  - History pairs are nodes in one synthetic file, `.codeboard/history`,
    like `.codeboard/env`.
  - Each pair is one `change_pair` node, keyed `cochange:<a>|<b>` with the
    paths sorted, with `attrs.files` and `attrs.confidence`. The exact
    commit count is not stored: it moves with every commit.
  - Each pair node has two edges, `changes_with` to each file node.
- **Resending:** only that one file is resent when the pairs move. Its
  content changes only when a pair appears, disappears or crosses a
  confidence step.
- **Not a dependency kind:**
  - `changes_with` stays out of `DependencyKinds`: a partner is not a
    dependent, and impact traversal does not walk through it.
  - Degree, communities, surprising connections, graph diffs and the
    change log leave it out, as they do similarity edges. `change_pair`
    nodes are never hubs, and their changes don't count as changed code
    in `graph_impact`.

### Reading them

- **`graph_affected`** lists the partners of the node's file in
  `changes_with`.
- **`graph_impact`** lists, for each changed file, the partners the
  change does not include, and says how many in its summary. That
  answers "did you forget the Rust side?".
- Each entry has the file, its partner, the provenance (`extracted` for a
  mark, `inferred` for history) and the confidence. `graph_neighbors` on
  a file shows the pair nodes and marks themselves.

## Measurements

Before building, a script prototyped the rule against three repositories'
history; the built extractor was then run on the same repositories with
`codeboard graph extract`. Voucher has no local checkout here, so its ports
are still unmeasured (see Consequences).

**The rule as first proposed** (4 commits, ratio 0.5, direct imports and
same-directory pairs left out, top 10 partners per file):

| Repository | Commits | Pairs | Useful (judged by hand) |
|---|---|---|---|
| codeboard | 183 | 60 | about 12 in a sample of 30 |
| forgejo | 1,000 | 21 | about 15 |
| falco | 1,000 | 5 | 3; the other 2 are header chains |

On codeboard, `CHANGELOG.md`, `README.md` and the decision records filled
all 10 partner slots each: every commit touches the changelog, so the ratio
gives any file a perfect score with it. Most of the rest was code that
depends on other code at second or third hand.

**The rule as built** (lift, 3-hop reach, hubs dropped, copies kept in one
directory, lock files left out, bare files paired):

| Repository | Pairs | Examples found |
|---|---|---|
| codeboard | 13 | the tree-sitter `build.sh`, `languages.go` and wasm `LICENSES.txt`; `Makefile` with `README.md`; `go.mod` with `languages.go` |
| forgejo | 13 | `Dockerfile` with `Dockerfile.rootless`; `assets/go-licenses.json` with `go.mod`; route handlers with their HTTP integration tests |
| falco | 8 | `scripts/debian/falco.service` with `scripts/rpm/falco.service`; `prerm.in` with `preuninstall.in`; the two libs CMake files |

About three in four of these pairs are obligations a reviewer would want
flagged. The rest are weak but harmless, for example `README.md` with
`codegraph.sql`. The lift filter alone removed 123 candidate pairs on
codeboard and none on forgejo or falco. Leaving out lock files removed
pairs that duplicated the manifest's (`go.sum` with whatever `go.mod`
paired with). Same-directory pairs were at first left out entirely, which
lost `Dockerfile.rootless`. With no same-directory rule at all, falco's
`app_actions` and forgejo's e2e tests formed cliques.

**Utopia** (Rust server, TypeScript web app, bilingual docs) showed
three problems with that rule, fixed in codeboard/66:

- **Merged branches went unseen.** `main`'s first-parent chain is
  mostly release merges of `dev`, each over 50 files, so only 140 of
  1,052 commits counted. The walk now covers every ancestor and skips
  merges.
- **Translations were filtered out.** The project's most obvious
  obligations are `README.md` with `README.zh-CN.md` (17 of 18 commits
  together) and `CONTRIBUTING.md` with its translation. They were left
  out as "already connected", because each English file links to its
  translation. Links between documents no longer count.
- **Lopsided pairs.** With every ancestor counted, a feature's design
  record, tests and UI pages paired with the code they were built
  beside: 91 pairs, most of them not obligations. A design record edited
  5 times, always with `chat.rs`, scored 1.0 against the less changed
  file. Dividing by the more changed file brought utopia to 20 pairs.

Pairs with the walk, document rule and symmetric ratio of codeboard/66:

| Repository | Pairs | Examples found |
|---|---|---|
| utopia | 20 | `README.md` with `README.zh-CN.md`; `CONTRIBUTING.md` with its translation; `.env.example` with `config.rs`; `auth.rs` with `docs/design/access-and-audit.md` |
| codeboard | 6 | `cmd/codeboard/client.go` with `docs/clients/codeboard-client.md`; the tree-sitter `build.sh`, `treesitter.go` and wasm `LICENSES.txt` |
| forgejo | 5 | `Dockerfile` with `Dockerfile.rootless`; two locale files; the arch package with its integration test |
| falco | 5 | the Debian and RPM `falco.service`; the install and remove scripts |

On falco, forgejo and codeboard nearly every remaining pair is an
obligation. On utopia about a third are, and the rest are design records
and tests that track one module closely, which is still worth a look.
The symmetric ratio loses pairs where one side changes far more often:
`go-licenses.json` with `go.mod`, falco's two CMake files, `languages.go`
with the grammar licences. A `codeboard:mirrors` mark covers any of
those that matter.

**Cost:** the first sync's history walk took about 2.5 seconds on
codeboard and 18 on forgejo (1,000 commits with rename detection), the
whole extraction included. Walking every ancestor costs more, since
merged branches' commits are smaller and more numerous: 7 seconds on
codeboard, 15 on utopia, 54 on forgejo. After that the client caches each commit's
changed paths beside its sync state (`<state>.history.json`), so a new
commit costs one tree diff.

## Consequences

- **Shallow clones** see less history, so two clients can build different
  pairs for the same commit. The server keeps whichever ingest arrives
  first: the "already ingested by another client" rule in `sync.go`
  assumes deterministic extraction. A client with fewer than 100 commits
  counted emits no pairs and logs why, rather than emitting weak ones.
- **Voucher is unmeasured.** The `scan.go` and `scan.rs` port is the case
  this was built for. Once a voucher checkout syncs with codeboard/66, check
  `graph_impact` on `inspect/scan.go`. If the port doesn't pair, add a
  `codeboard:mirrors` mark and revisit the thresholds.
- **Server side:** a new node kind and edge kind, and the `changes_with`
  section in impact results. No migration: kinds are free-form.

## Alternatives considered

- **Edges in each file:** this churns incremental ingest, as described in
  "Where the links live".
- **Computing on the server:** the server has no code history (it mirrors
  memories, not repositories) and must never run git.
- **Explicit marks only:** this is certain but relies on someone
  remembering to add them, which is the failure this is meant to catch.
  Marks stay as the override.
- **Content similarity** (embedding a Go file against a Rust file): we
  already have `semantically_similar_to` for symbols. It finds look-alikes,
  not obligations, and misses `apps.txt`-style copies of data.
- **Keeping a hub's 10 strongest partners:** most of them were noise on
  codeboard; dropping the hub's pairs loses little.

## Change sets

Added 2026-11-27 (`code-graph-groups.md`): three to twelve files every two
of which pair, and that changed all together in at least 4 counted
commits, are also one `change_set` node in `.codeboard/history`, with a
`member` edge to each file. `graph_impact` lists the set's files a change
leaves alone.
