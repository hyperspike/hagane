# Decision: feature parity with graphify

Status: proposed, 2026-11-26. Compared against graphify's `v8` branch
(README, `ARCHITECTURE.md`, `docs/how-it-works.md` and `graphify/serve.py`,
read 2026-11-26). graphify (`Graphify-Labs/graphify`, Apache-2.0) is the
reference model for the code graph (`codeboard-architecture.md`). This
records where Codeboard matches it, where it falls short, and the languages
to add beyond `extraction-coverage.md`.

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
| Deployment | One user, local `graphify-out/` | Multi-tenant server with forced RLS, one graph per branch, shared memory; source never leaves the client |

## Gaps

Roughly in order of size.

1. **Language breadth: 7 against about 40.** Codeboard extracts Go, Python,
   TypeScript/JavaScript, Rust, Markdown, HTML and CSS.
   `extraction-coverage.md` plans C, C++, Bash, Perl, Protocol Buffers,
   ASN.1, OpenAPI, JSON, XML, PDF and images. This record adds Java, C#,
   Swift, SQL, Terraform and YAML (below). Still unplanned from graphify's
   list: Kotlin, Ruby, PHP, Lua, Zig, Elixir, OCaml, Julia, R, Dart, Vue,
   Svelte, Solidity, PowerShell, COBOL and others.
2. **Meaning from non-code files.** graphify sends documents, PDFs and
   images to an LLM, and transcribes video and audio locally
   (faster-whisper). Codeboard extracts structure only (headings, links,
   image dimensions), with no model, because document bodies count as
   source (`extraction-coverage.md`). That is deliberate; the gap is depth
   of meaning, not a bug.
3. **Analytics.** Surprising connections and suggested questions are in
   `graph_report`. Not started:
   - Import cycles (`find_import_cycles`).
   - Graph diff between two ingests (`graph_diff`).
   Both fit the graph worker, after communities.
4. **Outputs.** `graph_report` is an MCP response, not a file in the
   repository. There is no graph visualization in the portal and no export
   (GraphML, Cypher, Obsidian, wiki, SVG, canvas).
5. **Query ergonomics.** graphify's `query_graph` seeds a BFS or DFS from
   keywords and stops at a token budget, with `exclude_hubs_percentile` and
   `demote_docs`. Codeboard's `graph_traverse` starts from one node and is
   bounded by depth.
6. **Pull requests.** graphify has `list_prs`, `get_pr_impact` and
   `triage_prs` (CI and review state plus graph impact). Codeboard has none.
7. **Agent integration.** graphify ships Claude Code PreToolUse hooks that
   nudge an agent to query the graph before Read, Glob or Grep (optionally
   denying repeats), and installers for more than 20 assistants. Codeboard
   has its MCP proxy and `AGENTS.md`.
8. **Smaller items.**
   - `get_section` returns a Markdown section's text. Codeboard does not
     send section bodies (above).
   - Hyperedges (relations among three or more nodes).
   - A `semantically_similar_to` relation. `graph_search` covers the query
     side.

## Additional languages

These join the plan in `extraction-coverage.md` and follow its
constraints: a static `CGO_ENABLED=0` client, deterministic output, no
source bodies on the server, and no schema change. Each gets its own
section there when it is designed in detail.

| Type | Files | Parser | Language |
| --- | --- | --- | --- |
| Java | `.java` | tree-sitter-java (WebAssembly) | `java` |
| C# | `.cs` | tree-sitter-c-sharp | `csharp` |
| Swift | `.swift` | tree-sitter-swift (community, `alex-pinkus`) | `swift` |
| SQL | `.sql` | tree-sitter-sql (community, `DerekStride`) | `sql` |
| Terraform | `.tf`, `.tfvars` | `hashicorp/hcl/v2` `hclsyntax` (pure Go) | `terraform` |
| YAML | `.yaml`, `.yml` (recognised kinds) | `go.yaml.in/yaml/v3` nodes | `yaml` |

- **Java:** `package`, `class`, `interface`, `enum`, `record`, `method`,
  `field`. Keys use the package (`com.shop.Cart.add`), as Go's do, because
  Java's package and directory agree by convention. `import` and
  `extends` / `implements` resolve by fully qualified name (`extracted`);
  wildcard imports and same-package names by lookup in the package.
