# Decision: trigram fuzzy matching with pg_trgm

Status: accepted for code graph symbol search, 2026-11-26 (migration
`00013_trigram_matching.sql`, query `FuzzyFindCodeNodes` in
`internal/postgres/queries/codesearch.sql`, `codegraph.Service.FuzzyFindNodes`),
and for memory titles as the third search retriever, the same day (query
`TrigramTitleCandidates` in `internal/postgres/queries/search.sql`,
`internal/search`). The RLS planner behaviour was measured in a spike (see
Findings).

## Context

Retrieval currently has two signals:

- **Full-text.** `ts_rank_cd` over an `english` tsvector of memory title,
  content and rationale (`internal/postgres/queries/search.sql`).
- **Vector.** Embeddings from the Ollama worker. When there are no vectors,
  search falls back to `fulltext_only` (see `retrieval-scoring.md`).

Neither one handles a misspelled or partial term. The `english` text search
configuration also breaks up and stems identifiers: `parseConfigFile`,
`parse_config`, `internal/codegraph/maintain.go` and `pkg.Type.Method` do not
survive tokenization as searchable units. The code graph is worse off still.
`code_nodes` has only a btree on `(graph_id, lower(name))`
(`migrations/00010_code_graph.sql`), so symbol lookup is limited to exact or
prefix matches.

Many deployments will run without an Ollama provider for some time, and
vectors are pending for new revisions even when one is configured. We want
better lexical recall in the meantime that is cheap and needs no new service.

## Decision

Adopt the `pg_trgm` contrib extension as a **third lexical retriever**. It is
not a substitute for embeddings: trigrams match spelling, not meaning. "auth
token expiry" will still not find "session lifetime". The trigram retriever
stays once the vector path is available, because it covers identifiers and
typos, which embeddings handle poorly.

### 1. Code graph symbol search (first)

- **Matching.** The score is the best `word_similarity` against `name` and
  `qualified_name`, so a query term can match part of a longer name.
  `file_path` is not matched. Every symbol in a file shares its path, so
  matching it made all of a file's symbols score alike. Paths are still
  searchable through file nodes, whose `name` is the path.
- **Ordering.** Results are ordered by that score, then by whole-string
  `similarity` to `name`, then `degree`, then `key`. The second key matters:
  `word_similarity` ties often. "parsConfg" scores 0.46 against both
  `parseConfigFile` and `internal/config/parse.go`, and whole-string
  similarity prefers the former (0.30 against 0.21).
