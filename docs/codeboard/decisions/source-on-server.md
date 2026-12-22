# Decision: source code on the server, opt-out per scope

Status: accepted, 2026-11-27; built except body embeddings and hunk-level
pull request impact (see "Build order"). Supersedes the constraint "the
server never receives source code" (`code-embeddings.md`,
`extraction-coverage.md`, `graphify-parity.md`): scopes in `full` mode
upload the files they extract; `off` scopes still send none, and `index`
uploads nothing yet.

Codeboard was built so that only a graph of names, signatures, doc comments
and paths reaches the server. This record lets clients upload the files
they extract, unless a scope opts out, with three modes: off, index (the
server embeds source but keeps no readable copy) and full.

## Why reconsider

graphify needs no such rule: it runs on the developer's checkout and reads
files whenever it needs them (`get_section` re-reads the Markdown file at
query time). A shared, multi-tenant server that cannot read source pays for
it in several places:

- **Search quality.** About 62% of this repository's symbols have no doc
  comment. `graph_search` finds them only by name and signature. Embedding
  bodies is the largest quality gain available (`code-embeddings.md`,
  option 2).
- **Answers that need text.** A document section, the code of a symbol, and
  snippets inside `graph_query`'s token budget, which is most of graphify's
  token saving. Today only a local client can serve them (`doc_section`,
  `doc-section.md`), so web, CI and remote agents without one get nothing.
- **Line-level impact.** Matching a pull request's hunks to the symbols
  they touch needs each symbol's text, not just its line span at the graph
  head (`pr-impact.md`).
- **Meaning from documents** (parity gap 2) without a model on every
  developer's machine.

For an agent working in a checkout, the client already serves text, so the
gain there is mostly search. The rest of the gain is for agents without a
checkout.

## Decision

### Modes

| Mode | Server receives | Server keeps | Serves |
| --- | --- | --- | --- |
| `off` | the graph only (today) | the graph | graph tools; text only through the local client |
| `index` | the graph and redacted files | the graph, and vectors of the files' text; no readable copy | body search in `graph_search` |
| `full` | the graph and redacted files | the graph, vectors and the redacted files | body search, `graph_source`, server-side `doc_section`, snippets in `graph_query`, hunk-level PR impact |

- **`index` keeps no text.** Uploaded files go to a staging table like
  staged ingests (`code_ingest_uploads`), the embedding worker chunks and
  embeds them, and the staged text is deleted when the job finishes, or
  after an hour if it fails. Only vectors and content hashes remain.
  Vectors can be partly inverted (`code-embeddings.md`, option 3), so
  `index` lowers the cost of a leak rather than removing it.
- Text-serving tools are unavailable in `index` and `off` scopes, which
  fall back to the client's local tools.

### Who decides

- **Per scope, opt-out.** A maintainer of a scope sets its mode. The
  setting inherits down the scope tree: the nearest explicit setting wins.
- **Ceilings.** A maintainer of the organization root can set a ceiling
  (`off` or `index`) that no scope below may exceed. A descendant's setting
  above the ceiling counts as the ceiling, and the portal says so. Lowering
  a ceiling takes effect at once, with the purge below.
- **The deployment default and ceiling.** `CODEBOARD_SOURCE_DEFAULT`
  (`off`, `index`, `full`; default `full`) is the mode of an organization
  with no setting. `CODEBOARD_SOURCE_MAX` caps every organization, for
  deployments that must never hold source.
- **Existing deployments start at `off`.** The migration that adds source
  storage records an explicit `off` on every organization that exists when
  it runs, so upgrading never starts collecting source. Operators and
  organization maintainers turn it on deliberately; release notes call it
  out. "Opt-out" applies to organizations created afterwards.
- **The effective mode** is the lowest of the scope's setting, the
  organization ceiling and the deployment ceiling.
- **Lowering the mode purges.** Going from `full` to `index` or `off`
  deletes the scope's stored files in the same transaction as the setting
  change; going to `off` deletes their vectors too. Every change is
  audited.
