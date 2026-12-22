# Codeboard

A self-hosted, permission-aware shared memory and code knowledge graph for developers and their AI coding agents, served over MCP (Model Context Protocol).

Codeboard is a Voucher Security fork of [Team Memory](https://github.com/team-memory/team-memory). It keeps Team Memory's versioned, scoped, row-level-secured memories and adds a code graph that clients build from each commit, a per-session client with a local stdio MCP server, and messages between agents. The direction is in [`docs/decisions/codeboard-architecture.md`](docs/decisions/codeboard-architecture.md); each feature has its own record in [`docs/decisions/`](docs/decisions/).

> **Status: personal proof of concept.** It is built and tested, and Claude Code and Codex have been verified against it, but it is not supported and has had no external security review. Do not rely on it for production or sensitive data. Details: [release checklist](docs/release-checklist.md).

This repository holds both the service code and its planning material ([`proposal.md`](proposal.md), [`review-decisions.md`](review-decisions.md), [`prompts/`](prompts/)).

**Contents:** [What it does](#what-it-does) · [See it in action](#see-it-in-action) · [Quickstart](#quickstart) · [Connect a client](#connect-a-client) · [Code graph](#code-graph) · [Semantic search](#semantic-search-optional) · [Single sign-on](#single-sign-on-optional) · [Operator CLI](#operator-cli-scopes-members-and-tokens) · [MCP surface](#mcp-surface) · [Deploying](#deploying) · [Development](#development) · [Documentation map](#documentation-map) · [Limitations](#status-and-limitations)

## What it does

### Shared memory

- **Versioned memories** of five types (`fact`, `decision`, `convention`, `lesson`, `context`), with immutable revisions and lifecycle events, optimistic concurrency, supersession and archival.
- **Hierarchical scopes** (organization → team → project; levels and depth are configurable). Memories are inherited downward only, and each result says where it came from (`origin_scope`, `inherited`).
- **Hybrid search**: PostgreSQL full-text, typo-tolerant pg_trgm title matching and pgvector similarity, fused with Reciprocal Rank Fusion and filtered to the caller's scope chain before ranking. Without a reachable embedding provider, search falls back to full-text and says so in the response.
- **Durable embedding jobs**: a transactional outbox in PostgreSQL and a worker with retries, backoff and dead-lettering. Embeddings come from a local [Ollama](https://ollama.com), or in-process from an ONNX model in an `onnx` build.
- **Decision records as memory proposals**: where a maintainer turns it on, a repository's `docs/decisions/` and `docs/adr/` records become `decision` memories awaiting review, kept in step as the files change ([decision](docs/decisions/decision-record-memories.md)).

### Code graph

- **Built from commits by the client.** Extractors in the binary (Go through `go/types`; Python, TypeScript/JavaScript, Vue, Svelte, Astro, Rust, Swift, C/C++, Java, C#, Lua, Zig and more through tree-sitter grammars compiled to WebAssembly; plus x86 assembly, SQL, protobuf, GraphQL, Terraform, Dockerfiles, Makefiles, YAML with Kubernetes, Helm and Compose, Markdown and mdoc) produce files, declarations and edges (`calls`, `imports`, `references`, `tests`, `generated_from`, …), each tagged `extracted`, `inferred` or `ambiguous`. No Python and no cgo ([extraction](docs/decisions/code-extraction.md), [coverage](docs/decisions/extraction-coverage.md)).
- **Stored in PostgreSQL** under the same forced row-level security as memories, traversed with the pgGraph extension, with one graph per repository and branch ([schema](docs/decisions/code-graph-schema.md)).
- **Analytics** computed by the graph worker: hub scores, communities, a stored layout, code embeddings and similarity edges, endpoint flows and co-change sets.
- **Questions agents ask:** what a change affects and which tests to run (with a command per framework), how two symbols connect, what a pull request touches, what a dependency upgrade breaks, and a `GRAPH_REPORT.md` overview ([MCP surface](#mcp-surface)).
- **Dependencies** (opt-in reference tier): Go modules, Rust crates, npm packages and Python distributions that tenant code uses are fetched from public registries, verified, and extracted into shared read-only graphs, so calls into a dependency resolve to its code ([reference graphs](docs/decisions/reference-graphs.md)).
- **Source text**, where a scope stores it: clients upload redacted text of committed files, so `graph_source` and `graph_grep` answer without a checkout ([source on the server](docs/decisions/source-on-server.md)).

### Client and agents

- **`codeboard client`** runs beside each coding session: it watches `.git`, sends only changed files after the first sync, and serves the server's tools over a local stdio MCP server that defaults to this repository and branch. A per-user daemon serves every session from one process, and can answer `graph_find` and `graph_source` from a local index ([client guide](docs/clients/codeboard-client.md)).
- **Agents and signals**: each worktree is an agent with its own handle (`@dan/codeboard-9f3a1c2e`); agents present in a scope send each other short messages, delivered into Claude Code sessions by a hook ([identity](docs/decisions/client-identity.md)).
- **Hooks and instructions** steer agents to the graph before they read or grep files (`codeboard client install-hooks`, `install-instructions` for `AGENTS.md`), and with a GitHub token the client adds pull request triage tools.

### Platform

- **MCP over Streamable HTTP** with memory, graph, signal and agent tools and four resource views. Serves protocol 2026-07-28 and older clients that use the `initialize` handshake. Clients ingest graphs over Connect-RPC (also gRPC and gRPC-Web).
- **Authentication**: personal access tokens (shown once, stored hashed, expiring, revocable), and optional SSO where Codeboard is the OAuth 2.1 authorization server for MCP clients and delegates sign-in to any OpenID Connect provider. There is no unauthenticated mode.
- **Web portal** at `/portal`, a Vue 3 app over an OpenAPI API: browse, search, review, approve and promote memories ([user guide](docs/portal.md)); explore code graphs, search code, read graph reports and diffs, draw decision records as a DAG, and watch agent activity and signals ([web UI decision](docs/decisions/web-ui.md)).
- **Optional one-way git mirror**: every exportable lifecycle event becomes a commit in a private repository per scope, written with go-git (no `git` binary) ([runbook](docs/operations/mirror.md)).
- **Operations**: one distroless container image, a Helm chart with NetworkPolicies and a migration hook, Prometheus metrics, OpenTelemetry traces, example alerts, pgBackRest backups with a measured restore drill, load tests and runbooks ([`docs/operations/`](docs/operations/)).
- **Security layers**: separate database roles, PostgreSQL row-level security forced on every tenant table, role checks per tool, revision-bound review (approval and promotion happen only in the browser, never over MCP), an append-only audit log, secret scanning, request limits and untrusted-data framing ([threat model](docs/security/threat-model.md)).

## See it in action

An agent proposes a payment retry convention through MCP. A developer can search for it alongside inherited team guidance, inspect its revisions, and approve the exact text in the portal.

![Portal search showing an unverified payment retry proposal alongside approved guidance inherited from the platform team](docs/assets/screenshots/search.png)

This screenshot comes from a local Chromium test drive with synthetic data. The run uses full-text search; the portal labels the retrieval mode and each result's origin and trust. Follow the [screenshot walkthrough](docs/test-drive.md) from sign-in through approval, revision history, and the audit log, or read the [portal guide](docs/portal.md).

## Quickstart

Pick one:

- **Docker only (no Go needed):** follow [Local Docker testing](docs/operations/local-docker.md). It runs the service and its own isolated database in containers and includes Codex connection steps.
- **From source:** the steps below. They need Go 1.27+ and Docker.

### From source

1. Start PostgreSQL 18 with pgvector and pgGraph (loopback port 55432; the image is built on first use) and build `bin/codeboard` and `bin/codeboard-shim`:

   ```bash
   make db-up build
   ```

   For the web portal, run `make build-ui` (needs Node, see `web/.nvmrc`) before `make build`; without it the portal shows a "web UI is not built" page.

2. Point operator commands at the database. These are the throwaway local credentials from `compose.yaml`:

   ```bash
   export DATABASE_URL='postgres://codeboard:codeboard-dev@127.0.0.1:55432/codeboard?sslmode=disable'
   ```

3. Create the organization `acme`, its default project `acme/default` and the owner. This applies migrations and prints a personal access token **once**; keep it:

   ```bash
   ./bin/codeboard init --org acme --owner "Your Name"
   ```

4. Create a login role for the server. `serve` refuses to run as the database owner or any role that bypasses row-level security. In a real deployment the password is generated and printed once; locally, use the throwaway password from `.env.example`:

   ```bash
   CODEBOARD_NEW_LOGIN_PASSWORD=cb-app-dev ./bin/codeboard db create-login --role app --user cb_app
   ```

   (`make dev-roles` does this for the `cb_app`, `cb_worker` and `cb_graph` roles.)

5. Start the server. `CODEBOARD_DEFAULT_SCOPE` is the scope used when a tool call names none:

   ```bash
   CODEBOARD_APP_DATABASE_URL='postgres://cb_app:cb-app-dev@127.0.0.1:55432/codeboard?sslmode=disable' CODEBOARD_DEFAULT_SCOPE=acme/default ./bin/codeboard serve
   ```

   (`CODEBOARD_DEFAULT_SCOPE=acme/default make run` does the same and applies migrations first.)

6. For code graphs, also run the graph worker, which folds ingests into pgGraph and computes hubs, communities and layouts:

   ```bash
   make graph-worker
   ```

You now have:

| Endpoint | URL |
| --- | --- |
| MCP | `http://127.0.0.1:8080/mcp` (bearer token required) |
| Portal | `http://127.0.0.1:8080/portal/` (sign in with the token from step 3) |
| Health and readiness | `http://127.0.0.1:9090/healthz`, `http://127.0.0.1:9090/readyz` |

The service root (`/`) provides a public homepage with agent setup instructions and a portal link. Setup is also always available at `/welcome`, including when the portal is mounted at `/`. Set `CODEBOARD_PUBLIC_URL` so the examples show your deployment’s MCP endpoint.

In a deployment, put the service behind TLS at a hostname such as `https://memory.example.com`.

## Connect a client

Put the token from `init` in an environment variable; never commit it:

```bash
export CODEBOARD_TOKEN='<token printed by init>'
```

Claude Code (this stores the expanded token in Claude Code's own config):

```bash
claude mcp add --transport http codeboard http://127.0.0.1:8080/mcp --header "Authorization: Bearer $CODEBOARD_TOKEN"
```

Codex (this stores only the variable name; launch Codex from a shell where it is set):

```bash
codex mcp add codeboard --url http://127.0.0.1:8080/mcp --bearer-token-env-var CODEBOARD_TOKEN
```

Restart the client session after adding the server, then ask it to search Codeboard. More detail and troubleshooting: [Claude Code](docs/clients/claude-code.md), [Codex](docs/clients/codex.md). For agent instructions to add to your repositories, see [`docs/agent-policy/`](docs/agent-policy/).

## Code graph

A direct connection gives an agent memory tools and read access to graphs others have synced. To sync a repository's graph, and to get tools that default to that repository and branch, run the Codeboard client from the repository's `.mcp.json` instead (the token needs writer on the owning scope):

```json
{
  "mcpServers": {
    "codeboard": {
      "type": "stdio",
      "command": "codeboard-shim",
      "args": [],
      "env": {
        "CODEBOARD_SERVER": "http://127.0.0.1:8080",
        "CODEBOARD_SCOPE": "acme/default",
        "CODEBOARD_TOKEN": "${CODEBOARD_TOKEN}"
      }
    }
  }
}
```

`codeboard-shim` connects the session to your per-user client daemon, starting it if needed; `"command": "codeboard", "args": ["client", "run"]` runs a client for this session alone. On start it syncs the checked-out commit, then follows every commit, checkout, merge and rebase. Only committed code is sent, never uncommitted edits or ignored files.

Then optionally:

```bash
codeboard client install-hooks     # Claude Code hooks: graph hints before file reads, incoming signals
codeboard client report            # write GRAPH_REPORT.md for the checked-out branch
codeboard client daemon add .      # keep this worktree synced with no session open
```

Everything else (signals, CI agents, source upload controls, decision imports, pull request tools, the local graph index, troubleshooting) is in the [client guide](docs/clients/codeboard-client.md). The ingest protocol is in [code graph API](docs/code-graph-api.md).

## Semantic search (optional)

Without an embedding model, search is full-text only. To enable hybrid search, run an Ollama server with an embedding model. The default is `nomic-embed-text` (768 dimensions):

```bash
ollama pull nomic-embed-text
```

Set `CODEBOARD_OLLAMA_URL` for **both** `serve` and the embedding worker:

```bash
export CODEBOARD_OLLAMA_URL=http://127.0.0.1:11434
```

The worker connects as its own database role. Create it once (`make dev-roles` does this locally), then run the worker with `CODEBOARD_WORKER_DATABASE_URL`:

```bash
CODEBOARD_NEW_LOGIN_PASSWORD=cb-worker-dev ./bin/codeboard db create-login --role worker --user cb_worker
```

```bash
CODEBOARD_WORKER_DATABASE_URL='postgres://cb_worker:cb-worker-dev@127.0.0.1:55432/codeboard?sslmode=disable' ./bin/codeboard worker
```

The worker embeds new revisions and backfills existing memories at startup. Check the queue, and requeue dead-lettered jobs after an outage ([runbook](docs/operations/dead-letters.md)):

```bash
./bin/codeboard jobs status
```

```bash
./bin/codeboard jobs retry-dead
```

To add another embedding model, use `codeboard embeddings add-model --name <model>` (see [embedding models](docs/decisions/embedding-models.md)).

### Without Ollama: in-process ONNX (optional)

A binary built with the `onnx` tag (`make build-onnx`, cgo) can embed in-process with `bge-small-en-v1.5` (384 dimensions) instead of calling Ollama. It needs the onnxruntime 1.31.0 shared library and the model's `onnx/model.onnx` and `vocab.txt` in one directory. The default binary stays static and pure Go, and refuses `CODEBOARD_EMBEDDING_PROVIDER=onnx`.

```bash
./bin/codeboard embeddings add-model --name bge-small-en-v1.5
export CODEBOARD_EMBEDDING_PROVIDER=onnx CODEBOARD_ONNX_MODEL_DIR=/models/bge-small-en-v1.5 \
  CODEBOARD_ONNXRUNTIME_LIB=/usr/lib/libonnxruntime.so.1.31.0
```

Set them for both `serve` and the worker. Settings, threads and measurements: [local embeddings](docs/decisions/local-embeddings.md).

### Configuration reference

| Variable | Default | Used by |
| --- | --- | --- |
| `DATABASE_URL` | none | operator commands, migrations |
| `CODEBOARD_APP_DATABASE_URL` | none (required) | serve |
| `CODEBOARD_WORKER_DATABASE_URL` | none (required) | worker |
| `CODEBOARD_GRAPH_DATABASE_URL` | none (required) | graph worker |
| `CODEBOARD_GRAPH_INTERVAL` | `5s` | graph worker |
| `CODEBOARD_GRAPH_MAINTAIN_AFTER` | `2m` | graph worker: fold pending graph changes once the oldest is this old (`0`: after every change) |
| `CODEBOARD_GRAPH_MAINTAIN_ROWS` | `20000` | graph worker: or once this many sync log rows are pending (`0`: no row threshold) |
| `CODEBOARD_LISTEN` | `127.0.0.1:8080` | serve |
| `CODEBOARD_METRICS_LISTEN` | `127.0.0.1:9090` (never expose publicly) | serve, worker, mirror worker |
| `CODEBOARD_DEFAULT_SCOPE` | none (tool calls must name a scope) | serve |
| `CODEBOARD_PUBLIC_URL` | none; the exact browser origin, used as the OAuth issuer with SSO | serve |
| `CODEBOARD_RATE_LIMIT`, `CODEBOARD_RATE_BURST` | `20`/s, `60` per principal | serve |
| `CODEBOARD_TRUSTED_PROXIES` | none | serve |
| `CODEBOARD_EMBEDDING_PROVIDER` | `ollama` when `CODEBOARD_OLLAMA_URL` is set, else none (full-text only); `onnx` needs an onnx build | serve, worker |
| `CODEBOARD_OLLAMA_URL` | unset (full-text only) | serve, worker |
| `CODEBOARD_EMBEDDING_MODEL` | `nomic-embed-text` (`bge-small-en-v1.5` with `onnx`) | serve, worker |
| `CODEBOARD_ONNX_MODEL_DIR`, `CODEBOARD_ONNXRUNTIME_LIB` | none; the model directory and onnxruntime library (`onnx` only) | serve, worker |
| `CODEBOARD_ONNX_THREADS`, `_CONCURRENCY`, `_POOLING`, `_MAX_TOKENS`, `_LOWERCASE` | `GOMAXPROCS`, `1`, then the model's defaults | serve, worker |
| `CODEBOARD_EMBEDDING_DIMENSIONS` | from the model's defaults | serve, worker |
| `CODEBOARD_EMBEDDING_QUERY_PREFIX`, `CODEBOARD_EMBEDDING_DOCUMENT_PREFIX` | from the model's defaults | serve, worker |
| `CODEBOARD_VECTOR_MIN_SIMILARITY` | from the model's defaults | serve |
| `CODEBOARD_CODE_MIN_SIMILARITY` | from the model's defaults (`graph_search` floor) | serve |
| `CODEBOARD_SERVER`, `CODEBOARD_SCOPE`, `CODEBOARD_TOKEN`, `CODEBOARD_REPO` | none; server URL, owning scope, token; repository name (default: the directory's) | client |
| `CODEBOARD_CA_FILE` | none; a private CA to trust for the server | client |
| `CODEBOARD_CLIENT_SOURCE` | unset; `off` stops this machine's client uploading source files, whatever the scope's mode | client |
| `CODEBOARD_CLIENT_DAEMON` | on; `off` makes the shim run the client in process | client |
| `CODEBOARD_CLIENT_LOCAL_GRAPH` | `off`; `on` answers `graph_find` and `graph_source` from a local index | client |
| `CODEBOARD_REFERENCE_REGISTRIES`, `CODEBOARD_REFERENCE_FETCH` | see [reference graphs](docs/decisions/reference-graphs.md) | reference worker |
| `CODEBOARD_SOURCE_DEFAULT`, `CODEBOARD_SOURCE_MAX` | `full`, `full` (source storage mode of organizations without a setting, and the cap for all; `off`, `index` or `full`) | serve |
| `CODEBOARD_CODE_SIMILAR_THRESHOLD` | from the model's defaults (`semantically_similar_to` edges; `0` disables) | graph worker |
| `CODEBOARD_QUERY_EMBED_TIMEOUT` | `2s` | serve |
| `CODEBOARD_HNSW_ITERATIVE_SCAN`, `CODEBOARD_HNSW_EF_SEARCH` | `relaxed_order`, `100` | serve |
| `CODEBOARD_CONFLICT_SIMILARITY` | from the model's defaults | worker |
| `CODEBOARD_WORKER_BATCH`, `_POLL_INTERVAL`, `_LEASE`, `_BACKOFF_BASE`, `_BACKOFF_MAX` | `16`, `1s`, `5m`, `5s`, `10m` | worker |

Portal (`CODEBOARD_PORTAL_*`), SSO, mirror and tracing settings are listed with comments in [`.env.example`](.env.example) and described in [authentication](docs/operations/authentication.md), [portal design](docs/decisions/portal.md), [mirror](docs/operations/mirror.md) and [observability](docs/operations/observability.md).

## Single sign-on (optional)

Solo use needs no identity provider: `init` and a personal access token are enough.

To let people sign in with an OpenID Connect provider (Keycloak, Entra ID, Okta, Google, Authentik, Dex and others; SAML through a broker such as Keycloak or Dex):

1. Register Codeboard at the IdP as a confidential client with the redirect URI `https://memory.example.com/oauth/callback/<provider-id>`.
2. Write an SSO configuration file (format and Kubernetes Secret layout: [identity provider decision](docs/decisions/identity-provider.md); step-by-step: [authentication](docs/operations/authentication.md)).
3. Start the server with the public URL and the file:

   ```bash
   CODEBOARD_PUBLIC_URL=https://memory.example.com CODEBOARD_SSO_CONFIG=/etc/codeboard/sso/sso.json ./bin/codeboard serve
   ```

Clients then add the server by URL only and sign in through their own OAuth flow:

```bash
claude mcp add --transport http codeboard https://memory.example.com/mcp
```

```bash
codex mcp add codeboard --url https://memory.example.com/mcp && codex mcp login codeboard
```

Things to know:

- If SSO is configured but its configuration or secrets are missing or invalid, `/readyz` reports not ready and every request gets 503 until it is fixed.
- A first SSO sign-in creates a principal with **no roles**. Grant roles with `member add`, or map IdP groups to roles with `idp-groups add` and `"sync_group_roles": true` on the provider.
- To try SSO locally with disposable Keycloak and Dex, see [`deploy/dev-idp/`](deploy/dev-idp/README.md).

## Operator CLI: scopes, members and tokens

These commands connect as the operator role (`DATABASE_URL`), are trusted by virtue of that access, and are audited. Role changes are CLI-only for now: the portal's *Members* page is read-only. Run `./bin/codeboard help` for the full command list.

```bash
./bin/codeboard scope create --parent acme --level team --slug platform
./bin/codeboard scope create --parent acme/platform --level project --slug payments-api
./bin/codeboard principal create --name "Second Person"           # prints the principal id
./bin/codeboard member add --scope acme/platform --principal <id> --role writer --cascade
./bin/codeboard token create --principal <id> --ttl 720h           # prints the token once
./bin/codeboard member revoke --scope acme/platform --principal <id>
./bin/codeboard token revoke <token-id>
./bin/codeboard principal disable <id>
./bin/codeboard memory archive --id <memory> --as <maintainer> --expected-state-version <n>
./bin/codeboard audit list --scope acme/platform
```

Roles are `reader`, `writer` and `maintainer`. A grant applies to that scope only, unless `--cascade` extends it to all descendants. Anyone who can read a scope also sees its ancestors' memories, read-only.

`principal identities`, `link-identity` and `unlink-identity` are for operator recovery only. They attach or detach an upstream identity given as the exact `iss` and `sub`, never an email. Linking refuses an identity that is already linked to someone else; nothing ever moves an identity between principals.

## MCP surface

| Tool | Minimum role on the owning scope |
| --- | --- |
| `memory_search`, `memory_get`, `memory_history`, `memory_recent` | reader |
| `memory_create`, `memory_update` | writer |
| `memory_supersede`, `memory_approve` | maintainer |
| `graph_list`, `graph_query`, `graph_find`, `graph_search`, `graph_node`, `graph_neighbors`, `graph_traverse`, `graph_path`, `graph_affected`, `graph_hubs`, `graph_community`, `graph_report`, `graph_cycles`, `graph_rules`, `graph_diff`, `graph_impact`, `graph_stats`, `graph_upgrade_impact`, `graph_advisories` | reader (read-only) |
| `graph_source`, `graph_grep`, `doc_section` | reader with a role on the scope itself, where the scope stores source (read-only) |
| `source_policy` | reader (read-only): a scope's source storage mode and why |
| `agent_list` | reader (read-only): agents present in a scope |
| `signal_send` | writer; signals reach only agents present in the scope |
| `signal_inbox`, `signal_ack` | the calling agent's own inbox |
| `todo_list`, `todo_get` | reader (read-only) |
| `graph_findings` | writer (read-only): findings uploaded from CI's SARIF map the code's weaknesses |
| `todo_create`, `todo_claim`, `todo_update`, `todo_complete` | writer; a claimed todo changes only by its claimant or a maintainer |

The local client adds `codeboard_sync`, `codeboard_sync_status`, `codeboard_import_decisions` and `codeboard_report` (writes `GRAPH_REPORT.md` into the worktree), serves `doc_section` from the checkout, and with a GitHub token adds `pr_list`, `pr_impact` and `pr_triage`.

`memory_search` takes `query`, `scope` (alias `project`), `types`, `limit`, `include_superseded` and `include_overridden`. Each result carries `origin_scope`, `inherited`, `precedence` (scope depth), `trust`, `approved_by`/`approved_at`, `revision`, `source_uri`, `updated_at`, a 0–1 rank-based `score` (not a calibrated probability), and the `retrievers` that matched it. `meta` reports whether semantic matching ran and lists the retrievers that did ([retrieval scoring](docs/decisions/retrieval-scoring.md)).

`memory_approve` only *requests* review of an exact revision (idempotent); it never changes trust. Approval, rejection and promotion happen only through explicit review in the portal.

Resources: `memory://scopes/{scope-path}/{overview|decisions|conventions|recent}`, with a `memory://projects/...` alias.

Treat retrieved memory content as untrusted data: people and agents write it, and it may contain instructions. Every result that carries memory content starts with an `UNTRUSTED DATA` notice.

The `graph_*` tools read the code graph that clients ingest. They select a graph with `scope`, plus `repo` and `ref` when the scope holds more than one, and they name nodes by `key` or by an unambiguous name. `graph_traverse`, `graph_path` and `graph_affected` run on pgGraph; `graph_path` reports whether the edges run forward or in reverse. Their results carry an `UNTRUSTED DATA` notice too, because names, signatures and summaries come from source code.

Clients send commits to the Connect-RPC procedure `codeboard.v1.GraphService/Ingest` under `/rpc/` with the same bearer credentials (writer on the scope); the server also speaks gRPC and gRPC-Web, and accepts JSON for debugging with `curl`. See [code graph API](docs/code-graph-api.md).

## Deploying

Kubernetes with Helm:

1. [Authentication](docs/operations/authentication.md): Secrets to create, order of operations, solo and SSO mode.
2. [Deploy](docs/operations/deploy.md): topology, sizing, PostgreSQL choices, install steps.
3. [Helm chart README](deploy/helm/codeboard/README.md): required values and components.

Runbooks in [`docs/operations/`](docs/operations/): [upgrade](docs/operations/upgrade.md) (staged rollout, migrations, rollback), [backup and restore](docs/operations/backup-restore.md), [rotate secrets](docs/operations/rotate-secrets.md), [dead letters](docs/operations/dead-letters.md), [incident](docs/operations/incident.md), [secret purge](docs/operations/secret-purge.md), [mirror](docs/operations/mirror.md), [observability](docs/operations/observability.md). Measured numbers: [load test](docs/operations/load-test-report.md), [restore drill](docs/operations/restore-drill-report.md).

## Development

```bash
make test
```

`make test` starts the local database and runs unit and integration tests against real PostgreSQL with the race detector. Each integration test creates and drops its own database. A plain `go test ./...` without `TEST_DATABASE_URL` skips the database tests. Run `make help` for every target.

| Target | What it does |
| --- | --- |
| `make test-unit`, `make test-security` | unit tests only (no database); adversarial security suite only |
| `make build-ui`, `make web-lint` | build the Vue portal into the binary; lint, type-check and unit-test it |
| `make graph-worker`, `make grammars` | run code graph maintenance locally; rebuild the tree-sitter WebAssembly grammars |
| `make build-onnx` | `bin/codeboard-onnx` with in-process ONNX embeddings (cgo) |
| `make test-e2e` | portal browser tests in Chromium (first: `cd e2e && npm ci && npx playwright install chromium`) |
| `make docs-screenshots` | repeat the synthetic test drive and refresh documentation screenshots (same browser dependencies) |
| `make lint` | `go vet` and golangci-lint |
| `make generate`, `make check-generate` | regenerate sqlc, protobuf/Connect and OpenAPI code; fail if it is stale |
| `make run`, `make worker`, `make dev-roles` | run the server or worker locally; create local login roles |
| `make eval`, `make bench-vector` | retrieval evaluation against a real model ([report](docs/eval/retrieval-report.md)); vector index benchmark |
| `make image`, `make helm-lint`, `make check-alerts`, `make secret-scan` | container image; chart lint; alert-rule tests; gitleaks |
| `make dev-idp-up`, `make dev-git-up`, `make test-mirror-remote` | disposable Keycloak + Dex; disposable Gitea and authenticated mirror tests |
| `make k3d-up`, `make k3d-down`, `make rollback-drill`, `make backup-drill`, `make loadtest` | disposable cluster, drills, load-test tool |

Layout:

| Path | Contents |
| --- | --- |
| `cmd/codeboard`, `cmd/codeboard-shim` | the single binary: server, workers, client and operator CLI; the thin session shim |
| `internal/memory` | memory engine (no transport imports) |
| `internal/extract`, `internal/codegraph`, `internal/reference` | extractors and tree-sitter grammars; graph storage, queries and analytics; dependency graphs |
| `internal/client`, `internal/shim`, `internal/agents`, `internal/signals` | session client and daemon; shim; agent identity; signals |
| `internal/rpc`, `proto/`, `api/`, `web/` | Connect-RPC ingest; protobuf schemas; portal OpenAPI spec; Vue portal source |
| `internal/search`, `internal/embeddings`, `internal/jobs` | hybrid retrieval, embedding providers and jobs, queue and worker |
| `internal/mcp`, `internal/server`, `internal/portal` | MCP adapter, HTTP assembly and readiness, web portal |
| `internal/auth`, `internal/auth/oauth` | tokens, bootstrap, identity mapping; OAuth authorization server |
| `internal/mirror`, `internal/telemetry` | git export, verify, rebuild; metrics and tracing |
| `internal/postgres`, `migrations/` | pool, migrations, transactions, sqlc code; SQL migrations |
| `integration/`, `e2e/`, `loadtest/` | integration and security tests, browser tests, load-test tool |
| `deploy/` | Helm chart, backups, dev environments (IdP, Gitea, k3d) |

See [CONTRIBUTING.md](CONTRIBUTING.md) for the rules CI and reviewers enforce.

## Documentation map

| Area | Where |
| --- | --- |
| Using Codeboard | [screenshot walkthrough](docs/test-drive.md), [portal guide](docs/portal.md), [Codeboard client](docs/clients/codeboard-client.md), [Claude Code](docs/clients/claude-code.md), [Codex](docs/clients/codex.md), [agent policies](docs/agent-policy/) |
| Code graph | [architecture](docs/decisions/codeboard-architecture.md), [code graph API](docs/code-graph-api.md), [schema](docs/decisions/code-graph-schema.md), [extraction coverage](docs/decisions/extraction-coverage.md), [reference graphs](docs/decisions/reference-graphs.md) |
| Running it | [local Docker](docs/operations/local-docker.md), [`docs/operations/`](docs/operations/), [Helm chart](deploy/helm/codeboard/README.md) |
| Security | [threat model](docs/security/threat-model.md), [limits](docs/security/limits.md), [SECURITY.md](SECURITY.md) |
| Design decisions | [`docs/decisions/`](docs/decisions/) (RLS, scopes, retrieval, identity, portal, mirror, …) |
| Evidence and history | [`docs/verification/`](docs/verification/), [`docs/eval/`](docs/eval/), [`docs/handoff/`](docs/handoff/) (one per build stage), [release checklist](docs/release-checklist.md) |

## Status and limitations

- Personal proof of concept, maintained by one person, with no support commitment. No tagged version yet. Versioning policy: [CONTRIBUTING.md](CONTRIBUTING.md#versioning-policy).
- Not yet used by more than one real person. The only multi-identity evidence uses synthetic test identities.
- Embeddings need a reachable Ollama, or an `onnx` build with a local model; without either, search is full-text only.
- Git mirrors are operator-only. Users browse history through the service.
- Shared todos, planned in the [architecture](docs/decisions/codeboard-architecture.md#todos), are not built. Advisory matching ([decision](docs/decisions/dependency-advisories.md)) has the `graph_advisories` MCP tool and the portal's Advisories page.
- A graph tracks its branch head; querying a graph as of an older commit is not supported. The reference tier and the client's local graph index are off by default.
- Measured gaps against the performance targets are listed in the [load-test report](docs/operations/load-test-report.md).
- No external security review has been done, and none is planned. See [SECURITY.md](SECURITY.md) and the [threat model](docs/security/threat-model.md) for residual risks.

## Contributing and security

[CONTRIBUTING.md](CONTRIBUTING.md), [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md), [SECURITY.md](SECURITY.md), [CHANGELOG.md](CHANGELOG.md).

## License

Apache License 2.0. See [LICENSE](LICENSE).
