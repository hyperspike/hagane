# Decision: rank fusion for code search seeds and name-aware graph_search

Status: accepted, 2026-11-28. Code: `internal/codegraph/fusion.go`,
`querySeeds` in `internal/codegraph/graphquery.go`, `SearchNodesOpts` in
`internal/codegraph/semantic.go`. Measured by `TestCodeSearchEval`
(`integration/eval/code_eval_test.go`); results in
`docs/eval/code-fusion-results-bge-small-en-v1.5.json`.

## Context

Memory search has fused its retrievers by Reciprocal Rank Fusion since
stage 02 (`retrieval-scoring.md`). Code search did not:

- `graph_find` matches names only, and `graph_search` matches vectors only.
- `graph_query` seeded its walk by adding scores from two different scales
  into one number. Name matches scored 1, 0.8 or 0.6 (exact, prefix,
  substring), plus 0.1 for each further term. Semantic matches scored
  their cosine similarity, about 0.65 to 0.9 with bge-small.
  - A substring match of a common word ("request", "token") outscored
    most semantic matches, and each of up to 8 terms added up to 4 such
    nodes.
  - On the evaluation's paraphrased queries, the right symbol was almost
    never a seed (MRR 0.009).
- `graph_search` sorted by similarity with no tie-break, so equal
  similarities kept whatever order the HNSW scan returned.

An external suggestion proposed a "deterministic hybrid" for code search:
RRF of lexical and vector retrievers with a stable tie-break, no LLM. The
proposal was mostly what Codeboard already has, but this part was not yet
built for code.

## Decisions

- **One fusion helper** (`fusion.go`): RRF with *k* = 60, as in memory
  search. Each list contributes `weight / (60 + rank)`. Ties go to the
  higher degree, then the key, so the same graph and query always give the
  same order.
- **One name list, not one per term.** Each term's `FindCodeNodes`
  matches are merged:
  - Nodes matched by more terms come first, then better matches (exact,
    prefix, substring).
  - Matches equal on both share a rank, as tied retriever scores do in
    memory search.
  - With one list per term, an eight-word question outvoted the single
    vector list eight to one.
- **The name list counts half** (`nameWeight` = 0.5). Below 1, a name-only
  match ranks after every vector match in roughly the top 15, and a name
  match lifts a vector match it agrees with. 0.25 gave the same results as
  0.5.
- **`graph_query` seeds** are the fused list: the 8 nearest symbols and up
  to 4 name matches per term. A seed's score is its fused score over the
  best seed's, so the best scores 1 and expansion's per-hop decay
  (`code-graph-query.md`) is unchanged. `Match` is the term that matched
  the seed's name best, or `semantic` when the seed ranked better by
  meaning.
- **`graph_search` gains `names`**, off by default.
  - **Where it is offered:** MCP `names`, portal API
    `GET /graph/nodes?semantic=true&names=true`, and "Also match names" on
    the Code search page.
  - **What it does:** the query's words are matched against names, up to
    10 per term, merged and fused as above. File nodes stay out, since
    they are not embedded and `graph_search` never listed them. Name-only
    results have no `similarity`.
  - **Why it is not the default:** it helps queries that name part of the
    answer and hurts descriptive ones (below).
  - Without `names`, `graph_search` still ranks by similarity, now with the
    key as tie-break.

## Measured

`TestCodeSearchEval` on this repository with bge-small-en-v1.5 (ONNX,
in-process, AMD Ryzen 9 5950X), 2026-11-28. There are two query sets:

- **Paraphrase:** the 18 queries of `code-embeddings.md`, which avoid the
  answer's name.
- **Named:** 10 new queries that name part of the answer among other words
  ("worker reap expired job leases"). They were written before fusion was
  measured, by the implementer.

The unanswerable queries are not informative here: the evaluation runs with
no similarity floor, so every ranking returns its full 10 results (seeds:
up to 16).

MRR at 10. Old and new seeding were compared on the same corpus (17,115
nodes). The variants were all measured in one run, so each row is
comparable with the others.

| Ranking | Paraphrase | Named |
| --- | --- | --- |
| `graph_search`, similarity only | 0.494 | 0.744 |
| `graph_search`, one name list per term, weight 1 | 0.111 | 0.789 |
| `graph_search`, one merged list, weight 1 | 0.117 | **0.848** |
| `graph_search`, one merged list, weight 0.5 (shipped `names`) | 0.236 | 0.839 |
| `graph_query` seeds, additive scores (before) | 0.009 | 0.553 |
| `graph_query` seeds, one list per term, weight 1 | 0.060 | 0.614 |
| `graph_query` seeds, one merged list, weight 0.5 (shipped) | **0.334** | **0.633** |

A confirmation run of the shipped code on a later corpus (17,789 nodes,
after other commits; one paraphrase answer, `postgres::Migrate`, fell out
of the vector top 10) gave the following:

| Ranking | Paraphrase | Named |
| --- | --- | --- |
| `graph_search`, similarity only | 0.440 | 0.744 |
| `graph_search` with `names` | 0.188 | 0.839 |
| `graph_query` seeds | 0.223 | 0.633 |

What this shows:

- **Seeding improved on both kinds of query.** Semantic seeds now survive
  next to name matches.
- **Names help named queries and hurt descriptive ones.** Recall@1 on the
  named set went from 0.7 to 0.8 and recall@5 from 0.8 to 0.9. On the
  paraphrase set, names push the right answer down even at half weight:
  a node that matches a common word and is near in meaning overtakes the
  nearest one. Hence opt-in. Agents and people who know a name already
  write one, and the parameter description says when to use it.
- **The sets are small** and written by the implementer, as in
  `code-embeddings.md`: treat this as a smoke test. Similarity-only MRR
  moved by 0.007 between two runs on the same corpus, so differences of
  that size are noise.

## Consequences

- `graph_query` results change for most questions, because their seeds
  change. Seed scores are now relative (the best is 1), not absolute name
  or cosine scores.
- **Possible next steps, none measured yet:**
  - Choosing `names` automatically when a query contains an identifier
    (camel case, `::`, `.`, `_`).
  - A trigram list for typos (`fuzzy-matching.md`).
  - A lexical list over stored bodies (`source-on-server.md`, step 5).
- **The vector scan stays HNSW** (`vector-index-strategy.md`). The
  tie-break makes the order stable for one index. A rebuilt index can still
  return a slightly different candidate set, as before.
