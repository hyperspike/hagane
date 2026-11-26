# Changelog

All notable changes are recorded here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses [Semantic Versioning](https://semver.org/) once a first version is tagged (see `CONTRIBUTING.md`).

## [Unreleased]

### Changed
- Security linting: gosec runs as part of golangci-lint (`.golangci.yml`; also `make gosec`), and checkov scans the Dockerfiles, GitHub Actions workflows and rendered Helm chart (`.checkov.yaml`, `make checkov`, and in CI). Each skipped rule records why. `make lint` now fails when golangci-lint is missing instead of skipping it. The Helm test Pod and the mirror verify CronJob now set resource requests and limits.
- Forked from Team Memory as Codeboard: module path `vouchersecurity.com/codeboard`, binary `codeboard`, `CODEBOARD_*` environment variables, `codeboard_*` database roles, `cb_*` SQL functions, `Codeboard-*` mirror commit trailers and Helm chart `deploy/helm/codeboard`. Existing Team Memory databases and mirrors are not compatible with these names.

### Added
- Markdown documents in the code graph (`internal/extract/markdown`, goldmark): a file node and a `section` node per heading, keyed by GitHub anchor (`docs/a.md::usage`) and nested with `contains`, with each section's first paragraph as its summary (no section bodies leave the client). Links and images become `references` edges to files, sections and GitHub line anchors (`file.go#L40` resolves to the declaration spanning that line); code spans such as `extract.Extractor` or `internal/codegraph/validate.go` link to matching symbols and paths, `inferred` or `ambiguous` when matched by name. A new cross-language pass in `extract.Extract` (`extract.Link`, `extract.Linker`) resolves these references against every extractor's nodes, and gives link targets no extractor handles (images, `.proto`, `LICENSE`) a bare file node so their edges are kept. On this repository: 97 documents, 716 sections, 652 reference edges. The extractor version is now `codeboard/3`, so clients send a full extraction once. Plan for C, C++, Bash, Perl, HTML, CSS, Protocol Buffers, ASN.1, OpenAPI, JSON, XML, PDF and images in `docs/decisions/extraction-coverage.md`.
- Code graph communities: the graph worker partitions each graph with Leiden (`internal/codegraph/leiden.go`, written in Go, deterministic, with edges weighted by confidence) after every ingest, filling `code_nodes.community`. Community numbers are kept across recomputations where possible, and only changed nodes are written. New read-only MCP tool `graph_community` lists the largest communities, each with a model-free label, size, files and most-connected members, or shows one community (by number or by node) with its members and the communities it links to. About 2 s for a 195,000-node graph. See `docs/decisions/code-graph-communities.md`.
- Semantic search over code graph symbols: MCP tool `graph_search` finds functions, methods and types by what they do. The embedding worker embeds each non-file node's kind, qualified name, signature, doc comment and path (no source code) into `code_node_embeddings` (migration `00014`, forced RLS, composite key to the node, per-model HNSW index, cascade on delete). Each ingest enqueues an `embed_code` job per enabled model; jobs re-embed only nodes whose text changed and hand off to continuations past 2,000 nodes; the worker backfills graphs at startup. The embedding worker gets read-only access to node text and graph versions. `CODEBOARD_CODE_MIN_SIMILARITY` (defaults: 0.65 bge-small-en-v1.5, 0.60 nomic-embed-text). Evaluation on this repository (`TestCodeSearchEval`): recall@5 0.833 with bge-small, 0.667 with nomic. Adversarial tests in `integration/security/codeembed_test.go`; design and the trade-offs of embedding source bodies in `docs/decisions/code-embeddings.md`.
- In-process ONNX embedding provider (build tag `onnx`, `make build-onnx`, `make test-onnx`): semantic search without Ollama, with `bge-small-en-v1.5` (384 dimensions) through onnxruntime 1.31.0 and a pure-Go WordPiece tokenizer checked token for token against Hugging Face's. `CODEBOARD_EMBEDDING_PROVIDER=ollama|onnx` and `CODEBOARD_ONNX_*` settings; the default binary stays static and pure Go. On the evaluation set, hybrid recall@5 0.964 and MRR 0.894 at its 0.60 floor, with about 8 ms per query embedding. See `docs/decisions/local-embeddings.md`.
- Codeboard client (`codeboard client run|sync|watch|mcp`, `internal/client`): watches `.git` and sends each commit's code graph, extracted from the commit's git tree and diffed against the last ingest, with conflict handling that never overwrites a newer graph; serves a local stdio MCP server that forwards to the server and defaults scope, repo and branch. Incremental ingests from a different extractor version now get a conflict naming the graph's extractor. See `docs/clients/codeboard-client.md` and `docs/decisions/client.md`.
- Trigram title retriever for memory search: a third RRF retriever (`trigram`) matches query terms against current-revision titles with `pg_trgm`, so misspelled or fragmentary queries still find memories. It is skipped for websearch-operator queries, and tied title scores share a rank. New `meta.retrievers` lists the retrievers that ran; `meta.mode` values are unchanged. New `trigram` evaluation mode; an unknown search mode is now a validation error. Scores are lower when three retrievers run. Isolation and plan tests in `integration/security/titlesearch_test.go`.
- Python, TypeScript/JavaScript and Rust code extractors (`internal/extract/{python,typescript,rust}`), run by `codeboard graph extract` and the client alongside Go:
  - Parsing uses tree-sitter grammars compiled to WebAssembly and run by wazero (`internal/extract/treesitter`), so the binary stays static with no cgo. Modules import nothing from the host. `make grammars` rebuilds them reproducibly from pinned sources.
  - The Python grammar is patched for 3.15's PEP 810 lazy imports.
  - Imports resolve across the corpus: Python packages and relative imports; TypeScript extension and index rules, tsconfig `paths`/`baseUrl`, workspace packages, re-exports and CommonJS `require`; Rust module trees from Cargo targets and `mod` declarations, `crate::`/`super::`/`self::`, `use` trees and other workspace crates.
  - Calls on receivers of unknown type are matched by unique method name and marked `inferred` or `ambiguous`.
  - The extractor version is now `codeboard/2`, so clients send a full extraction once.
  - The binary grows by 7.8 MB.
  - See `docs/decisions/tree-sitter-runtime.md` (including a cgo vs WebAssembly benchmark) and `docs/decisions/code-extraction.md`.
- Go code extractor (`internal/extract/golang`, `codeboard graph extract`): builds a repository's code graph locally from `go/parser` and `go/types` with exact call, reference, embedding and method resolution, conservative `implements` edges, rationale comments, package-based keys and a fixed build context so every client produces identical output. See `docs/decisions/code-extraction.md`.
- Trigram fuzzy symbol search (migration `00013`, `pg_trgm`): `codegraph.Service.FuzzyFindNodes` and query `FuzzyFindCodeNodes` match node names and qualified names despite typos and fragments, within one graph. No trigram index: under forced RLS the app role cannot use one, so the `graph_id` btree bounds the scan, and a plan test guards it. `FindNodes` and the `graph_find` MCP tool fall back to these matches, marked with a 0–1 `similarity`, when exact, prefix and substring matching find nothing. Design and measurements in `docs/decisions/fuzzy-matching.md`.
- Code graph ingest RPC `codeboard.v1.GraphService/Ingest` under `/rpc/` (Connect-RPC, connect-go v2; Connect, gRPC and gRPC-Web protocols; bearer auth, rate limiting and body limits as HTTP middleware ahead of decompression; gzip; 64 MiB decoded limit; per-principal rate limit with a `RetryInfo` detail; `ABORTED` with an `IngestConflict` detail naming the current head on a stale base). Schema in `proto/codeboard/v1/`, generated code in `internal/rpc/gen/` (`make generate`, `make buf-lint`, `make buf-breaking`), docs in `docs/code-graph-api.md`, adversarial tests including gzip bombs in `integration/security/rpc_test.go`. It replaces the unreleased `POST /api/v1/graph/ingest`. The Helm ingress routes `/rpc`. Also read-only MCP tools `graph_list`, `graph_find`, `graph_node`, `graph_neighbors`, `graph_traverse`, `graph_path`, `graph_affected`, `graph_hubs` and `graph_stats`, with untrusted-data notices.
- Code graph maintenance worker (`codeboard graph worker`, `make graph-worker`) and its `codeboard_graph` database role (migration `00012`): refreshes node degrees of changed graphs and runs pgGraph maintenance after ingests. The role is a pgGraph administrator, so an event trigger stops it creating objects in schema `graph`; the embedding worker loses its code graph access. `codeboard db create-login --role graph`, `CODEBOARD_GRAPH_DATABASE_URL`, `CODEBOARD_GRAPH_INTERVAL`. Not yet in the Helm chart.
- Code graph ingest service (`internal/codegraph`): applies a commit's changed files to a branch graph in one RLS-bound transaction, with optimistic head checks, stable node ids across commits, per-file edge replacement, unresolved-edge counting, credential redaction in node text, an ingest log and audit events. 
- Code graph schema (migrations `00010`, `00011`): repositories, branch-head graphs, an append-only ingest log, nodes and directed edges with opaque UUID keys and forced RLS, registered with pgGraph for traversal and shortest paths. Adversarial tests in `integration/security/codegraph_test.go`; design in `docs/decisions/code-graph-schema.md`.
- PostgreSQL 18.7 + pgvector 0.8.7 + pgGraph 1.2.1 database image (`deploy/postgres/Dockerfile`, `make db-image`), used by `compose.yaml`, `compose.local.yaml` and CI, with data in a new `pgdata18` volume mounted at `/var/lib/postgresql` (the PostgreSQL 18 image layout), and migration `00009` creating the `graph` extension. Creating the extension needs a superuser; see `docs/operations/deploy.md`.
- Client identity decision (`docs/decisions/client-identity.md`): principals keep scope permissions. Agents (one per worktree on a machine, or per CI pipeline) and sessions (one per client process) get server-issued ids. Agents also get `@person/agent-serial` handles with an 8-hex fingerprint, and their own credentials, which keep inboxes private even between one person's agents. Stale agents are refused, sessions stay live for 5 minutes after their last call, retirement is 90 days pending measurements, and CI uses service tokens with enrolled or ephemeral agents. Not implemented yet.
- Client transport decision (`docs/decisions/client-transport.md`): Connect-RPC with protobuf schemas under `/rpc/` for graph ingest and a resumable signal stream, on the existing mux and auth chain; no gossip, and mDNS only as an opt-in development aid. Graph ingest is implemented; the signal stream is not.
- Codeboard architecture decision (`docs/decisions/codeboard-architecture.md`) and project-level `.mcp.json` for the gopls MCP server.
- Sequenced search performance implementation prompts (`prompts/08`–`11`) for provider reliability and measurement, query embedding caching, overlapping keyword retrieval, and a query-provider circuit breaker. Enhancements are planned, not implemented.
- Experience loop roadmap (`docs/roadmap/experience-loop/`): a proposal and staged build prompts for session capture, curator proposals, skills, CLI and wiki views, and standards-api integration, all behind the existing scope, RLS and approval guarantees. Nothing is implemented yet.
- Stash added to the landscape review.
- Screenshot walkthrough of a synthetic MCP and portal test drive, illustrated README and portal guide, and `make docs-screenshots` to regenerate captures against a disposable test database.
- Per-revision MCP client attribution, OAuth application and PAT audit references, and a maintainer audit page with actor, client, action, outcome, target, and date filters.
- Branded public homepage with agent setup instructions for Codex and Claude Code, deployment-aware authentication guidance, and portal links.

### Changed
- Refreshed portal and OAuth consent styling with responsive layouts and shared branding.

### Fixed
- `serve` no longer logs "statement outside a transaction on the app pool" at startup with embeddings enabled: the embedding model check (`embeddings.CheckRegistered`) now runs in a read-only transaction, so it passes the app pool's TxGuard. Present since stage 02, with Ollama too.
- The retrieval evaluation's approval fixture sets `approvals.scope_id`, which has been required since migration `00003`; `make eval` failed before any model ran.
- `make test` no longer fails intermittently with a duplicate `cb_test_*` role: `internal/testdb` took its role-creation advisory lock in each test's own database, where it never conflicted with other test packages, and now takes it in `TEST_DATABASE_URL`'s shared database.
- Client attribution now falls back to the HTTP `User-Agent` (labelled "HTTP user agent") when an MCP client sends no `clientInfo`, which stateless serving otherwise loses for 2025-11-25 clients.
- Helm ingress now routes the public homepage and welcome page assets, using an exact root route to avoid exposing operational endpoints.
- Search now preserves the Include overridden checkbox after submitting filters.
- Release workflow: the image is now also tagged with the version without the `v` (for example `0.1.1`), which is the tag the Helm chart deploys by default.
- Release workflow: the image is built with `VERSION`, so `codeboard version` reports the release instead of `0.0.0-dev`.
- Release workflow: the image is built for `linux/amd64` and `linux/arm64` (0.1.0 was amd64 only).

## [0.1.0] - 2026-10-23

First tagged release of a personal proof of concept. Built in stages; see `docs/handoff/` for what each stage delivered.

### Known issues
- The chart's default image tag, `0.1.0`, was not published; install with `--set image.tag=v0.1.0`. The image reports version `0.0.0-dev` and is amd64 only. Fixed in the next release.

### Security
- Built with Go 1.27.3, which fixes GO-2026-6809 in `crypto/x509`.

### Changed
- Positioned as a personal proof of concept: no external security review or real-project pilot is planned (README, SECURITY.md, release checklist).
- README reorganized; setup docs corrected against the code.

### Added
- Per-revision MCP client attribution, OAuth application and PAT audit references, and a maintainer audit page with actor, client, action, outcome, target, and date filters.
- Isolated local Docker app/database stack and reproducible setup, Codex connection, testing and shutdown instructions.
- Helm chart schema, icon and metadata; tag-triggered release workflow for the image and chart.
- CONTRIBUTING, CODE_OF_CONDUCT, SECURITY, NOTICE, issue and PR templates, client setup docs, release checklist (stage 07).
- Memory engine with immutable revisions, hierarchical scopes and downward-only inheritance (stage 01).
- Hybrid full-text and vector retrieval with durable embedding jobs (stage 02).
- OAuth 2.1 authorization-server facade with upstream OIDC, plus personal access tokens (stage 03).
- Row-level security, revision-bound review and promotion, audit log (stage 04).
- Web portal for browsing, searching, reviewing and promoting memories (stage 05).
- One-way git mirror, Helm chart, pgBackRest backups, metrics and tracing, runbooks (stage 06).
