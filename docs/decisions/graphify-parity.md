# Decision: feature parity with graphify

Status: proposed, 2026-11-26; updated 2026-11-27. Compared against
graphify's `v8` branch (README, `ARCHITECTURE.md`, `docs/how-it-works.md`
and `graphify/serve.py`, read 2026-11-26). graphify (`Graphify-Labs/graphify`, Apache-2.0) is the
reference model for the code graph (`codeboard-architecture.md`). This
records where Codeboard matches it and where it falls short. Which file
types to extract, and in what order, is `extraction-coverage.md`.

graphify's benchmark claims (for example 71.5x fewer tokens on a 52-file
corpus) come from its `BENCHMARKS.md`, which was not checked.

## At parity or ahead

| Area | graphify | Codeboard |
| --- | --- | --- |
| Graph model | Files, symbols, rationale; `EXTRACTED` / `INFERRED` / `AMBIGUOUS` with a confidence score | Same model; `extracted` / `inferred` / `ambiguous`, confidence 0-100 |
| Go | Name-matching heuristics; calls are inferred | `go/types`: calls, embedding and method sets are `extracted`; calls through interfaces reach their implementations (`indirect_call`) |
| Dispatch in other languages | Name matching | Interface, protocol, trait and base methods reach each subtype's method, and calling a type calls its constructor, in Python, TypeScript, Java, C#, Rust, Swift and C++; Rust and Swift calls on typed locals resolve through the stated type |
| Links across a system | Not attempted | RPC (protobuf, connect, gRPC, D-Bus), HTTP, OpenAPI and GraphQL callers to handlers; ORM models and SQL in code to tables; Prometheus and OpenTelemetry metrics to alerts and dashboards; viper keys, environment variables and cobra commands to the code, files and docs that use them; Kubernetes, CRD, Helm and kustomize resources to each other and to Go; generated files to their sources; tests to what they test and to their fixtures; routes to the middleware they are served through, and through it to request metrics (`extraction-coverage.md`) |
| Co-change | None | Files that change together are linked from history, across merged branches |
| Communities | Leiden (graspologic, Louvain fallback); labels partly from an LLM | Leiden in Go, deterministic; labels need no model (`code-graph-communities.md`) |
| Hubs ("god nodes") | `god_nodes` | `graph_hubs`, by degree, leaving out test and generated code (`hub_score` is still `NULL`) |
| Report | `GRAPH_REPORT.md`: key concepts, surprising connections, suggested questions | `graph_report` (MCP, JSON or Markdown): stats, hubs, largest communities, surprising connections, suggested questions with the tool call for each |
| MCP queries | `query_graph`, `get_node`, `get_neighbors`, `shortest_path`, `affected`, `get_community`, `god_nodes`, `graph_stats`, `get_section` | `graph_query` (token-budgeted, BFS or DFS), `graph_traverse`, `graph_node`, `graph_neighbors`, `graph_path`, `graph_affected` (with the affected test cases and the commands that run them), `graph_community`, `graph_hubs`, `graph_stats`, `doc_section`, plus `graph_find`, `graph_list`, `graph_grep`, `graph_source`, `graph_cycles`, `graph_diff` and `graph_impact` |
| Pull requests | None | `pr_list`, `pr_impact` and `pr_triage` in the client, `graph_impact` on the server (`pr-impact.md`) |
| Semantic search | None | `graph_search` over symbol embeddings (`code-embeddings.md`) |
| Incremental updates | SHA-256 file cache, `graphify watch`, git hooks | Client watches `.git` and sends per-commit diffs, with conflict handling (`client.md`), from one per-user daemon serving every session (`client-daemon.md`) |
| Deployment | One user, local `graphify-out/` | Multi-tenant server with forced RLS, one graph per branch, shared memory; source stays on the client unless a scope stores it (`source-on-server.md`, accepted, not yet built) |

## Gaps

Roughly in order of size.

1. **Language breadth.** Codeboard extracts Go, Python,
   TypeScript/JavaScript, Rust, Swift, C, C++, Java, C#, Bash, Vue, Go
   assembly, x86 assembly (NASM, MASM), Markdown, HTML, CSS, SCSS, SQL,
   Prisma, GraphQL, Terraform, Protocol Buffers, ASN.1, CUE, Rego, Cedar,
   JSON, XML (with SVG and draw.io), Graphviz, Mermaid, Make, Kconfig,
   CMake, Just, Dockerfiles, environment files and YAML (OpenAPI, Actions,
   Compose, Kubernetes, kustomize, Helm). `extraction-coverage.md` still
   plans Perl, Lua, Zig, PowerShell, PDF and raster images. Unplanned
   from graphify's list: Kotlin, Ruby, PHP, Elixir, OCaml, Julia, R,
   Dart, Svelte, Solidity, COBOL and others.
2. **Meaning from non-code files.** graphify sends documents, PDFs and
   images to an LLM, and transcribes video and audio locally
   (faster-whisper). Codeboard extracts structure only (headings, links,
   diagram nodes, image dimensions), with no model, because document
   bodies count as source (`extraction-coverage.md`). That is deliberate;
   the gap is depth of meaning, not a bug. Storing source on the server
   (`source-on-server.md`) is accepted but not built.
3. **Outputs.** `graph_report` is an MCP response, not a file in the
   repository. There is no graph visualization in the portal
   (`web-ui.md` is proposed; nothing is built) and no export (GraphML,
   Cypher, Obsidian, wiki, SVG, canvas).
4. **Agent integration beyond Claude Code.** `codeboard client
   hook-guard` nudges Claude Code toward the graph before Read, Glob, Grep
   and shell searches, with graphify's budget and an optional strict mode,
   and `codeboard client install-hooks` writes it (`agent-hooks.md`).
   graphify also installs instructions or hooks for more than 20 other
   assistants; Codeboard does not yet.
5. **Smaller items.**
   - Hyperedges (relations among three or more nodes).
   - `hub_score` is never computed; hubs rank by degree alone.

Closed since the first comparison: analytics (surprising connections and
suggested questions in `graph_report`, `graph_cycles`, `graph_diff`;
`code-graph-cycles-and-diff.md`), query ergonomics (`graph_query`;
`code-graph-query.md`), pull requests (`pr-impact.md`), Claude Code
hooks (`agent-hooks.md`), `get_section` (`doc_section`; `doc-section.md`)
and `semantically_similar_to` edges, from nearest neighbours over symbol
embeddings rather than an LLM (`code-graph-similarity.md`).

## Order

Languages follow `extraction-coverage.md`. For the other gaps:

1. ~~A keyword-seeded `graph_query` with a token budget.~~ Done.
2. ~~Import cycles and graph diffs.~~ Done.
3. ~~Pull request impact and Claude Code hooks.~~ Done.
4. A portal graph view (gap 3; `web-ui.md`).
5. Hooks or instructions for other assistants (gap 4).
