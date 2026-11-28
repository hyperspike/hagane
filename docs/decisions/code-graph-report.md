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
- **Computed when read.**
  - Hubs and communities come from the worker's columns.
  - Surprises need two aggregate queries over the graph's edges, plus one
    to fetch the candidate edges.
  - No migration was needed.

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

## Measured

On this repository: 207 files, 6,176 nodes, 30,363 edges. Ingest took
2.5 s, the worker 1.5 s and the report 0.3 s.

The top surprises were real links between subsystems, for example:

- `internal/server::New` calls `internal/codegraph::NewService` (wiring);
- the MCP handler references `internal/auth::ErrInsufficientScope`;
- code graph validation references `internal/secrets::Finding.Field`.

## Consequences

- **Cost grows with edges.** The pair query scans the whole graph's edges
  on every report. If reports on graphs of a million edges get slow,
  store pair counts in the worker.
- **Surprises depend on communities,** so they inherit their limits. On a
  single-cluster repository, the "communities" are files, and surprises
  are links between files.
