# Decision: feature parity with graphify

Status: proposed, 2026-11-26; updated 2026-11-27 (three times) and 2026-11-29. Compared against
graphify's `v8` branch (README, `ARCHITECTURE.md`, `docs/how-it-works.md`
and `graphify/serve.py`, read 2026-11-26). graphify (`Graphify-Labs/graphify`, Apache-2.0) is the
reference model for the code graph (`codeboard-architecture.md`). This
records where Codeboard matches it and where it falls short. Which file
types to extract, and in what order, is `extraction-coverage.md`.

graphify's `BENCHMARKS.md` (v8, last updated 2026-07-05, read 2026-11-29)
does not contain the 71.5x fewer tokens on a 52-file corpus figure quoted
elsewhere; its source is unchecked. Its code benchmark has a coding agent
answer six graded questions about ERPNext (about 1M lines) with and
without one graphify tool. With graphify the agent covers 82.0% of the gold
key facts. A grep-and-read baseline covers 70.8%. The run uses about 140K
tokens per query, and the document does not say how tokens were counted
or how many runs were made. Codeboard has no comparable measurement yet;
`token-benchmark.md` plans one.

## At parity or ahead

| Area | graphify | Codeboard |
| --- | --- | --- |
| Graph model | Files, symbols, rationale; `EXTRACTED` / `INFERRED` / `AMBIGUOUS` with a confidence score | Same model; `extracted` / `inferred` / `ambiguous`, confidence 0-100 |
| Go | Name-matching heuristics; calls are inferred | `go/types`: calls, embedding and method sets are `extracted`; calls through interfaces reach their implementations (`indirect_call`) |
| Dispatch in other languages | Name matching | Interface, protocol, trait and base methods reach each subtype's method, and calling a type calls its constructor, in Python, TypeScript, Java, C#, Rust, Swift and C++; Rust and Swift calls on typed locals resolve through the stated type |
| Links across a system | Not attempted | RPC (protobuf, connect, gRPC, D-Bus), HTTP, OpenAPI and GraphQL callers to handlers; ORM models and SQL in code to tables; Prometheus and OpenTelemetry metrics to alerts and dashboards; viper keys, environment variables and cobra commands to the code, files and docs that use them; Kubernetes, CRD, Helm and kustomize resources to each other and to Go; generated files to their sources; tests to what they test and to their fixtures; routes to the middleware they are served through, and through it to request metrics (`extraction-coverage.md`); `graph_affected` and `graph_impact` list the alerts and panels on metrics code records, and an alert's tests (`code-graph-monitors.md`) |
| Co-change | None | Files that change together are linked from history, across merged branches |
| Communities | Leiden (graspologic, Louvain fallback); labels partly from an LLM | Leiden in Go, deterministic; labels need no model (`code-graph-communities.md`) |
| Hubs ("god nodes") | `god_nodes`, by degree | `graph_hubs`, by `hub_score` (PageRank over dependency edges) or `by_degree`, leaving out test and generated code |
| Report | `GRAPH_REPORT.md`: key concepts, surprising connections, suggested questions | `graph_report` (MCP, JSON or Markdown): stats, hubs, largest communities, surprising connections, suggested questions with the tool call for each; a portal page and a `GRAPH_REPORT.md` download; `codeboard client report` writes the file, and syncs keep it current where `.codeboard/config` asks (`code-graph-report.md`) |
| Visualization and export | `graph.html`; GraphML, Cypher, Obsidian, wiki, SVG, canvas | Portal graph view (sigma.js) from a community overview down to neighbourhoods and paths, and the whole graph at a layout the worker stores, with a table view; GraphML, Cypher, node-link JSON, Obsidian, SVG, JSON Canvas and wiki exports (`web-ui.md`, `code-graph-layout.md`) |
| MCP queries | `query_graph`, `get_node`, `get_neighbors`, `shortest_path`, `affected`, `get_community`, `god_nodes`, `graph_stats`, `get_section` | `graph_query` (token-budgeted, BFS or DFS), `graph_traverse`, `graph_node`, `graph_neighbors`, `graph_path`, `graph_affected` (with the affected test cases and the commands that run them), `graph_community`, `graph_hubs`, `graph_stats`, `doc_section`, plus `graph_find`, `graph_list`, `graph_grep`, `graph_source`, `graph_cycles`, `graph_diff` and `graph_impact` |
| Pull requests | None | `pr_list`, `pr_impact` and `pr_triage` in the client, `graph_impact` on the server (`pr-impact.md`) |
| Semantic search | None | `graph_search` over symbol embeddings (`code-embeddings.md`) |
| Incremental updates | SHA-256 file cache, `graphify watch`, git hooks | Client watches `.git` and sends per-commit diffs, with conflict handling (`client.md`), from one per-user daemon serving every session (`client-daemon.md`) |
| Deployment | One user, local `graphify-out/` | Multi-tenant server with forced RLS, one graph per branch, shared memory; scopes in `full` mode store source on the server and `off` scopes send none (`source-on-server.md`; built except body embeddings, hunk-level pull request impact and `index` uploads) |