- **No trigram index.** Under forced RLS the app role cannot use one (see
  [Findings](#findings-rls-and-index-use)). The query requires `graph_id`,
  which the existing `code_nodes_graph_name_idx` btree serves. Searching
  across graphs is deferred. It would need `scope_id = ANY($scope_ids)` and a
  btree on `code_nodes (scope_id)`.
- **Isolation.** Queries stay inside the caller's scopes through the
  existing `code_nodes` RLS policies. The prefilter is for performance only.
- **Callers.** `FindNodes`, and through it the `graph_find` MCP tool, keeps
  its exact > prefix > substring (`LIKE`) tiers. Only when they find
  nothing, and the query is at least 3 characters, does it fall back to
  trigram matches in the same read transaction. Approximate results carry
  `similarity` on `NodeView`, and literal matches never do, so an agent
  can tell the two apart. The tiers are never mixed, so a typo can't push
  aside an exact hit. `resolveNode`, which selects one node for the other
  graph tools, stays on exact matches: a guess there would silently act on
  the wrong node.

This is where trigrams add the most and where nothing else fills the gap.

### 2. Memory titles (second)

- Trigram matching applies to `memory_revisions.title` only. Matching long
  `content` gives noisy results, and full-text already covers content.
- Like full-text search, it relies on the `scope_id = ANY($scope_ids)`
  prefilter on `memories` that search already passes. No trigram index is
  built.
- It joins RRF fusion as a third retriever (`trigram`), with the same
  candidate predicates as the other two (scope chain, status, kind, override
  exclusion), applied before ranking. It runs in `hybrid` and in a new
  `trigram` evaluation mode, but not in `fulltext` mode, so full-text
  evaluation is unchanged.
- **Skipped for websearch syntax.** Queries with `"phrases"`, `OR` or
  `-exclusions` ask for strict full-text semantics, which approximate
  matching would break.
- **Tied scores share a rank.** Title-only scores tie often: "Ledger
  database" and "Ledger owners" score the same for "ledger postgres". With
  a recency tie-break, the newer title took trigram rank 1. That exactly
  cancelled full-text's preference for the memory matching both terms, and
  left the fused order to a uuid coin flip. Competition ranking (1, 1, 3)
  keeps the trigram retriever neutral between tied titles.
- **API.** `meta.mode` keeps its values (`hybrid`, `fulltext_only`,
  `vector_only`), because tests and clients depend on them;
  `fulltext_only` now means "no vector search". A new `meta.retrievers`
  field lists exactly which retrievers ran, and results already report
  theirs. An unknown `Mode` is now a validation error. It used to mean
  full-text.
- The fusion arithmetic handles any number of retrievers *R*
  (`max_fused = R / 61 × 1.10`). Adding a third lowers typical scores. The
  score note still applies: scores are not comparable across modes or
  responses.

### Query rules

- **Threshold as a parameter.** The floor is a query parameter
  (`similarity >= @min_similarity`), not the `pg_trgm.*_threshold` settings.
  The `<%` operator would only help with an index, which RLS rules out, and
  a parameter keeps no session state. Starting values (0.4 for symbols,
  `codegraph.DefaultMinSimilarity`; 0.5 for titles) are placeholders until
  they are measured against the evaluation set.
- **Short terms are dropped.** Terms under three characters produce too
  few trigrams to be useful. A short symbol query is rejected. Short title
  terms are dropped, so a query with no usable terms simply returns no
  trigram candidates.
- **Natural-language queries are split.** For memory titles, the query is
  split into its English lexemes (`to_tsvector('english', …)`, so stop words
  are dropped and terms stemmed). A title qualifies when one term reaches
  the floor, and ranks by the mean over all terms, so titles matching more
  terms rank higher. Whole-sentence similarity against a short title would
  be close to zero.

## Verified

Checked against the development image (`codeboard-postgres:17`), with the
extension created inside a transaction that was rolled back:

- `pg_trgm` 1.6 ships with the image, so no Dockerfile change is needed. It
  is a trusted extension, so the migration can create it without a superuser,
  unlike `graph`.
- **None of the relevant operators are leakproof**: `%`, `<%`, `%>` and `<<%`
  (pg_trgm), `~~` / `~~*` (LIKE), and the existing tsvector `@@`
  (`ts_match_vq`).

## Findings: RLS and index use

The planner applies security-barrier (RLS) quals before non-leakproof user
quals, so a non-leakproof operator cannot be an index condition on a table
with forced RLS. A spike on 2026-11-26 measured this in a throwaway
database. It used tables with the same policy shape as ours
(`scope_id IN (SELECT … scope_access … cb_principal())`, forced), 400k nodes
and 200k titles in 200 scopes, and a non-owner role reading 3 scopes:

| Query (as the non-owner role) | Plan |
|---|---|
| trigram `<%` on node names, no prefilter | parallel seq scan of the whole table, GIN trigram index unused |
| existing full-text `@@`, no prefilter | parallel seq scan, GIN tsvector index unused |
| trigram on titles, no prefilter | seq scan |
| same trigram query as superuser (RLS bypassed) | GIN trigram index used |
| trigram + `graph_id = $1` | btree bitmap scan of that graph (2,000 rows), 16 ms |
| trigram + `scope_id = ANY($ids)` on titles | btree bitmap scan of 3 scopes, 0.5 ms |
| full-text + `scope_id = ANY($ids)` | btree bitmap scan of 3 scopes, 3.7 ms |
| trigram + `scope_id = ANY($ids)` on nodes | btree bitmap scan of 3 scopes (6,000 rows), 12 ms |

What this means:

- **A GIN trigram index would never be used by `codeboard_app`.** It would
  only add write cost to ingest, so we do not build one.
- **The same applies to the existing `memory_revisions_search_idx`.**
  Full-text search is bounded today by the scope prefilter, not by its GIN
  index. Whether to drop that index is a separate decision.
- **Leakproof prefilters on `graph_id` and `scope_id` keep cost proportional
  to the rows the caller can read,** not to the whole table. uuid equality
  is leakproof. Every trigram query must carry one.
- **The remaining limit is one very large graph.** A symbol search scans
  that graph's nodes linearly. If this becomes slow, the next step is a
  `LEAKPROOF` wrapper around `word_similarity` with a functional GIN index.
  That needs a superuser migration and an audit showing the function cannot
  leak row data through errors. It is deferred until we measure a real
  monorepo.

Correctness never depends on any of this: RLS filters in every plan.

## Migration

`00013_trigram_matching.sql` only runs `CREATE EXTENSION IF NOT EXISTS
pg_trgm`. It builds no trigram indexes, for the reasons above. Search within
one graph uses the existing `code_nodes_graph_name_idx`, and
`memory_revisions_scope_idx` already exists for titles.

## Tests

Implemented for symbol search:

- **`integration/security/codesearch_test.go`**
  - `TestFuzzyFindStaysInScope`: given another graph's id, with no
    similarity floor and an exact name, the query returns nothing to
    another tenant, a sibling project, a non-cascading team reader, or a
    principal with no membership.
  - `TestFuzzyFindPlanIsBounded`: EXPLAINs the generated SQL, captured
    through a `DBTX` wrapper, as the app role with `enable_seqscan = off`.
    It fails on a sequential scan of `code_nodes`. Mutation check: replacing
    the `graph_id` predicate with one the btree cannot serve makes it fail.
- **`integration/codesearch_test.go`** (`TestFuzzyFindNodes`): a typo,
  letter case, a camelCase fragment, a snake_case fragment, a qualified
  name and a path fragment each find the expected node first. An unrelated
  query finds nothing, a two-character query is rejected, and a principal
  without access gets an error and no nodes.

Implemented for memory titles:

- **`integration/security/titlesearch_test.go`**
  - `TestTrigramTitleCandidatesFollowRLS`: given every scope id in the
    database and no similarity floor, the query returns only the memories
    the caller can read (a billing writer, a tenant owner in another
    organisation, a principal with no grants).
  - `TestTrigramTitlePlanIsBounded`: same method as the symbol plan check,
    requiring `memories_scope_status_idx` and no sequential scan of
    `memories`.
- **`integration/titlesearch_test.go`** (`TestTrigramTitleRetriever`):
  - A misspelled query that full-text cannot match finds the memory, by
    trigram only, with a score in (0, 1].
  - Fragments match, and the kind filter applies.
  - Unrelated and too-short queries find nothing.
  - Websearch queries skip the retriever.
  - An unknown mode is rejected.
- **`internal/search/rank_test.go`** (`TestScoreBoundsWithThreeRetrievers`):
  with three retrievers, scores stay in [0, 1] and reach 1 only at rank 1
  everywhere with the maximum boost.
- `TestHybridSearchFusesRetrievers` and `TestWorkerRetriesThenDeadLetters`
  now expect `trigram` among the retrievers where titles match.

## Alternatives considered

- **`fuzzystrmatch` (levenshtein, soundex).** No index support, so it cannot
  scale beyond small candidate sets.
- **A `simple` text search configuration for identifiers.** It avoids
  stemming but still does not match typos or fragments inside a single
  token.
- **Waiting for embeddings.** This leaves deployments without Ollama with
  exact-match symbol lookup only, and embeddings are weak on identifiers
  anyway.
- **An external search engine.** It would add another service, and the
  tenant isolation it would need is something RLS already provides here.
