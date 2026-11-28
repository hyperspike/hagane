# Decision: semantic search over code graph symbols

Status: accepted, 2026-11-26. Migration `00014_code_embeddings.sql`; code in
`internal/embeddings/code.go` and `internal/codegraph/semantic.go`; MCP tool
`graph_search`.

## Context

`graph_find` finds symbols by name: exact, prefix, substring, then trigram
matches for typos. An agent that knows what code *does* but not what it is
called ("where are rate limits enforced?") has to guess names. Memories
already have vector search; code graphs did not.

The server never receives source code. Clients send a graph: names, qualified
names, signatures, doc comments (`summary`), paths and line numbers, after
credential redaction. Three ways to add semantic search were considered:

1. **Embed what the server already holds** for each symbol.
2. **Clients send symbol bodies; the server embeds them.**
3. **Clients embed locally and send only vectors.**

Option 1 is implemented. Options 2 and 3 are recorded below
("Extending to source bodies") so the trade-off does not have to be
re-derived.

## Decision

- **What is embedded.** Every node except file nodes. The text is
  `embeddings.CodeNodeText`: kind and qualified name, then signature, doc
  comment and `in <path>`. No source code. Kind and name lead so a query
  naming the concept meets the declaration; the path adds package vocabulary.
- **Storage.** `code_node_embeddings (node_id, model)`, one row per node and
  enabled model, holding `text_hash` (sha256 of the document prefix and text),
  the vector, and the node's `graph_id`, `org_id` and `scope_id`. It follows
  the `memory_embeddings` design (`embedding-models.md`): an untyped `vector`
  column, a `(model, dimensions)` foreign key to the registry, a dimension
  CHECK, and one partial HNSW index per model named by
  `Model.CodeIndexName` (`code_embeddings_<name>_<hash>_hnsw`). Migration
  00014 builds indexes for the models registered when it runs;
  `codeboard embeddings add-model` builds both indexes for later models.
- **Integrity.** A composite foreign key `(node_id, graph_id, scope_id)` →
  `code_nodes (id, graph_id, scope_id)` (a new unique constraint) means a
  vector cannot be filed under another graph or scope than its node, even by
  the worker. `ON DELETE CASCADE` removes vectors with their nodes, so ingest
  deletions need no extra work.
- **Outbox.** Each ingest enqueues, in its own transaction, one job of the new
  kind `embed_code` per enabled model, keyed
  `embed_code:<model>|<graph>:<state_version>`. The handler does not process
  a diff; it brings the whole graph up to date: it reads the graph's nodes in
  pages, compares each node's text hash with its stored one, and embeds only
  new or changed nodes. A later version's job therefore makes earlier pending
  ones cheap no-ops, a retried job skips the chunks already stored, and two
  workers on one graph only duplicate work. A node whose text changes while it
  is being embedded keeps the old hash and is redone by its own ingest's job.
- **Budget.** One job embeds at most `DefaultCodeJobBudget` (2,000) nodes and
  then enqueues a continuation (`...:<version>:<part>`), so a first full
  ingest of a large repository does not outlive the job lease. Code jobs are
  claimed one at a time for the same reason.
- **Backfill.** At startup the worker enqueues a job for every graph's current
  version that has none for its model (graphs ingested before the model was
  registered). Versions whose job already ran conflict and are skipped.
- **Worker.** `codeboard worker` runs the memory and code job workers side by
  side for its model; either failing stops the process. `/healthz` checks
  both.
- **Search.** `codegraph.Service.SearchNodes` embeds the query with the
  model's query prefix, then runs a cosine nearest-neighbour query over the
  graph's vectors in the caller's read-only RLS transaction, with the same
  HNSW settings as memory search (`ApplyVectorSettings`). Matches below the
  model's `CodeMinSimilarity` are dropped. The result carries each match's
  similarity and `meta.pending_embeddings`, the number of the graph's
  symbols with no vector yet. MCP: `graph_search` (read-only, untrusted-data
  notice like every graph tool). Equal similarities are ordered by key, and
  `names` fuses name matches in by rank (`code-search-fusion.md`). Without a provider, or when the query cannot
  be embedded, it returns `unavailable` and names `graph_find`; provider
  errors are logged, not returned.
- **Configuration.** `serve` reuses the memory search provider (one ONNX
  model in memory, one Ollama client). `CODEBOARD_CODE_MIN_SIMILARITY`
  overrides the floor; the default is the model's `CodeMinSimilarity`, else
  its memory floor.

## Security