- **C#:** `namespace`, `class`, `struct`, `interface`, `enum`, `record`,
  `method`, `property`. Namespaces do not follow directories, so keys are
  file-based (`src/Cart.cs::Shop.Cart.Add`). `using` plus the project's
  namespaces resolve types; `partial` classes merge by qualified name with a
  `defines`-style edge per part. `.csproj` `ProjectReference` is already
  planned under XML.
- **Swift:** `class`, `struct`, `enum`, `protocol`, `extension`, `func`,
  `var`. Modules come from `Package.swift` targets; `extension` members
  attach to the extended type (`method`), and protocol conformance is
  `implements`. The grammar is a community one, so the grammar-quality
  caveat for Perl applies.
- **SQL:** `table`, `view`, `column`, `index`, `function` and `trigger`
  nodes from DDL, keyed by schema-qualified name inside the file
  (`migrations/00010_code_graph.sql::public.code_nodes`). `REFERENCES` (foreign
  keys) are `references` edges column to column; `ALTER TABLE` in a later
  migration attaches to the table from the first. The dialect is
  PostgreSQL first. Queries in `.sql` files (sqlc's `-- name:` blocks) are
  `query` nodes with `references` to the tables they read and write.
- **Terraform:** `resource`, `data`, `module`, `variable`, `output` and
  `local` nodes (`infra/main.tf::aws_s3_bucket.logs`). Expressions
  referencing them are `references` (`extracted`, because HCL references
  are static). A local `module` `source` is `imports` to the module
  directory's files; `file()` and `templatefile()` with literal paths are
  `references`.
- **YAML:** only recognised kinds get more than a file node, as for JSON:
  - **GitHub Actions** (`.github/workflows/*`): `job` and `step` nodes;
    `uses: ./path` is `imports`; `needs` is a `references` edge between
    jobs.
  - **Compose:** `service` nodes; `build.context` / `dockerfile` reference
    the Dockerfile; `depends_on` links services.
  - **Kubernetes manifests and Helm values:** one node per object
    (`kind/name`), with `references` for ConfigMap, Secret and
    ServiceAccount names used by workloads.
  - OpenAPI stays in its own extractor (`extraction-coverage.md`).
  - Any other YAML file gets a file node, so links into it resolve.

## Cross-language linking

The linking pass in `extract.Extract` (`link.go`) already resolves paths,
fragments and code spans across extractors. The new languages add links
that cross from configuration and schemas into code:

- **SQL ↔ code.** sqlc query nodes link to the Go functions sqlc generates
  for them (`GetPrincipal` → `internal/postgres/db::Queries.GetPrincipal`),
  `extracted` by sqlc's naming rule. Table names inside SQL string
  literals in other languages are `references` to the table, `inferred`.
- **Generated code ↔ schema.** The same rule shape covers protobuf services
  to connect-go handlers (an open question in `extraction-coverage.md`) and
  OpenAPI operations to handlers.
- **Environment variables.** An `env` node per variable name
  (`CODEBOARD_OLLAMA_URL`), linking where code reads it (`os.Getenv`,
  `process.env`, `std::env::var`), where deployment sets it (Helm
  templates, Compose, Actions `env:`), and where documentation names it.
  This connects a setting from its docs to the code that reads it.
- **Infrastructure ↔ code.** Compose and Kubernetes objects reference the
  Dockerfiles and images they build or run; Actions steps that run a
  repository script (`run: ./scripts/x.sh`) reference it, as Bash does.
- **Terraform ↔ Helm and Kubernetes.** A `helm_release` with a local
  `chart` path references the chart's `Chart.yaml`.
- Resolution strength follows `extraction-coverage.md`: exact paths and
  naming rules are `extracted`; matches by name are `inferred` (60) or
  `ambiguous` (25).

## Order

1. YAML and the environment-variable links: small, and they connect this
   repository's deployment to its code.
2. SQL with the sqlc link, then Terraform.
3. Java and C#, then Swift.
4. A keyword-seeded `graph_query` with a token budget, and import cycles
   and graph diffs in the worker.
5. A portal graph view.

## Open questions

- **hcl/v2 is MPL-2.0.** File-level copyleft is compatible with shipping an
  Apache-2.0 binary, but it is the first MPL dependency; confirm before
  adding it.
- **SQL dialects.** tree-sitter-sql is permissive across dialects; how much
  PostgreSQL-specific DDL (policies, `CREATE EXTENSION`, `DO` blocks) it
  parses needs measuring on `migrations/`.
- **Swift grammar quality** on modern Swift (macros, result builders).