- **Developers can refuse.** The client uploads nothing when
  `CODEBOARD_CLIENT_SOURCE=off` is set or the repository's
  `.codeboard/config` says `source = off`. Paths matching
  `.codeboard/source-ignore` (gitignore syntax) are never uploaded. A scope
  cannot force a client to send.
- **The client asks first.** Before each sync it learns the effective mode
  from the server; with `off` it behaves exactly as today.

### Who reads source

- **Source does not inherit.** Today anyone who can read a descendant scope
  reads an ancestor's graphs. For source, that would expose a repository
  registered at a team or organization scope to every project below it.
  So reading stored text (`graph_source`, `doc_section`, snippets) needs a
  role on the scope that owns the repository: a direct membership, or a
  cascading grant on one of its ancestors. Readers who only inherit see
  the graph and get "source not available here".
- Body search follows the same rule: an inherited reader's `graph_search`
  uses names, signatures and doc comments only, so vectors of text it
  cannot read never rank its results.
- The policies live in the database (RLS on the blob and body-embedding
  tables), like every other access rule, with adversarial tests in
  `integration/security/`.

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
- **Span mode (built).** `secrets.Locate` returns the byte span of each
  credential, and `secrets.Redact` replaces it with `[redacted]` padded
  with `*` to the same byte length, newlines kept, so line numbers and
  offsets do not move. Rules that capture a value (an assignment, a URL's
  password) mark only the value; a private key runs from its `BEGIN` line
  through its `END` line. `Scan` and `Locate` share one matcher, and
  redacted text scans clean, so the server's second scan agrees with the
  client.
- The server scans each upload again with the same rules and refuses one
  with findings (an old client, or a modified one). Same-version clients
  never trip it.
