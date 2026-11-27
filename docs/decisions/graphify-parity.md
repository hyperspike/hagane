# Decision: feature parity with graphify

Status: proposed, 2026-11-26. Compared against graphify's `v8` branch
(README, `ARCHITECTURE.md`, `docs/how-it-works.md` and `graphify/serve.py`,
read 2026-11-26). graphify (`Graphify-Labs/graphify`, Apache-2.0) is the
reference model for the code graph (`codeboard-architecture.md`). This
records where Codeboard matches it and where it falls short. Which file
types to extract, and in what order, is `extraction-coverage.md`.

graphify's benchmark claims (for example 71.5x fewer tokens on a 52-file
corpus) come from its `BENCHMARKS.md`, which was not checked.

## At parity or ahead

| Area | graphify | Codeboard |
| --- | --- | --- |
| Graph model | Files, symbols, rationale; `EXTRACTED` / `INFERRED` / `AMBIGUOUS` with a confidence score | Same model; `extracted` / `inferred` / `ambiguous`, confidence 0-100 |
| Go | Name-matching heuristics; calls are inferred | `go/types`: calls, embedding and method sets are `extracted` |
| Communities | Leiden (graspologic, Louvain fallback); labels partly from an LLM | Leiden in Go, deterministic; labels need no model (`code-graph-communities.md`) |
| Hubs ("god nodes") | `god_nodes` | `graph_hubs`, by degree (`hub_score` is still `NULL`) |
| Report | `GRAPH_REPORT.md`: key concepts, surprising connections, suggested questions | `graph_report` (MCP, JSON or Markdown): stats, hubs, largest communities, surprising connections, suggested questions with the tool call for each |
| MCP queries | `query_graph`, `get_node`, `get_neighbors`, `shortest_path`, `affected`, `get_community`, `god_nodes`, `graph_stats` | `graph_traverse`, `graph_node`, `graph_neighbors`, `graph_path`, `graph_affected`, `graph_community`, `graph_hubs`, `graph_stats`, plus `graph_find` and `graph_list` |
| Semantic search | None | `graph_search` over symbol embeddings (`code-embeddings.md`) |
| Incremental updates | SHA-256 file cache, `graphify watch`, git hooks | Client watches `.git` and sends per-commit diffs, with conflict handling (`client.md`) |
| Deployment | One user, local `graphify-out/` | Multi-tenant server with forced RLS, one graph per branch, shared memory; source stays on the client unless a scope stores it (`source-on-server.md`, accepted, not yet built) |

## Gaps

Roughly in order of size.

1. **Language breadth.** Codeboard extracts Go, Python,
   TypeScript/JavaScript, Rust, Swift, C, C++, Markdown, HTML, CSS, SQL,
   Terraform, Protocol Buffers, ASN.1 and YAML (OpenAPI, Actions, Compose,
   Kubernetes). `extraction-coverage.md` plans Bash, Perl, JSON,
   XML, PDF, images, Java, C#, Lua, Vue, Zig and PowerShell, with
   their status. Still unplanned from graphify's list: Kotlin, Ruby, PHP,
   Elixir, OCaml, Julia, R, Dart, Svelte, Solidity, COBOL and others.
2. **Meaning from non-code files.** graphify sends documents, PDFs and
   images to an LLM, and transcribes video and audio locally
   (faster-whisper). Codeboard extracts structure only (headings, links,
   image dimensions), with no model, because document bodies count as
   source (`extraction-coverage.md`). That is deliberate; the gap is depth
   of meaning, not a bug.
3. **Analytics.** Surprising connections and suggested questions are in
   `graph_report`. Import cycles are `graph_cycles`. Graph diffs are
   `graph_diff`: between two branches, or between two commits of one
   branch from the change log each ingest records
   (`code-graph-cycles-and-diff.md`).
4. **Outputs.** `graph_report` is an MCP response, not a file in the
   repository. There is no graph visualization in the portal and no export
   (GraphML, Cypher, Obsidian, wiki, SVG, canvas).
5. **Query ergonomics.** Done: `graph_query` seeds a best-first walk from
   a question's terms (and semantic matches) and stops at a token budget,
   with a hub percentile and document demotion, as graphify's
   `query_graph` does (`code-graph-query.md`), and `mode: "dfs"` follows
   chains depth-first like graphify's DFS mode.
6. **Pull requests.** Done: the client's `pr_list`, `pr_impact` and
   `pr_triage` read pull requests from GitHub's API, and the
   server's `graph_impact` adds dependents, the tests among them and
   communities touched, by declaration when the branch is synced
   (`pr-impact.md`).
7. **Agent integration.** Done for Claude Code: `codeboard client
   hook-guard` nudges an agent toward the graph before Read, Glob, Grep
   and shell searches, with graphify's budget and an optional strict mode,
   and `codeboard client install-hooks` writes it (`agent-hooks.md`).
   graphify also installs instructions or hooks for more than 20 other
   assistants; Codeboard does not yet.
8. **Smaller items.**
   - Done: `get_section` is the client's `doc_section`, which reads the
     section from the working tree, since the server holds no section
     text (`doc-section.md`).
   - Hyperedges (relations among three or more nodes).
   - Done: `semantically_similar_to` edges, from nearest neighbours over
     symbol embeddings rather than an LLM (`code-graph-similarity.md`).

## Order

Languages follow `extraction-coverage.md`. For the other gaps:

1. ~~A keyword-seeded `graph_query` with a token budget (gap 5).~~ Done.
2. ~~Import cycles and graph diffs (gap 3).~~ Done.
3. A portal graph view (gap 4).
4. Pull request impact (gap 6) and agent hooks (gap 7).