- **RLS.** `code_node_embeddings` has enabled, forced RLS. The app reads rows
  in scopes it can read (the same rule as `code_nodes`) and cannot write any.
  The worker writes all rows. Search joins `code_nodes`, so both tables' policies
  apply.
- **Jobs.** The app may insert `embed_code` jobs only for graphs in scopes
  where it has writer rank, and see them (needed by `ON CONFLICT`) only for
  graphs it can read. The worker's job policy now covers `embed` and
  `embed_code`; `git_mirror` stays hidden from it.
- **Worker access to code graphs.** Migration 00012 removed the embedding
  worker's access to code graphs, because that access was for analytics,
  which moved to `codeboard_graph`. 00014 grants a narrower, read-only
  slice for a different purpose: `SELECT` on the `code_nodes` text columns
  (`id, org_id, scope_id, graph_id, kind, name, qualified_name, file_path,
  signature, summary`) and on `code_graphs (id, org_id, scope_id,
  state_version)`. It still cannot read edges, keys, attributes, analytics,
  heads, repositories or the ingest log, cannot write graph tables, and has no
  pgGraph privileges.
- **Tests** (`integration/security/codeembed_test.go`):
  - `TestCodeEmbeddingsStayInScope`: vectors and nearest-neighbour queries
    through another graph's id are invisible to another tenant, a sibling
    project, a non-cascading team reader and a principal with no membership;
    `SearchNodes` reports not found for them. Mutation check: replacing the
    read policy with `USING (true)` fails it for all four.
  - `TestCodeEmbeddingWriteBoundaries`: the app cannot insert, update or
    delete vectors; the worker cannot file a vector under another scope or
    graph; only writers of the graph's scope can enqueue its jobs.
  - `TestEmbeddingWorkerCodeGraphAccess` and `TestGraphRoleIsNarrow`: the
    worker's code graph access is exactly the slice above.

## Evaluation

`TestCodeSearchEval` (`integration/eval/code_eval_test.go`) extracts this
repository live, without `integration/eval/` (which holds the queries), and
asks 18 paraphrased queries whose answers are named symbols, plus 4
unanswerable ones. Results are in `docs/eval/code-results-*.json`. The run
was on 2026-11-26 on an AMD Ryzen 9 5950X, with 2,655 nodes. The queries and
labels were written by the implementer and the floors were tuned on them, so
treat these as a smoke test, not an estimate.

| Model | recall@1 | recall@5 | MRR | Embed 2,655 nodes | Query p50 |
| --- | --- | --- | --- | --- | --- |
| bge-small-en-v1.5 (ONNX, in-process) | 0.500 | **0.833** | **0.615** | 40 s | 9 ms |
| nomic-embed-text (Ollama 0.40.18, same machine) | 0.333 | 0.667 | 0.491 | 66 s | 20 ms |

- **Floors.** For bge, 0.65 keeps recall@5 at 0.833 and leaves 0.2 results on
  average for unanswerable queries; at 0.60 it would leave 4.5. For nomic,
  0.60 keeps recall@5 at 0.667 and leaves 1.0; at 0.65 recall drops to 0.556.
  These are the shipped `CodeMinSimilarity` values. qwen3-embedding was not
  measured and falls back to its memory floor.
- **Misses** were mostly queries whose answer is a short function without a
  doc comment, or whose wording matches a test function's name better than
  the code it tests. Test functions are embedded like any other node.
- **Incremental ingests** re-embed only changed nodes
  (`TestCodeEmbeddingsFollowIngests`): a commit touching one function costs
  one embedding.

- **Documents rank below code** (2026-11-27). Markdown, HTML and CSS
  nodes' similarity counts 0.90 for ranking in `graph_search` (reported
  similarities are unchanged), as `graph_query` demotes them;
  `include_docs` turns it off. On the 33-query set below, with bge-small
  over 12,912 nodes, MRR went from 0.447 to 0.463 and recall did not
  move: most misses were not documents outranking code but the right
  symbol ranking below 10th.

### Bodies measured (2026-11-27)

With source on the server (`source-on-server.md`), declarations' bodies
became available to embed. Measured before building, on this repository
(12,823 non-file nodes, 4,763 with bodies) with the 18 queries above plus
15 written beforehand about undocumented helpers, where bodies should help
most:

