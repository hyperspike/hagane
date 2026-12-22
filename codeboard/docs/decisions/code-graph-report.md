# Decision: a graph report with surprising connections

Status: accepted, 2026-11-26. Code: `internal/codegraph/report.go`. MCP
tool: `graph_report`.

graphify writes `GRAPH_REPORT.md`: god nodes, communities, surprising
connections and suggested questions. Codeboard serves the same as one
read-only tool, so an agent new to a repository can orient itself in one
call before it reads files.

## Decisions

- **One tool, two formats.**
  - `graph_report` returns JSON by default.
  - `format: "markdown"` returns one Markdown document, ready to save as
    `GRAPH_REPORT.md`. Source text in it (keys, labels) is escaped, so it
    cannot close a code span or a table cell.
- **Contents:**
  - **Stats:** files, nodes by kind, edges by kind and provenance.
  - **Hubs:** the ten most-connected declarations.
    - Fields, enum members, test code and generated code (`attrs.generated`,
      such as a sqlc `Queries` struct) are left out. They are plumbing,
      not where a newcomer should start.
    - Extractors mark only a test or generated file's node; ingest copies
      the mark to every declaration in the file (not packages, modules or
      namespaces, which span files). Before that, only nodes marked by
      their extractor were left out, so generated Go and protobuf stubs
      still filled the ranks.
    - `graph_hubs` leaves test and generated code out the same way unless
      `include_plumbing` is set. Fields stay in it.
  - **Communities:** the ten largest, with labels. A label names the
    directory most of the community's ten most-connected members are in,
    not the directory with the most nodes. Generated code such as sqlc
    rows would otherwise name communities whose real centre is elsewhere.
  - **Surprising connections:** see below.
  - **Import cycles:** the count and the three largest, as loops
    (`code-graph-cycles-and-diff.md`).
  - **Questions,** each with the tool call that answers it:
    - what depends on the top hubs (`graph_affected`);
    - what is in the largest communities (`graph_community`);
    - why each top surprise exists (`graph_node`).
- **Surprising connections are bridges between communities that are
  otherwise apart.**
  - A community pair is a candidate when:
    - it has at most 3 edges between its communities;
    - that is at most half what a configuration-model graph with the same
      node degrees expects (`K_a · K_b / Σ K`, with `K` a community's
      summed degree).
  - The 40 pairs furthest below expectation are kept.
  - Each candidate edge scores
    `ln(1 + expected / edges) · confidence / 100 · (1 + tree distance)`.
    - Tree distance is the share of directory levels the two files do not
      share: 0 for the same directory, 1 for different top-level
      directories.
    - So a sure edge between distant directories that are barely linked
      ranks first. An `ambiguous` guess between neighbours ranks last.
  - One edge per community pair is shown, top ten overall.
  - **Excluded:**
    - test code, which reaches across the code base by design, and generated
      code;
    - `contains` and `method` edges, which say where a declaration is;
    - `imports`. Import edges join file and package nodes, which sit in
      whichever community their neighbours pull them into, and repeat what
      the importing declarations' own edges already say. With them, most
      surprises were `x.go imports pkg`.
- **Computed from the worker's analytics.**
  - Hubs and communities come from the worker's columns.
  - Surprises need two aggregate queries over the graph's edges, plus one
    to fetch the candidate edges.
  - At first it was computed on every read, with no migration. Since
    2026-11-29 the worker stores it (see "Stored reports and caching").

## Writing GRAPH_REPORT.md into the repository

Added 2026-11-28. Code: `internal/client/report.go`,
`cmd/codeboard/client_report.go`; RPC `GraphService/Report`.

graphify writes `GRAPH_REPORT.md` after every run. Codeboard's report
lives on the server, so the client fetches it and writes it.

- **One small RPC.** `codeboard.v1.GraphService/Report` takes scope, repo
  and ref and returns the Markdown, the graph's head commit, its extractor
  and `analytics_pending`. The client already holds a Connect client and
  credential for the graph service; going through MCP would need a second
  session, and the portal API is for browsers. Access is the same as
  `graph_report`: reader on the scope, `NOT_FOUND` for anyone else.
- **`codeboard client report`** writes the checked-out branch's report:
  to the repository's report path, else `GRAPH_REPORT.md` at the root;
  `-o FILE` elsewhere, `-` to stdout. It waits up to `--wait` (1 minute)
  while analytics are pending, and says on stderr when the server's graph
  is not at the checked-out commit.
