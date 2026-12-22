# Decision: decision records become memory proposals

Status: accepted, 2026-11-28. Built: migration `00038_doc_imports.sql`,
`internal/memory/docimport.go`, `internal/client/decisions.go` and
`decisionrecord.go`, RPCs `GraphService/DocumentLinks` and
`ImportDocuments`. "As built" below records where the build departs from
this text. Builds on the client (`client.md`), trust rules
(`trust-rules.md`), source on the server (`source-on-server.md`) and
`doc_section` (`doc-section.md`).

## Context

Teams already write their decisions down as Markdown records in the
repository: `docs/decisions/` here (49 files), `docs/adr/` elsewhere. The
graph extracts them as `file` and `section` nodes, so `graph_find` and
`doc_section` can reach them. Memory search can't: an agent that runs
`memory_search` before revisiting a decision, as `AGENTS.md` asks, finds
nothing, because nobody copied the record into a memory. Copying by hand
means the two drift apart.

The memory model already has a slot for this. `decision` is a memory kind
(`internal/memory/types.go`). A memory created with a `source_uri` starts
`cited`, which is still a proposal (`trustFor`, `service.go`). Only a human
maintainer in a portal session can raise it to `approved`
(`trust-rules.md`). An imported record therefore needs no new trust level.
It arrives as a proposal and waits for review like anything else.

Four facts constrain the design:

- **Content is capped** at 20,000 characters (`MaxContentLen`), the title at
  200 and the rationale at 10,000. Some records here run past 250 lines.
- **`source_uri` must be absolute `http` or `https` with a host**
  (`ValidateSourceURI`). A repository path such as
  `docs/decisions/rls.md` is refused.
- **No memory field identifies where a memory came from.** `Memory` has no
  external key. Matching on title or `source_uri` would break on a rename,
  a retitle or a commit-pinned URL.
- **Document text counts as source** (`extraction-coverage.md`,
  `doc-section.md`). In `off` and `index` scopes the server must not hold a
  readable copy of it (`source-on-server.md`). A memory's content is a
  readable copy.

## Decision

### Who creates them

**The client, during sync.** After a successful ingest
(`Syncer.SyncWith`, action `ingested`), the client reads the matching
records from the commit's tree, not the working tree, so a memory always
matches a commit the graph holds. It then creates, updates or retires
memories through the ordinary memory API as the syncing principal. The
server learns nothing it wouldn't learn if a person typed the same memory.

Only syncs of the repository's default branch import. Branch records are
work in progress, and importing them would create one proposal per branch.

### Mapping

| Memory field | From the record |
| --- | --- |
| `kind` | `decision` |
| `title` | the first `# ` heading, with a leading `Decision:` dropped, cut to 200 characters |
| `content` | the `Status:` paragraph, then the section headed `Decision` or `Decisions` (subsections included, as `doc_section` cuts it), then one line naming the file and commit. When there is no such section, the paragraphs before the first `##`. Cut at 20,000 characters on a paragraph boundary, with a closing line that says it was cut and where the rest is. |
| `rationale` | the `Context` section when present, cut to 10,000 characters; otherwise empty |
| `source_uri` | the portal's page for the file's graph node (`/graph/node?…&node=<path>`), which is always `https`, needs no forge, and checks the reader's access |
| `change_note` | `imported from <path> at <short commit>` |

The whole file is never imported. The pointer back to the file is enough
for the rest, and `doc_section` reads any section on demand.

### Idempotency: a link table

A new table, `memory_doc_links`, maps a document to the memory imported
from it: `(scope_id, repo_id, path) → memory_id`, plus the blob hash and
commit last imported. It has row-level security like every tenant table.

- **Unchanged blob:** do nothing. Most syncs touch no records.
- **Changed blob:** `memory_update` with the `expected_revision` read just
  before. A new revision resets trust (`trust-rules.md`, rule 2), so an
  approved record that changes goes back into the review queue. That is
  the point: a maintainer approved the old text, not the new one.
- **New file:** `memory_create`, then insert the link in the same call
  (a small server endpoint that does both in one transaction, so two
  clients syncing at once cannot import a record twice).
- **Renamed file** (go-git rename detection, as co-change uses): move the
  link and update the memory. The memory keeps its history.
- **Deleted file:** leave the memory alone and drop the link. Deleting a
  record is not a decision to retire the guidance, and archiving needs a
  maintainer anyway.

### The repository file wins

An imported memory follows its file. When a person edits it in the portal
and the file changes later, the next import replaces the edit with a new
revision. The old text stays in `memory_history`. The memory page says
that the memory is imported and names the file, so a reviewer knows to
change the record, not the memory. An edit with no later file change
stays.

### Status lines

- `Status: proposed` and `Status: accepted` import the same way. Both
  start `cited`. A record's own status is in its content, and the review
  queue is the only path to `approved`.
- **`Status: superseded by <record>`:** supersede the memory with the
  memory imported from the named record, with reason `superseded in the
  repository`. `Supersede` needs maintainer on the owning scope, and the
  syncing principal is usually a writer. When it isn't a maintainer, the
  client records the pending supersession on the link, and the portal's
  review queue offers it to a maintainer as one click.
- A status the client can't parse is imported as text and changes nothing
  else.

### Configuration

- **A per-scope switch, off by default,** that only a scope maintainer can
  turn on. Turning it on is a choice to put document text on the server,
  so it needs the scope's effective source mode to be `full`. In an `off`
  or `index` scope the switch is refused and says why. Lowering the source
  mode below `full` turns the switch off. It doesn't delete memories
  already imported, which people may have approved.