| Text embedded (bge-small-en-v1.5, 512 tokens) | recall@1 | recall@5 | MRR | Embed time |
| --- | --- | --- | --- | --- |
| Name, signature, doc comment, path (today) | **0.394** | **0.545** | **0.447** | 2.5 min |
| The same plus the body, truncated by the model | 0.273 | 0.424 | 0.355 | 13 min |
| The better of that and each ~1,200-character body chunk | 0.333 | 0.485 | 0.411 | 11 min |
| The best body chunk alone | 0.273 | 0.394 | 0.342 | 8 min |

A code-trained model, CodeRankEmbed (MIT, 137M parameters, a community
ONNX export, CLS pooling, 512 tokens), on the same set (13,183 nodes):

| Text embedded (CodeRankEmbed) | recall@1 | recall@5 | MRR | Embed time (CPU) |
| --- | --- | --- | --- | --- |
| Name, signature, doc comment, path | 0.303 | 0.485 | 0.397 | 9 min |
| The better of that and each body chunk | 0.303 | **0.576** | 0.420 | 33 min |
| The best body chunk alone | 0.242 | 0.545 | 0.349 | 23 min |

With a code model, bodies help (recall@5 0.485 to 0.576, the best of any
run), but its header-only results trail bge-small's, and MRR (0.420)
stays below bge-small on headers (0.447). It costs 13 times the
embedding time on CPU (3 texts a second at 512 tokens), so it waits on
GPU support and a larger query set before anything is built.

Bodies made a general English model worse: code tokens dilute the words
that say what a function does, and chunks of unrelated functions land
closer to queries than the answer's header. Body embeddings are therefore
not built with general text models. The next steps are lexical search over
stored bodies, then a code-trained embedding model measured the same way
(`source-on-server.md`, step 5).

## Extending to source bodies (options 2 and 3)

These are the trade-offs to weigh if names, signatures and doc comments turn
out not to be enough. About 62% of this repository's symbols have no doc
comment and are found only by name and signature.

**Option 2: clients send symbol bodies, the server embeds them.**

- *Gain:* the best quality. Undocumented code becomes findable by what it
  does. This is the usual design of code search tools.
- *The server holds source code.* Today it holds names and comments, and a
  repository is a name with no remote URL. Bodies would make the database,
  its backups and replicas a copy of every repository. That changes the
  deployment's data classification and the incident cost of a leak, and it
  needs explicit operator opt-in per scope.
- *Redaction is harder.* `validate` redacts credential-shaped strings in
  node text. Bodies contain far more of them (test fixtures, connection
  strings, keys in config literals). Redaction misses become stored secrets,
  and the secret scanner's false-positive rate matters more.
- *Storage and ingest size grow.* This repository's source is 2.4 MB of text,
  against a few hundred KB of graph. Ingest bodies and the 64 MiB limit need
  revisiting for large repositories.
- *Embedding cost grows.* Measured on this repository, chunked into 1,827
  pieces of about 450 tokens (819k tokens), embedding everything took
  280 s with Ollama nomic, 545 s with ONNX nomic and 185 s with ONNX
  bge-small. With option 1, 2,655 short texts took 40–66 s. Incremental
  ingests stay proportional to what changed, so this matters most for first
  ingests and model switches.
- *Model choice changes.* bge-small reads at most 512 tokens, so long
  functions would be embedded from their beginning only. Bodies favour a
  long-context or code-specific model (nomic reads 8,192 tokens), which
  should be measured on real code queries first.
- *Schema.* A body column or table under the same RLS as `code_nodes`, or
  chunk rows keyed by node and offset. `CodeNodeText` would gain the body and
  `text_hash` would cover it. The job, outbox, budget and search design here
  carry over unchanged.

**Option 3: clients embed locally and send only vectors.**

- *Gain:* source never leaves the developer's machine.
- *The client is a static, pure-Go binary.* In-process ONNX needs cgo
  (`local-embeddings.md`), so each developer would need Ollama or another
  local model server running.
- *Model agreement.* Every client in a scope must embed with the same model,
  prefixes and version as the server uses for queries. A mismatch produces
  wrong neighbours without errors. The registry's dimension check catches
  only different sizes.
- *Trust.* The server cannot check that a vector belongs to its node. A
  writer can already write misleading names and comments, so this does not
  give writers new power, but it makes poisoning invisible in the text.
- *Leakage.* Embeddings can be partly inverted back to text, so vectors of
  bodies are not a strong confidentiality boundary.

If either is pursued, option 2 behind a per-scope opt-in is the simpler path:
it keeps one model and one trust boundary on the server.

`source-on-server.md` adopts option 2: storage on by default for new
organizations, opt-out per scope, organization and deployment ceilings,
and an `index` mode that embeds bodies without keeping them.
