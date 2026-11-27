# Decision: source code on the server, opt-out per scope

Status: proposed, 2026-11-27. Supersedes, once accepted, the constraint
"the server never receives source code" (`code-embeddings.md`,
`extraction-coverage.md`, `graphify-parity.md`).

Codeboard was built so that only a graph of names, signatures, doc comments
and paths reaches the server. This record proposes letting clients upload
the files they extract, unless a scope opts out.

## Why reconsider

graphify needs no such rule: it runs on the developer's checkout and reads
files whenever it needs them (`get_section` re-reads the Markdown file at
query time). A shared, multi-tenant server that cannot read source pays for
it in several places:

- **Search quality.** About 62% of this repository's symbols have no doc
  comment. `graph_search` finds them only by name and signature. Embedding
  bodies is the largest quality gain available (`code-embeddings.md`,
  option 2).
- **Answers that need text.** `get_section` for documents, the code of a
  symbol, and snippets inside `graph_query`'s token budget, which is most of
  graphify's token saving. Today these can only be served by a local
  client, so web, CI and remote agents without one get nothing.
- **Line-level impact.** Matching a pull request's hunks to the symbols
  they touch needs each symbol's text, not just its line span at the graph
  head.
- **Meaning from documents** (parity gap 2) without a model on every
  developer's machine.

## Decision (proposed)

### Policy

- **On by default, opt-out per scope.** A maintainer of a scope can turn
  source storage off for it.
  - The setting inherits down the scope tree: the nearest explicit setting
    wins, and the organization root defaults to on.
  - A deployment can set the default to off (`CODEBOARD_SOURCE_DEFAULT=off`)
    for installations that promised the old behaviour.
  - Turning it off purges the scope's stored source (below) in the same
    transaction as the setting change, and is audited.
- **Developers can refuse too.** The client uploads nothing when
  `CODEBOARD_CLIENT_SOURCE=off` is set or the repository's
  `.codeboard/config` says `source = off`. Paths matching
  `.codeboard/source-ignore` (gitignore syntax) are never uploaded. A
  scope cannot force a client to send.
- **The client asks first.** Before each sync it learns the scope's
  effective setting from the server; with storage off it behaves exactly as
  today.

### What is stored

- **Files, not node bodies.** A node's text is its line span in its file.
  That serves symbols, sections and whole files from one copy.
- **Content-addressed by the SHA-256 of the stored bytes.**
  - The server recomputes the hash on upload, so a writer cannot plant
    content under another file's address. Git blob ids are not used as
    keys: the stored bytes are redacted (below) and the server could not
    verify them.
  - Identical files on several branches, or unchanged across commits, are
    stored once per scope.
  - A sync first asks which hashes the server lacks and uploads only those.
    The client caches git blob id → stored hash locally, so unchanged files
    are not re-read or re-redacted.
- **Text files that an extractor handled, up to 1 MiB each** (configurable).
  Binary files, images and PDFs are not stored; PDF text extraction can be
  decided with the PDF extractor.
- **The file node records its blob** (`attrs.blob`), so the graph says
  which content each file had at the head.

### Secrets

- **Redaction runs on the client before upload,** so a credential never
  reaches the server, its logs or its backups even briefly.
- `internal/secrets` currently flags whole fields. Bodies need a span mode
  that returns the location of each match, so a match can be replaced by a
  same-length placeholder (`⟦redacted⟧` padded) and line numbers stay
  right.
- The server scans each blob again with the same rules and refuses one with
  findings (an old client, or a modified one). Same-version clients never
  trip it.
- The scanner's false-positive rate now costs readable code, so its rules
  are measured on real repositories before this ships.

### Storage and lifetime

- `code_blobs (scope_id, sha256, bytes, size)` with enabled, forced RLS in
  the same model as `code_nodes`. Readers of the scope, including
  descendant scopes that inherit it, can read it. Writers insert. Nobody
  updates.
- **Derived data, deletable.**
  - A blob no graph of its scope references is purged by the graph
    worker after a grace period (one day, so a staged ingest can upload
    blobs before it commits).
  - Blobs are never copied into append-only tables: not the ingest log,
    not the change log (`code-graph-cycles-and-diff.md`), not the memory
    mirror. That keeps the opt-out purge complete.
- **Size.** Source is about 10× the graph (2.4 MB against a few hundred KB
  for this repository). TOAST compresses text, typically 3–4×.

### Consumers, in order

1. `get_section` and a `graph_source` tool (a node's text, capped), served
   by the server, so every agent has them.
2. Snippets in `graph_query` within its token budget.
3. Body embeddings for `graph_search` (option 2 in `code-embeddings.md`),
   with chunking for long symbols and a model chosen by measurement.
4. Hunk-level pull request impact.

The local-client implementations stay as the fallback for scopes that opt
out: `get_section` reads the working tree there.

## Consequences

- **The database becomes a copy of every repository that has not opted
  out,** with its backups and replicas. Deployment documentation and the
  Helm chart's notes must say so, and operators must classify the
  database accordingly. Encryption at rest is the platform's (disk or
  managed database); per-organization keys are an open question.
- **Inheritance widens who reads source.** Anyone who can read a
  descendant scope reads an ancestor's graphs, and so its source. A
  repository registered at an organization or team scope is readable by
  every project below it. Maintainers should register repositories at the
  narrowest scope, and the portal should show the effective readers.
- **The default changes what existing users were promised.** Upgrading an
  existing deployment must not start collecting source silently: the
  migration sets `CODEBOARD_SOURCE_DEFAULT=off` behaviour for organizations
  created before it, and the release notes call it out.
- **Ingest grows.** First syncs upload the whole tree; later syncs only
  changed files. The 64 MiB request limit applies per staged part, as now.
- **Secret scanning gets harder to get right,** and a miss now stores a
  credential (until the blob is purged), not just a signature.

## Alternatives considered

- **Opt-in per scope.** Safer by default, but most teams would never turn
  it on, and every feature above would need its client-only fallback
  maintained as the main path.
- **Client embeds bodies, sends vectors** (option 3 in
  `code-embeddings.md`): needs a model server on every machine, every
  client must agree on the model, and vectors can be partly inverted.
- **Local client only** (graphify's model): works for agents running the
  client, nobody else, and no server-side search over bodies.
- **Node bodies instead of files:** duplicates overlapping spans (a class
  and its methods), and cannot serve whole files or sections between
  declarations.

## Open questions

- Per-organization encryption keys (pgcrypto or envelope encryption) for
  `code_blobs`.
- Whether readers inheriting a scope should see its source, or only its
  graph. A separate `source_reader` rank would allow that at the cost of a
  second access model.
- Retention for branches nobody has synced in months.
- The secret scanner's span mode and its false-positive rate on real code.