## Gaps

Roughly in order of size.

1. **Language breadth.** Codeboard extracts Go, Python,
   TypeScript/JavaScript, Rust, Swift, C, C++, Java, Kotlin, C#, Zig, Lua,
   Bash, Vue, Svelte, Astro,
   Go assembly, x86 assembly (NASM, MASM), Markdown, HTML, CSS, SCSS, SQL,
   Prisma, GraphQL, Terraform, Protocol Buffers, ASN.1, CUE, Rego, Cedar,
   JSON, XML (with SVG and draw.io), Graphviz, Mermaid, Make, Kconfig,
   CMake, Just, Dockerfiles, environment files and YAML (OpenAPI, Actions,
   Compose, Kubernetes, kustomize, Helm), plus mdoc manual pages and
   package manifests and lockfiles. `extraction-coverage.md` still
   plans raster images, Perl, PowerShell and PDF, in that order (PDF waits
   on choosing a library). Kotlin is extracted, resolved with Java in
   one pass, with its routes, requests, rpc links and kotest tests, and
   Gradle builds are read; R and Julia come next (planned 2026-11-29). Unplanned from graphify's list: Ruby, PHP,
   Elixir, OCaml, Dart, Solidity, COBOL and others. Ruby, PHP and Dart
   are what RPC linking still lists as blocked.
2. **Meaning from non-code files.** graphify sends documents, PDFs and
   images to an LLM, and transcribes video and audio locally
   (faster-whisper). Codeboard extracts structure only (headings, links,
   diagram nodes, image dimensions), with no model, because document
   bodies count as source (`extraction-coverage.md`). That is deliberate;
   the gap is depth of meaning, not a bug. Source on the server
   (`source-on-server.md`) is now built for `full` scopes, so a
   model-backed pass over document bodies is possible there. Body
   embeddings and sending Markdown and PDF section bodies are still open.
3. **Measured savings.** graphify publishes a benchmark; Codeboard has a
   retrieval evaluation for memory (`docs/eval/retrieval-report.md`) but
   nothing that measures what the code graph saves an agent in tokens or
   gains in answer quality. `token-benchmark.md` plans one.

Closed since the first comparison: outputs (the portal's report, graph
view with the whole graph at a stored layout, and diff and impact views;
GraphML, Cypher, node-link JSON, Obsidian, SVG, JSON Canvas and wiki
exports; `GRAPH_REPORT.md` written into the repository by `codeboard
client report` and by syncs where `.codeboard/config` asks; `web-ui.md`,
`code-graph-layout.md`, `code-graph-report.md`), agent integration
beyond Claude Code (`codeboard client install-instructions` writes a
section into
`AGENTS.md` for the assistants that read it; `agent-hooks.md`),
hyperedges (endpoint flows and change sets; `code-graph-groups.md`), hub
scores (PageRank over dependency edges; `code-graph-communities.md`),
analytics (surprising connections and
suggested questions in `graph_report`, `graph_cycles`, `graph_diff`;
`code-graph-cycles-and-diff.md`), query ergonomics (`graph_query`;
`code-graph-query.md`), pull requests (`pr-impact.md`), Claude Code
hooks (`agent-hooks.md`), `get_section` (`doc_section`; `doc-section.md`)
and `semantically_similar_to` edges, from nearest neighbours over symbol
embeddings rather than an LLM (`code-graph-similarity.md`). Beyond
graphify, `graph_path` also finds paths that turn once
(`code-graph-paths.md`).

## Order

Languages follow `extraction-coverage.md`. For the other gaps:

1. ~~A keyword-seeded `graph_query` with a token budget.~~ Done.
2. ~~Import cycles and graph diffs.~~ Done.
3. ~~Pull request impact and Claude Code hooks.~~ Done.
4. ~~A portal graph view (`web-ui.md`).~~ Done, with exports, a whole-graph
   view and `GRAPH_REPORT.md` in the repository.
5. ~~Instructions for other assistants, hub scores and hyperedges.~~ Done.
6. A token and answer-quality benchmark against a grep-and-read baseline
   and graphify (`token-benchmark.md`).
