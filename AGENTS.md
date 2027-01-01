# AGENTS.md

Guide for coding agents working in **Hagane** (`github.com/hyperspike/hagane`), the Hyperspike forge.

## Table of Contents

- [Overview & Core Principles](#overview--core-principles)
- [Repository Layout](#repository-layout)
- [Prerequisites & Workspace Notes](#prerequisites--workspace-notes)
- [Common Commands](#common-commands)
- [API-First Workflow & Spec Conventions](#api-first-workflow--spec-conventions)
- [Code Generation Map](#code-generation-map)
- [Backend Architecture & HTTP Mounts](#backend-architecture--http-mounts)
- [Database, Migrations & Authorization](#database-migrations--authorization)
- [Frontend (SPA) Conventions](#frontend-spa-conventions)
- [Testing Conventions](#testing-conventions)
- [Security & Guardrails](#security--guardrails)
- [Further Documentation](#further-documentation)

## Overview & Core Principles

Hagane is a Go software delivery platform built as the system of record and policy enforcement point for repositories, issues, pull requests, reviews, Actions, identity, permissions, merge queues, code graph intelligence, OCI packages, and audit.

- **New code only.** Forgejo v17/v19 is a reference for behaviour, scope, and visual look—never a base to fork. Copy no code, CSS, templates, or locale files from Forgejo.
- **API-first.** The OpenAPI 3.0 spec (`spec/`) and `spec/permissions.yaml` are the source of truth. They generate the Go server, Go client, SPA types, authorization/audit metadata table, and MCP tools.
- **Storage on `gitdb`.** Hagane has no local git repositories and never shells out to a `git` binary. All git reads, diffs, blame, merges, edits, and conflicts go through `gitdb`'s public gRPC API (`github.com/hyperspike/gitdb/api`).
- **PostgreSQL only, with RLS.** Queries use `sqlc` and migrations use `goose`. Tenancy (`enterprise > org > repo`) and authorization are enforced in PostgreSQL via row-level security (RLS) using the same permission function as the API.
- **First-class bots, agents, and enterprise controls.** Every operation declares its permission, surface, agent policy, and (on writes) audit event.
- **Single embedded SPA.** `web/` is a Vue 3 + Vite TypeScript app built into `web/dist` and embedded into the `hagane` binary.

## Repository Layout

| Path | Purpose |
|---|---|
| `cmd/hagane/` | Main server & operator CLI (`migrate`, `serve`, `registry`, `registry-forget`, `registry-jwks`, `rotate-signing-key`, `sync-gitdb-users`, `idp`, `enterprise-owner`, `local-account`, `ip-allowlist`, `scim-token`, `secrets`). |
| `cmd/hags/`, `cmd/hagsd/` | The `hags` CLI and its daemon. |
| `cmd/hagane-reviewer/`, `cmd/hagane-licence/` | The reviewer agent's binary and the licence-key tool. |
| `cmd/specgen/` | Validates spec conventions, checks policy diffs (`-base`), and generates `internal/specmeta` and `mcp/tools.json`. |
| `cmd/codeboard/`, `cmd/codeboard-shim/` | Code graph daemon and shim binaries (moved into Hagane from Codeboard). |
| `spec/` | OpenAPI 3.0 spec split by domain (`paths/`, `components/`, `openapi.yaml`) and `permissions.yaml` (catalogue, roles, scopes). |
| `dist/openapi.yaml` | Committed Redocly bundle; baseline for `make breaking` and `make policy`. |
| `internal/api/` | Generated `oapi-codegen` strict `net/http` server interfaces, models, and embedded spec. |
| `client/` | Generated `oapi-codegen` Go client (`client/client.gen.go`). |
| `internal/specmeta/` | Generated per-operation permission, resource kind, surface, agent mode, audit event, and flattened roles/scopes. |
| `mcp/` | Generated `mcp/tools.json` embedded by `internal/mcpgw`. |
| `internal/server/` | Core HTTP server, spec-driven middleware, handlers, workers (pushes, auto-merge, merge queue, housekeeping), and conformance tests. |
| `internal/store/` | `goose` migrations (`migrations/`), `sqlc` queries (`queries/`), generated `db/`, request transaction helper (`store.go`), and `pgtest/`. |
| `internal/authz/` | `gitdb` `AuthzProvider` (`gitdb.authz.v1`) and policy hook (`gitdb.hook.v1`). |
| `internal/gitdb/` | `server.Git` implementation over `gitdb`'s gRPC APIs. |
| `internal/actions/` | Actions runner protocol (`proto/runner/v1`), workflow engine, vendored `jobparser`, artifacts, cache, OIDC tokens, and housekeeping. |
| `internal/codeboard/` | Code graph engine (separate `migrations/`, `postgres/queries/`, `postgres/db/`, `extract/`, `analyze/`, `rpc/gen/`). |
| `internal/giteacompat/` | Compatibility API at `/compat/gitea/api/v1` for Renovate, Argo CD, Flux, and `forgejo-release`. Calls native API in-process. |
| `internal/mcpgw/` | Thin MCP gateway (`/mcp`): forwards each tool call as one `/api/v1` request with the caller's token. |
| `internal/login/`, `internal/scim/`, `internal/issuer/`, `internal/spiffe/` | OIDC/SAML login and local accounts' passkey sign-in, SCIM 2.0 provisioning, Hagane ES256 token issuer (`/.well-known/`), and SPIFFE JWT-SVID verification. |
| `internal/rules/`, `internal/codeowners/`, `internal/signing/`, `internal/secretscan/` | Layered rulesets engine, CODEOWNERS matching, SSH/OpenPGP commit verification, and secret scanning helpers. |
| `internal/webhook/`, `internal/importer/`, `internal/search/`, `internal/searchidx/` | Webhooks (Hagane/GitHub/Gitea formats), GitHub importer, search backends, and distributed Bleve issue index. |
| `internal/secrets/`, `internal/blobstore/`, `internal/egress/`, `internal/clientip/`, `internal/tracing/` | Secret sealing (OpenBao Transit / key file), S3/file blobs, egress SSRF guards, trusted proxy client IP parsing, and OpenTelemetry. |
| `internal/fixture/` | Development and test seed data (`make serve -fixture`). |
| `proto/` | Protobuf definitions for Actions runner protocol, Codeboard RPC (`proto/codeboard`), and search index (`proto/searchindex`). |
| `web/` | Vue 3 + Vite SPA (`src/`, `tokens.json`, `scripts/gen.mjs`, `web.go` embed + CSP). |
| `tools/` | Separate Go module (`tools/go.mod`) for heavy build tools (`sqlc`, `buf`, `protoc-gen-go`, `protoc-gen-connect-go`). |
| `third_party/actionlint/` | Local replacement for `github.com/rhysd/actionlint`. |
| `deploy/` | Docker Compose demo stack, `graph-postgres` image (pgvector + pgGraph), and Prometheus alert rules. |
| `docs/` | Architecture (`README.md`), `roadmap.md`, `design/`, `guides/`, `research/`, and `spikes/`. |

## Prerequisites & Workspace Notes

- **Go 1.27.5** (`go.mod` and `tools/go.mod`). Run heavy tools via `go tool -modfile=tools/go.mod <tool>` (or `make generate`).
- **Sibling `../gitdb` checkout required.** `go.mod` has local `replace` directives for both `github.com/hyperspike/gitdb` and `github.com/hyperspike/gitdb/api` pointing to `../gitdb`.
- **Node + npm.** `.npmrc` sets `ignore-scripts=true`, `save-exact=true`, and `min-release-age=7`. Install dependencies with `npm ci --ignore-scripts` (handled by `make`).
- **Docker** is used for the tests' shared PostgreSQL (`make test-db`), `make dev-db`, `make graph-db`, `make demo`, and `make check-alerts`. Set `HAGANE_TEST_DATABASE_URL` to use an existing PostgreSQL server instead of Docker.

## Common Commands

Run `make help` for the full list. Key targets:

```sh
make all              # lint -> generate -> test -> web-check
make lint             # Redocly lint spec/openapi.yaml (using redocly.yaml rules)
make bundle           # Bundle spec/ into dist/openapi.yaml
make generate         # Run specgen, oapi-codegen (server+client), openapi-typescript, web/scripts/gen.mjs, sqlc, buf
make check-generated  # Run generate and fail if committed generated outputs differ
make test             # Run go test on the shared make test-db PostgreSQL, one run per machine at a time (TEST_PKGS, TEST_ARGS)
make test-pg          # Run go test ./... across PostgreSQL 17 and 18
make test-graph       # Start hagane-graph-pg and run codeboard tests with -race
make web-check        # vue-tsc, strict tsc on schema.d.ts, node --test, and HTML-insertion check
make web              # Build SPA into web/dist
make web-dev          # Start Vite dev server on :5173 proxying to :8080 (HAGANE_DEV_SESSION=sess-alice)
make dev-db           # Start PostgreSQL 18 on 127.0.0.1:54329 and run migrations
make serve            # Start dev-db and run hagane serve (seeds fixture on first run)
make build            # Build web/dist, bin/hagane, bin/codeboard, and bin/codeboard-shim
make build-onnx       # Build bin/hagane with CGO + onnx tag for in-process embeddings
make breaking         # oasdiff breaking-change check against dist/openapi.yaml on BASE_REF (default: main)
make proto-breaking   # buf breaking check against BASE_REF (default: main)
make policy           # specgen -base check: fails if permissions, agent modes, audit, roles, or scopes loosened
make runners          # Build forgejo-runner and gitea-runner into bin/runners for TestRealRunners
make demo             # Docker Compose stack on :8090 (EMBEDDINGS=1 adds Ollama)
```

## API-First Workflow & Spec Conventions

When adding or changing an API endpoint, edit `spec/` and `spec/permissions.yaml` **first**, then run `make generate`, then implement the handler in `internal/server/`.

Rules enforced by `redocly.yaml` and `cmd/specgen`:

- **OpenAPI 3.0.x** (not 3.1; `oapi-codegen` support is partial).
- Every operation **must** define:
  - `operationId` in `camelCase`
  - `summary`
  - `x-permission` matching `<domain>.<...>` defined in `spec/permissions.yaml`
  - `x-surface`: `both`, `public`, or `ui`
  - `x-agent`: `allow`, `approve`, or `deny` (`deny` operations are excluded from `mcp/tools.json`)
  - `x-audit` on every `post`, `put`, `patch`, and `delete` operation
- `GET` and `HEAD` take no request body.
- Use **cursor pagination** (`cursor`, `limit`), never `page`, `per_page`, or `offset`.
- Component names should end in `Param` / `Response` where needed to avoid Go type collisions in `oapi-codegen`.
- `Update*` schemas use pointer fields so callers can explicitly send `false` or `""`.
- Errors use RFC 9457 / 7807 `application/problem+json` (Redocly rule `operation-4xx-problem-details-rfc7807`).
- Every HTTP status a handler can return must be declared in the spec (or listed in the shared `ErrorResponse`'s `x-statuses`). Test-time conformance checks fail on undeclared statuses or schema mismatches.
- **Policy regression gate:** `make policy` fails if `x-permission`, `x-agent`, `x-audit`, a built-in role, or an OAuth scope becomes looser than `BASE_REF`. Never weaken these casually. In CI (`.github/workflows/policy.yaml`) a reviewer accepts an intended loosening with the `security-review` label on the pull request; never add that label yourself.
- **Breaking changes:** `make breaking` (`oasdiff`) and `make proto-breaking` (`buf`) check compatibility against `BASE_REF`.

## Code Generation Map

Do **not** hand-edit generated outputs; edit their sources and run `make generate` (CI checks with `make check-generated`):

| Source | Tool | Output |
|---|---|---|
| `spec/` | `redocly bundle` | `dist/openapi.yaml` |
| `dist/openapi.yaml`, `spec/permissions.yaml` | `go run ./cmd/specgen` | `internal/specmeta/specmeta.gen.go`, `mcp/tools.json` |
| `dist/openapi.yaml`, `internal/api/oapi-codegen.yaml` | `go tool oapi-codegen` | `internal/api/api.gen.go` |
| `dist/openapi.yaml`, `client/oapi-codegen.yaml` | `go tool oapi-codegen` | `client/client.gen.go` |
| `dist/openapi.yaml` | `openapi-typescript` | `web/src/api/schema.d.ts` |
| `web/tokens.json`, `web/scripts/gen.mjs` | `node web/scripts/gen.mjs` | `web/src/styles/tokens.css`, `web/src/icons.gen.ts` |
| `internal/store/migrations/`, `internal/store/queries/` | `sqlc generate` / `sqlc vet` | `internal/store/db/` |
| `internal/codeboard/migrations/`, `internal/codeboard/postgres/queries/` | `sqlc generate` / `sqlc vet` | `internal/codeboard/postgres/db/` |
| `proto/` (excluding `codeboard`, `searchindex`) | `buf generate` | `internal/actions/gen/` |
| `proto/codeboard/` | `buf generate --template buf.gen.codeboard.yaml` | `internal/codeboard/rpc/gen/` (connect v2) |
| `proto/searchindex/` | `buf generate --template buf.gen.search.yaml` | `internal/searchidx/gen/` |

Note on `oapi-codegen` configs: the server uses `prefer-skip-optional-pointer`, while the Go client intentionally uses pointers for optional fields so it does not emit empty query parameters (e.g., `state=`).

Note on `proto/`: `buf lint` is disabled because Actions runner messages follow Forgejo/Gitea upstream names; `buf breaking` guards field numbers.

## Backend Architecture & HTTP Mounts

`internal/server.New` mounts the same generated strict handlers on two surfaces:

- `/api/v1/` — bearer tokens (API tokens, bot/agent tokens, SPIFFE JWT-SVIDs, Actions job tokens).
- `/api/ui/` — `__Host-session` cookie with `http.NewCrossOriginProtection()` (stateless CSRF protection).

Strict middleware runs in this order (reversed from the slice passed in `internal/server/server.go`):
`traceOperation` → `surface` → `spoolUploads` → `txMiddleware` → `authorize` → `agentPolicy` → `audit` → `renderBodies` → handler.

Other HTTP mounts wired in `cmd/hagane/main.go`:

- `/compat/gitea/api/v1` — `internal/giteacompat` (calls the native API in-process with the caller's token).
- `/api/actions/` and artifact path — `internal/actions` (Connect-RPC runner protocol + artifacts/cache).
- `/login/`, `/logout` — `internal/login` (OIDC, Entra ID, SAML 2.0).
- `/scim/v2` — `internal/scim` (SCIM 2.0 provisioning).
- `/mcp` — `internal/mcpgw` (streamable HTTP MCP server).
- `/.well-known/` — `internal/issuer` (ES256 OIDC discovery & JWKS for `gitdb`).
- `/v2/` and registry token path — OCI registry front end (backed by CNCF distribution storage).
- `/unsubscribe/` — notification unsubscribe endpoint.
- `/{owner}/{repo}.git/info/lfs` — Git LFS served by Hagane.
- `/{owner}/{repo}.git/...` — proxied to `gitdb`'s router when `HAGANE_GITDB_GIT_URL` is set.
- `/` — embedded SPA (`web.Handler()`), with strict CSP and Trusted Types.

## Database, Migrations & Authorization

- **Two database roles:**
  - Schema owner (`HAGANE_MIGRATE_DATABASE_URL`): runs `goose` migrations and `SyncBuiltinRoles`, plus operator CLI commands (`idp`, `enterprise-owner`, `scim-token`, `ip-allowlist`).
  - Application role (`HAGANE_DATABASE_URL`, `hagane_app`): owns nothing, so RLS always applies.
- **Migrations:**
  - Main store: `internal/store/migrations/NNNNN_name.sql` (numbered sequentially with `-- +goose Up`). Never number one below main's latest: goose refuses it.
  - Code graph store: `internal/codeboard/migrations/NNNNN_name.sql` (separate database with `pgvector` and `pgGraph`). Signals: `internal/signals/migrations/NNNN_name.sql` (its own database and version table).
  - Each set starts from a baseline (`00001_baseline.sql`; `0001` for signals; the graph's `00002_graph_projections.sql` registers its pgGraph graphs). The baselines replaced every earlier migration on 2026-12-30, before Hagane was published. Those are in git at the tag `migrations-before-squash`, so a comment that cites a migration by a number from before then (such as "00239" or "migration 00088") means one of those files, not a new one with the same number.
- **sqlc lint rule:** `sqlc.yaml` enforces `hagane-no-unbounded-write` — every `DELETE` or `UPDATE` query must have a `WHERE` clause. Run `sqlc vet` (included in `make generate`).
- **One transaction per request:** `txMiddleware` sets `hagane.principal_id`, `hagane.credential_id`, and `hagane.client_ip` in PostgreSQL. Authorization, the mutation, and the audit record all commit or roll back together.
- **Single permission function:** `hagane_effective_repo_perms` computes visibility, org membership/team roles, collaborator grants, the repo role an org role carries, agent intersection with its human, and credential narrowing. RLS policies, API middleware, and `gitdb`'s `AuthzProvider` all rely on the same DB functions (plus `hagane_sso_satisfied` for SSO and IP allowlists).
- **Important nuance:** In `internal/store/store.go`, `orgRepoRoles` defines which repo role an org role carries (`owner` → `admin`). Built-in roles are synced from `spec/permissions.yaml` into the `roles` table by `SyncBuiltinRoles`.
- **Audit log:** Per-enterprise hash chain (`seq`, `prev_hash`, `hash`), append-only, serialized with an enterprise-scoped advisory lock until commit.

## Frontend (SPA) Conventions

- Vue 3 (Composition API only; `__VUE_OPTIONS_API__: "false"`), `vue-router`, `openapi-fetch`, TypeScript, Vite (`web/vite.config.ts`).
- **Zero tokens in the browser:** talks to `/api/ui` via the `__Host-session` cookie.
- **Strict CSP & Trusted Types:** no inline scripts/styles, no `data:` URIs for bundled assets (`assetsInlineLimit: 0`), `modulePreload: { polyfill: false }`, and `require-trusted-types-for 'script'; trusted-types vue hagane-html dompurify` (see `web/web.go`).
- **HTML insertion rule:** `v-html`, `innerHTML`, `outerHTML`, `insertAdjacentHTML`, and `document.write` are forbidden everywhere in `web/src/` **except** `web/src/components/SafeHtml.vue` (enforced by `make web-check`).
- **Design tokens & icons:** edit `web/tokens.json` (colours, spacing, typography, AA syntax palette) or the `ICONS` array in `web/scripts/gen.mjs`, then run `make generate` to regenerate `web/src/styles/tokens.css` and `web/src/icons.gen.ts`.
- **Local dev:** run `make serve` in one terminal and `make web-dev` in another; Vite proxies `/api/ui`, `/login/`, `/logout`, and `/unsubscribe/` to `:8080` and injects `HAGANE_DEV_SESSION` (defaults to `sess-alice`).

## Testing Conventions

- **Run the suite with `make test`**, not `go test ./...` by hand, and don't pass `-count=1`; see [CLAUDE.md](CLAUDE.md) for the shared database, the machine-wide lock, and how to narrow a run.
- **PostgreSQL test harness (`internal/store/pgtest`):** `pgtest.Shared(t).NewDB(t)` uses `HAGANE_TEST_DATABASE_URL` (set by `make test`) or else starts a container (default `postgres:18-alpine`, override via `HAGANE_TEST_PG_IMAGE`), migrates once into a template database, and clones a fresh database per test. Connects as `hagane_app` so RLS is active. Without a database, DB tests skip, unless `HAGANE_TEST_REQUIRE_PG=1` (set by `make test`) makes them fail.
- **Every top-level test starts with `t.Parallel()`**, never asserts on wall-clock time, and never uses a fixed port.
- **Server test harness:** `servertest.New(t)` + `newHarness(t)` in `internal/server/server_test.go` wraps handlers with:
  - `newConformance(t)` (`internal/server/conformance_test.go`): validates every response status, header, and body against `dist/openapi.yaml`.
  - `checkPerms`: calls `pgtest.DB.CheckRepoPermsSet(t)` after every write to verify the set-based permission function matches the per-repo one.
- **In-process `gitdb`:** gitdb tests use `github.com/hyperspike/gitdb/gitdbtest` against the test PostgreSQL server.
- **Actions runners:** `TestRealRunners` uses `HAGANE_FORGEJO_RUNNER` / `HAGANE_GITEA_RUNNER` built via `make runners`.
- **Code graph tests:** `make test-graph` runs `-race -count=1` on `./internal/codeboard/... ./cmd/codeboard/... ./cmd/codeboard-shim/...` against `TEST_DATABASE_URL`.
- **Frontend tests:** `make web-check` runs `vue-tsc`, strict `tsc` on `web/src/api/schema.d.ts`, `node --test 'web/src/**/*.test.ts'`, and the `SafeHtml.vue` grep check.
- **Before finishing changes:** run the relevant targeted checks (`make test TEST_PKGS=./internal/...`, `make web-check`, `make check-generated`, `make lint`, `make policy`, etc.) depending on what you touched.

## Security & Guardrails

- **Never** add local git repo storage or invoke a `git` binary.
- **Never** copy code, CSS, templates, or locale files from Forgejo/Gitea.
- **Never** insert raw HTML outside `web/src/components/SafeHtml.vue`.
- **Never** loosen `x-permission`, `x-agent`, `x-audit`, built-in roles, or OAuth scopes without explicit review (`make policy` enforces this).
- **Never** bypass RLS by running application handlers as the schema owner or disabling row policies.
- **Secrets** (IdP client secrets, webhook secrets, audit stream tokens, Actions secrets) must be sealed via `secrets.Sealer`; without a secret store configured, the server refuses writes with `503 no_secret_store` rather than storing plaintext.
- **Outbound HTTP** (webhooks, importers, audit streams, SPIFFE bundle fetches) must go through `internal/egress` guards against private/loopback/link-local addresses unless the matching explicit allow-private flag is set.
- **Avoid unbounded SQL writes** (`sqlc.yaml` rejects `DELETE`/`UPDATE` without `WHERE`).

## Further Documentation

- [CLAUDE.md](CLAUDE.md) — Working alongside other sessions in `.claude/worktrees/`, running and writing tests, and landing on `main`.
- [README.md](README.md) — Current feature-by-feature status, setup, env vars, and operational details.
- [docs/design/architecture.md](docs/design/architecture.md) — Architecture draft and settled design decisions (§4.2–§4.9, §8).
- [docs/roadmap.md](docs/roadmap.md) — Current gaps and build order.
- [docs/README.md](docs/README.md) — Landing page of the published docs (docs.hyperspike.io/hagane): guides, installation, verifying releases.
- Key designs in `docs/design/`: `s4-actions.md`, `s5-graph.md`, `search.md`, `activity.md`, `collaboration.md`, `stacks.md`, `importers.md`, `lfs.md`, `registry.md`, `confidential-issues.md`, `tool-compat.md`, `daily-use.md`.
- Security research: `docs/research/ui-security.md`, `docs/research/enterprise.md`, `docs/research/siem-export.md`.