- **Automatic writing is opt-in per repository:** `report = on`
  (`GRAPH_REPORT.md`) or `report = PATH` in `.codeboard/config`, which
  already holds `source = off`. Off by default: a client never writes
  into a working tree that did not ask. `CODEBOARD_CLIENT_REPORT=off`
  vetoes it for one developer, whatever the repository says, like
  `CODEBOARD_CLIENT_SOURCE`.
  - Every path that syncs (`client sync`, the watcher in `client run` and
    the daemon, the `codeboard_sync` tool) goes through `Syncer.SyncWith`,
    so the write hangs off its end: after `ingested` or `up_to_date`,
    when the server's graph is at the commit just synced. A sync that was
    `skipped` (detached HEAD, a teammate's newer graph) writes nothing.
  - It runs in the background so the watcher is not held up; a newer sync
    cancels an older one's write. `client sync` waits up to 30 s for it
    before exiting.
- **Pending analytics.** Right after an ingest, hubs and communities wait
  for the graph worker. The client writes the report at once (its first
  line then says analytics are still being computed), then asks again,
  every 2 s doubling to 15 s, for up to 2 minutes, and rewrites it once
  `analytics_pending` clears. Without a worker the file keeps the note.
  A report whose head commit is not the one synced is not written: the
  graph moved on, and that sync writes its own.
- **The write is careful,** because the path comes from a file in the
  repository and the content from its (untrusted) source:
  - The configured path must be relative, stay inside the repository,
    end in `.md` and not be under `.git`, so a repository cannot aim it
    at a hook, a config file or anything outside its tree.
  - Everything goes through `os.Root` opened at the repository root, so
    no `..` or symlinked directory leads out.
  - A symlink, directory or other non-regular file at the target is
    refused, never followed or replaced.
  - An existing file that does not start with `# Graph report: ` is not
    overwritten (`--force` on the command line), so a mistyped path cannot
    clobber `README.md`.
  - The report goes to a temporary file in the same directory, is synced
    and renamed over the target, so readers never see half of it.
    Unchanged content is not rewritten, so the file's mtime and inode stay
    put and editors and file watchers see nothing.
  - The content is written as text, never run or interpreted.
- **Committing it is the team's choice.** The report names the commit it
  describes, so a committed `GRAPH_REPORT.md` is always one commit
  behind; most repositories will list it in `.gitignore`. Untracked or
  ignored, it never reaches the graph, which is extracted from commits.

## Stored reports and caching

Added 2026-11-29. Code: `internal/codegraph/report_store.go`,
`internal/portal/api_graph.go`; migration `00039_code_graph_reports.sql`.

A report was rebuilt on every request. Each build ran graph stats, a hub
query fetching ten times the rows it keeps, community summaries,
surprises (community strengths, pairs, the edges between candidate pairs
and a second round of summaries) and every package file and import edge
for the cycle search. The portal's report page rebuilt it on each visit,
and the Markdown download, `graph_report` and `GraphService/Report` each
built it again. Yet a report changes only when the graph does, and the
graph changes only through an ingest or the graph worker.

Two caches were considered:

1. **Store the report when the worker finishes a graph** (chosen). A
   pass stores the report of every graph whose analytics are current and
   whose stored report is missing or stale, in table `code_graph_reports`,
   one row per graph. Every reader (portal, MCP, RPC) goes through
   `Service.GraphReport` and reads that row. The cost is paid once per
   index run, not once per viewer, it survives restarts, and all replicas
   share it.
2. **An in-process memo** keyed by graph, state version, pending flag and
   build. It needs no migration and is about 50 lines, but each replica
   pays the cost again after every restart and holds its own copy. Each
   memo also needs its own invalidation for the changes that do not bump
   the state version (below), which would repeat what the table's
   staleness check does once. Rejected.

How the stored report stays correct:

- **When a row is served.** `code_graph_reports` records what it was
  built from: `state_version`, `similarity_at` and `format`. A row is
  served only while the graph still has the same `state_version` and
  `similarity_at`, and `format` equals `codegraph.reportFormat`. Otherwise
  the report is built per request, as before, until the worker stores a
  new one. A served report is therefore one built from the graph's current
  state, with one exception, below: analytics due again without a new
  ingest.
- **What changes a graph, and what that does to its stored report:**
  - **An ingest** bumps `state_version` and sets `analytics_due`.
  - **Similarity edges** are written later, once the graph's embeddings
    settle, without a new state version. They are the reason
    `similarity_at` is part of the check: only the edge counts change, but
    those are in the report.
  - **Resolved dependency uses** (`cb_reference_resolve_map`) set
    `analytics_due` without a new state version, when they can change the
    graph's through edges (migration 00046). The refresh then replaces
    through edges, degrees and communities, so a refresh deletes the stored
    reports of the graphs it refreshed, in its own transaction. Until it
    runs, the stored report is still served, with `refreshing: true` and
    an ETag of its own, and the portal says the hubs and communities are
    being refreshed. (Changed 2026-11-29: before, analytics due also
    stopped it being served. Once the reference worker ran, it resolved
    uses every pass while catching up, and repositories' reports were
    built on every request for hours.) A report built per request would
    show the same analytics, since only the refresh replaces them.
  - **A report format change** (anything that would make a fresh report
    differ from a stored one) bumps `reportFormat`. Readers ignore the old
    rows, and the worker rebuilds them over its next passes. The constant
    is bumped by hand.
  - **A drop** deletes the stored report with the graph's layout
    (`cb_drop_code_graph_report`, same conditions as the layout's). The
    report names the graph's declarations and files, so it must not
    outlive them.
- **Building it.** The worker builds each report in a repeatable-read
  transaction, reading the graph's state and its nodes and edges from one
  snapshot. It takes no lock, so an ingest is never held up. An ingest
  committed meanwhile leaves the new row stale, and the next pass after
  that ingest's analytics rebuilds it. At most 10 reports are built per
  pass: repositories' graphs before the reference tier's, then newest first. A graph whose report fails is logged and
  skipped for `RetryMax` (15 minutes).
- **Access is unchanged.** The row is read in the caller's transaction,
  after the graph itself resolved under RLS. It is readable with the graph
  (scope access, or the reference tier) and written only by the graph
  role, which cannot file it under another scope. The content does not
  depend on the reader: a graph's nodes and edges all share the graph's
  scope, so anyone who can read the graph sees the same report.

Browser caching rides on the stored report:

- **ETag and revalidation.** A stored report has a tag (graph, format,
  state version and build time). `GET /graph/report` and
  `/graph/report/markdown` send it as a weak ETag, with a suffix per
  representation, and `Cache-Control: private, no-cache`. The browser
  keeps the body and revalidates on every use with `If-None-Match`. While
  the report is unchanged the server answers 304 with no body after one
  indexed row read. The report page needs no code for this: `fetch` does
  it.
- **Why not `max-age`.** Any expiry would keep showing a report after the
  graph changed. Revalidation costs one round trip and is never stale.
- **Why `private`.** Reports are authenticated. A shared cache must not
  keep them.
- **The 304 comes after the access check,** so it tells a caller nothing
  a 200 would not. An `If-None-Match` from someone who cannot read the
  graph (even `*`) gets the same 404 as without it.
- **A report built per request** (analytics pending, not stored yet, or
  stale) has no ETag and keeps the portal's default `no-store`. Nothing
  ties its contents to a version: similarity edges and resolved uses
  change them without a new state version.

## Measured

On this repository: 207 files, 6,176 nodes, 30,363 edges. Ingest took
2.5 s, the worker 1.5 s and the report 0.3 s.

The top surprises were real links between subsystems, for example:

- `internal/server::New` calls `internal/codegraph::NewService` (wiring);
- the MCP handler references `internal/auth::ErrInsufficientScope`;
- code graph validation references `internal/secrets::Finding.Field`.

## Consequences

- **Cost grows with edges.** The pair query scans the whole graph's
  edges on every build. Since reports are stored, that is once per index
  run in the worker, plus a build per request only while a graph's
  report is pending or stale.
- **`reportFormat` is bumped by hand.** A change to the report that
  forgets it leaves stored reports in the old shape until each graph's
  next ingest. `TestCodeGraphReportStored` checks that a stored report
  equals a fresh one for the fixture, not for every change.
- **Surprises depend on communities,** so they inherit their limits. On a
  single-cluster repository, the "communities" are files, and surprises
  are links between files.
