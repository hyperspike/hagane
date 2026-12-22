# Decision: graph_query, a question answered within a token budget

Status: accepted, 2026-11-26. Code: `internal/codegraph/graphquery.go`. MCP
tool: `graph_query`.

graphify's `query_graph` seeds a walk from a question's keywords and stops
at a token budget. Codeboard's other graph tools each start from one known
node (`graph_traverse`, `graph_node`) or return a flat list (`graph_find`,
`graph_search`). `graph_query` covers the step before: "how does ingest
validate edges?" with no key in hand.

## Decisions

- **Seeds.**
  - **Terms:** the question's words of three or more letters, lower case,
    without stop words, at most 8. Words may keep `_ . : /` inside them,
    so `graph_ingest` and `internal/codegraph/validate.go` stay whole.
  - **Stemming:** a light suffix strip (`labelled` becomes `label`,
    `enforced` becomes `enforc`), used for prefix and substring matching.
    The exact match still uses the word.
  - **Name matches:** up to 4 per term, by the `graph_find` rules, merged
    into one list: nodes more terms matched first, then exact before
    prefix before substring.
  - **Semantic matches:** when an embedding provider is configured, the 8
    nearest symbols. If the query cannot be embedded, name matches alone
    seed it.
  - **Fusion** (2026-11-28, `code-search-fusion.md`): Reciprocal Rank
    Fusion of the two lists, the name list at half weight, ties broken by
    degree and then key. A seed's score is its fused score over the best
    seed's, so the best seed scores 1. This replaced adding name scores
    (exact 1, prefix 0.8, substring 0.6, +0.1 per further term) to cosine
    similarities, which let substring matches of common words crowd out
    the semantic seeds.
  - The best 16 seeds are kept.
- **Expansion is best-first** from the seeds, in both directions, up to
  `depth` hops (default 2, max 4), along `edge_kinds` if given.
  - A node reached over an edge scores its parent's score × 0.5 × (0.5 +
    0.5 × confidence / 100). `contains` and `method` edges score a further
    0.7, because they say where a declaration is, not what it does.
  - **Scored half:**
    - documents (Markdown, HTML, CSS), unless `include_docs`;
    - test and generated code;
    - file and package nodes that are not seeds.
  - **Listed but not expanded:**
    - non-seed nodes above the `hub_percentile` of degree (default 99);
    - non-seed file and package nodes.

    So a widely imported package or a generated `Queries` struct does not
    pull in the whole graph.
- **`mode: "dfs"`** walks depth-first instead, as graphify's DFS mode does.
  - It starts from the best seed and follows each chain to full depth
    before the next. At each node, outgoing neighbours come before incoming
    ones, and better-scoring before worse, so a call chain reads top-down.
  - Scores, the hub and container rule and the budget are unchanged. Nodes
    are listed in walk order, not by score.
  - It answers "how does A reach B" questions, where best-first spreads
    across every neighbour of the seeds. graphify's `bfs` is accepted as a
    name for the default.
- **The budget** (default 2,000 tokens, 200 to 8,000) is estimated at four
  bytes a token.
  - Nodes may use 65% of it, best first.
  - The rest is for the edges among them, best-ranked ends first.
    `contains` and `method` edges are left out, since keys and files
    already show them.
  - `capped` says the budget, not the depth, ended the walk.
- **Snippets** (`snippets: true`; `source-on-server.md`, step 6).
  - Where the scope stores source in full, the result quotes the stored,
    redacted source of its best declarations after the node lines, under
    `source:`, each headed by its key and `file:start-end`. `snippets`
    counts them.
  - **Budget:** nodes may use 40% instead of 65%, snippets up to 40%, and
    the edges what is left, including what the snippets did not use.
    One node takes at most half the snippet share; a longer one is cut
    with a line naming the lines left out and the `graph_source` call
    that returns them. A snippet is not started in less than 160 bytes.
  - **Which nodes:** in result order (score, or walk order in `dfs`),
    leaving out files, packages, and any node whose lines overlap one
    already quoted (a method of a quoted type, or the type of a quoted
    method).
  - **Consistency:** the text is read in the query's transaction, so it
    agrees with the lines the result lists.
  - **Refusals are not errors**, as for `include_source`: where the mode is
    not `full`, the node share stays 65% and `source_note` says why; where
    files cannot be read (inherited access, never uploaded), the nodes
    from them go unquoted and `source_note` counts them.
  - **Off by default** until measured: it trades nodes and edges for
    text, and whether that answers questions in fewer calls is not yet
    shown.
- **Text, not structure.**
  - The result is one compact text block: a line per node (key, kind,
    `file:line`, signature) and a line per edge. Heuristic edges carry
    their provenance and confidence.
  - The seeds come back with the term that matched each.
  - Returning nodes and edges as JSON as well would double the tokens the
    budget is meant to bound.
- **No match is not an error.** The result says so and points to
  `graph_find` and `graph_search`. A query with no searchable words, and
  no embedding provider, is a validation error.

## Measured

On this repository (about 6,000 nodes and 30,000 edges), with a budget of
700 tokens, each query took 30 to 85 ms and returned 14 to 16 nodes and
12 or 13 edges. "Where are rate limits enforced" returned:

- `ratelimit::Limiter.Allow`;
- the OAuth server's `limit` middleware calling it;
- `server::New` building limiters from `Options.RatePerSecond`.

## Consequences

- **Generated code still competes for seeds.** sqlc's parameter structs
  match many words. Marking generated files when extracting
  (`ast.IsGenerated` for Go) would let the query score them down.
- **One query per expanded node.** That is fine for budgets of a few
  thousand tokens. Larger budgets would want batched neighbour queries.