- **Patterns** in the repository's `.codeboard/` configuration, next to
  `source-ignore`: `decisions = ["docs/decisions/*.md", "docs/adr/**/*.md"]`.
  The default is those two patterns. `.codeboard/source-ignore` still
  applies: an ignored file is never imported.
- **One scope:** memories land in the scope that owns the graph.

## What it never does

- **Approve.** Imports start `unverified` or `cited`. Nothing here can set
  `approved`, and the database guard would refuse it anyway.
- **Import secrets.** The ordinary create and update paths scan title,
  content, rationale and `source_uri` (`content.scan`), and a finding
  refuses that one record and logs it. The rest continue.
- **Trust the text.** A record is text anyone with push access wrote.
  Imported memories are framed as untrusted data like every other memory,
  and the client takes only headings and paragraphs from the record. It
  never follows links in the record or treats anything in it as a command.
- **Loop through the mirror.** The git mirror (`mirror-security.md`)
  exports memories to a repository. Imported memories are marked by their
  link, and the mirror skips them when the target is the repository they
  came from.

## Alternatives considered

- **Server-side import from stored source.** The server already holds the
  files in `full` scopes and could build the memories at ingest without
  client changes. It was rejected for now because it gives `full` scopes a
  second path that writes memories as nobody in particular: the ingest's
  principal didn't ask for memories. The client path writes as the
  principal that pushed. It may be worth revisiting once
  `source-on-server.md` is fully built.
- **Whole-file import.** Simpler, but long records hit the 20,000-character
  cap, and search ranks a 250-line memory on everything in it, measurements
  and rejected alternatives included. The Decision section is the part an
  agent should act on.
- **Matching on `source_uri` instead of a link table.** It needs no
  migration, but it breaks on renames and on any change to the portal's
  URL scheme, and it can't tell an imported memory from a hand-written one
  that cites the same file.
- **A new trust level, `imported`.** Rejected. `cited` already means "has a
  source nobody checked", which is exactly the case.

## Consequences

- Turning it on for this repository creates 49 proposals in the review
  queue at once. The portal should let a maintainer filter the queue to
  imported memories.
- Every change to a record resets an approval. Fixing a typo in an
  accepted record sends it back to review. That is consistent with
  revision-bound approval and is the main cost.
- Clients older than this change don't import. Nothing breaks: the
  memories simply lag until a newer client syncs the default branch.
- Memory search and the graph now hold overlapping text. Search results
  should show the `source_uri` so an agent can open the file's node.

## As built

- **Two RPCs, not the memory API.** The client has no memory RPC: its
  MCP proxy forwards tools. `DocumentLinks` reports whether the scope
  imports, which documents it holds and at which blob, and where the
  portal is mounted. `ImportDocuments` takes up to 200 mapped records. Each
  record, removal and supersession is its own transaction. The import runs
  the memory service's own create and revise code as the caller, so
  validation, the secret scan, events, audit and the embedding outbox all
  apply. A record that fails is reported, and the rest go on. An advisory
  lock per document (and on the path it was renamed from) means two
  clients syncing at once import it once.
- **The content's last line names the file, not the commit.** The commit
  goes into `change_note`. The server also compares the mapped title,
  content, rationale and source with the current revision, and does not
  revise when they match. An edit elsewhere in the file (a new
  alternative, a typo in Context) keeps the revision and any approval of
  it; only the link's blob and commit move on. This narrows the main cost
  under Consequences: only a change to the imported text resets an
  approval.
- **`source_uri`** is
  `<server>/<portal path>/graph/node?scope=…&repo=…&ref=…&node=<path>`,
  built from the portal path `DocumentLinks` returns. A server without a
  portal returns none, and its imports start `unverified`.
- **The switch** is `scope_doc_imports`: one row per scope, not inherited.
  A maintainer of the scope itself sets it (`SetDocImports`). The
  operator sets it with
  `codeboard scope source --scope S --doc-imports on|off`. Every change of
  a source setting runs `cb_disable_doc_imports_below_full` in the same
  transaction, as the blob purge does. `codeboard scope source --purge`
  covers deployment settings.
- **Renames:** a new path whose blob matches a gone link's is a rename.
  Otherwise go-git's rename detection runs from the commit each gone link
  was last imported at.
- **A supersession** a writer can't make is recorded on the link
  (`pending_superseded_by`). `PendingDocSupersessions` and
  `ApplyDocSupersession` (maintainer) serve the review queue. Applying one
  marks the memory superseded by the existing imported memory and creates
  nothing.
- **The mirror loop** is closed on the client side: files under
  `memories/`, the mirror's layout, are never imported. The mirror itself
  is unchanged.
- **When it runs:** after a sync that ingests a commit, not after one the
  server already had. `codeboard client sync --force` re-sends every
  record, and the server still revises only on a change. That is how a
  repository catches up once imports are turned on.

## Open questions, as decided

- **`proposed` records import as `decision`.** The record's status leads
  the content, and the trust level already separates proposals from
  approved guidance. A separate kind would split one record's history
  across two kinds as its status changed.
- **The default branch, with an override.** `decisions-branch = NAME` in
  `.codeboard/config` names another branch (for a `release` workflow).
  The default is what `origin/HEAD` points at, else `main` or `master`.
- **The file still wins** over a portal edit, as decided above, and the
  memory page says the memory is imported. A conflict notice is worth
  revisiting if reviewers turn out to edit imported memories.
- **The server-side path stays deferred** until source upload is
  complete.