- **Measured on real code** (step 1). The rules were tuned for memories,
  where they flagged code that handles credentials. On 629 MB of the Go
  module cache, `password_assignment` matched 1,589 times, nearly all
  assignments such as `password = fallback_getpass(stream)`,
  `ClientSecret: opts.ClientSecret` or `existingSecret: codeboard-db`.
  The rules now:
  - skip unquoted assignment values that are code: a call, an index, a
    variable (`$X`, `%(x)`), or an identifier or dotted name without
    digits; and quoted environment-variable names (`'AWS_SECRET_KEY'`);
  - require "secret" to start a word, so names of secrets
    (`existingSecret`, `secretName`) are not taken for secrets;
  - apply the placeholder check to every rule and recognise `sample`,
    `dummy`, `fake` and a literal `password`, which drops AWS's documented
    example key and doc URLs such as `https://username:password@host`;
  - run each regexp only on lines holding one of its literals, since a
    leading `\b` defeats Go's literal-prefix search.

  | Corpus | Files | Files with spans, before → after | `password_assignment` | Throughput, before → after |
  | --- | --- | --- | --- | --- |
  | This repository | 745 (4.6 MB) | 17 → 10 | 7 → 1 | 3 → 55 MB/s |
  | Python 3.15 with site-packages | 13,931 (352 MB) | 246 → 58 | 369 → 58 | 3 → 15 MB/s |
  | argo-cd | 2,288 (18.6 MB) | 60 → 25 | 102 → 19 | 3 → 29 MB/s |
  | Go module cache, first 629 MB | 61,921 | 1,051 → 422 | 1,589 → 383 | 3 → 9 MB/s |

  What remains is mostly test fixtures with real-looking keys, JWTs and
  quoted secrets, which should be redacted, and public API keys embedded
  on purpose (yt-dlp's). On every file, `Scan` flagged exactly the files
  `Locate` found spans in, and redacted text scanned clean.

### Storage and lifetime

- `code_blobs (scope_id, sha256, bytes, size)` with enabled, forced RLS:
  readable only as described under "Who reads source", inserted by writers,
  never updated.
- **Derived data, deletable.**
  - A blob no graph of its scope references is purged by the graph
    worker after a grace period (one day, so a staged ingest can upload
    blobs before it commits).
  - Blobs and body text are never copied into append-only tables: not the
    ingest log, not the change log (`code-graph-cycles-and-diff.md`), not
    the memory mirror. That keeps the opt-out purge complete.
- **Size.** Source is about 10× the graph (2.4 MB against a few hundred KB
  for this repository). TOAST compresses text, typically 3–4×.

### Build order

1. ~~The secret scanner's span mode, measured on real repositories.~~
   Done.
2. ~~Settings: modes, ceilings, the deployment default and ceiling, and
   the migration that sets existing organizations to `off`.~~ Done:
   - `scope_source_settings` (migration 00022) holds a scope's mode and,
     on organization roots, a ceiling. Readers see their scope's and
     ancestors' rows; only a maintainer with a role on the scope itself
     (rank 3, never inherited) writes one, in their own name. A trigger
     keeps ceilings on roots.
   - `internal/sourcepolicy` computes the effective mode with its
     reasons; changes are audited (`source.mode`, `source.ceiling`) with
     the mode before and after.
   - `CODEBOARD_SOURCE_DEFAULT` and `CODEBOARD_SOURCE_MAX` (Helm
     `source.default` and `source.max`); an unset value is `full`, an
     unknown one in code `off`.
   - The read-only MCP tool `source_policy`, for clients and agents.
     Changing settings is for people: `codeboard scope source` for the
     operator now, a maintainer page in the UI later.
   - A test migrates a database to 00021, creates an organization, then
     applies 00022: the organization reads `off`, and one created after
     follows the deployment default.
   - Purging on a lowered mode comes with storage, in step 3.
3. ~~Upload during sync, with the missing-hash exchange, and
   `code_blobs` with its non-inheriting read policy and purges.~~ Done:
   - **Storage** (migration 00023): `code_blobs` per scope and SHA-256,
     with `CHECK (sha256 = sha256(content))`, so the database itself keeps
     content addressing honest. Read with a role on the scope (rank 1-3),
     never inherited; written by writers in their own name; never updated;
     deleted only by the two functions below and the operator.
   - **RPC:** `SourcePolicy`, `MissingBlobs` (at most 10,000 hashes) and
     `PutBlobs` (UTF-8, at most 1 MiB a file and 16 MiB a request). The
     server scans every file again and refuses one that still holds a
     credential; it needs writer and an effective mode of `full`.
   - **Sync:** in `full`, the client reads each extracted file from the
     commit, redacts it, sets `attrs.blob` (hex SHA-256) on the file node
     before hashing extractions, asks which hashes the server lacks,
     uploads those, then ingests. Redacted hashes are cached per
     redaction version and git blob id. Upload failures are logged and the
     ingest goes on; the next sync asks for every hash again.
   - **Purges:** a setting change deletes the stored files of the changed
     scope and every scope below whose effective mode is no longer `full`,
     through `cb_purge_scope_blobs`, which computes modes in SQL
     (`cb_source_mode`) so a maintainer who cannot see the scopes below
     still purges them. After lowering `CODEBOARD_SOURCE_MAX` or
     `_DEFAULT`, the operator runs `codeboard scope source --purge`. The
     graph worker deletes files no graph references, hourly, after a day.
   - **Not yet:** `index` mode uploads nothing until body embeddings exist
     (step 5); a scope switched to `full` is uploaded from its next
     commit.
   - **Measured** on this repository (580 text files, 4.5 MB): a first
     sync stored 2.6 MB including TOAST and took no measurable time more
     than one without source (7.0 s against 8.3 s; the difference is
     run-to-run noise in the ingest).
4. ~~`graph_source` and a server-side `doc_section`.~~ Done:
   - `graph_source` returns a declaration's or file's lines from the
     stored copy of its file (the graph head's, redacted), with optional
     context lines, at most 8,000 characters by default (50,000 at most);
     a cut result names the lines that remain. Packages span files and
     are refused.
   - `doc_section` on the server returns a Markdown section (by key,
     title or whole file, after front matter) the same way.
   - Both need the graph's scope in `full` mode and a role on that scope
     itself; RLS hides blobs from inherited readers, and the tools say
     which condition failed (`source_unavailable`).
   - The client's MCP server keeps its local `doc_section`, which reads
     the working tree, and does not forward the server's.
   - **Inline source.** `graph_node`, `graph_find` and `graph_search`
     take `include_source` (and `source_chars`, default 8,000, at most
     50,000, shared by all results best match first), so an agent gets a
     declaration's text in the call that found it. Listings inline
     declarations and sections, never whole files; `graph_node` on a file
     inlines the file. Access is `graph_source`'s, but a refusal is not an
     error: the results come back without text and `source_note` says
     why (the mode, inherited access, files never uploaded, the budget).
     The text is read in a second transaction from the nodes as they are
     then, so its lines agree with it even if an ingest landed between.
5. Body embeddings for `graph_search` (`full` and `index`), with chunking
   for long symbols and a model chosen by measurement. **Measured first,
   and not built as planned:** with bge-small, adding bodies lowered
   recall@5 from 0.545 to 0.424 (0.485 with chunks) at five times the
   embedding cost (`code-embeddings.md`, "Bodies measured"). Instead:
   - ~~lexical search over stored bodies, which needs no model~~ Done:
     `graph_grep` finds lines matching a literal or an RE2 regular
     expression in the graph's stored files (as of its head), case-
     insensitive by default, optionally under a path, and names the
     smallest declaration each line falls in. Access is `graph_source`'s,
     checked by a `SECURITY DEFINER` function (`cb_grep_graph_source`,
     migration 00024) rather than RLS; PostgreSQL's regex runs under a
     5-second statement timeout, and lines are matched again with Go's
     linear-time engine. On argo-cd (1,742 files, 18.7 MB) a search
     takes 36-234 ms; a trigram index changed nothing and was dropped;
   - then a code-trained embedding model, measured the same way, before
     any body vectors are stored.

   `index` mode stays as decided but uploads nothing until one of these
   gives it something to index.
6. ~~Snippets in `graph_query`~~ Done (`code-graph-query.md`, "Snippets"):
   with `snippets`, the query quotes the stored source of its best
   declarations inside its token budget, read in the query's own
   transaction. Then hunk-level pull request impact.

The client's local tools (`doc_section`) stay as the fallback for `off`
and `index` scopes.

## Consequences

- **The database becomes a copy of every repository in `full` mode,** with
  its backups and replicas. Deployment documentation and the Helm chart's
  notes must say so, and operators must classify the database accordingly.
  Encryption at rest is the platform's (disk or managed database);
  per-organization keys are an open question. `index` keeps vectors, which
  leak less but not nothing.
- **Two access models for one repository.** Graph metadata inherits down
  the tree and source does not. Tools must say which applies when they
  refuse, and the portal must show both sets of readers.
- **Ingest grows.** First syncs upload the whole tree; later syncs only
  changed files. The 64 MiB request limit applies per staged part, as now.
- **Secret scanning gets harder to get right,** and a miss now stores a
  credential (until the blob is purged), not just a signature.
- **More settings to explain:** three modes, two ceilings and a deployment
  default. The portal shows each scope's effective mode and why.

## Alternatives considered

- **Opt-in per scope.** Safer by default, but most teams would never turn
  it on, and every feature above would need its client-only fallback
  maintained as the main path.
- **Source inheriting like the graph.** Simpler, one access model, but it
  silently shares a repository registered high in the tree with every
  project below.
- **A separate `source_reader` rank.** More flexible than "role on the
  owning scope", but a second rank to manage on every membership.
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
- Retention for branches nobody has synced in months.
- In `index` mode, whether body chunks may feed `graph_query`'s ranking
  (not its text) without leaking content through what ranks where.
