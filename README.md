# Hyperspike SDLC Platform: architecture draft

Status: **draft 4, for discussion**. Revised 2026-12-20. The research is in [`research/`](research/).

Changes since draft 0:
- The software factory is a first-class layer (§5).
- gitdb gets a full public gRPC git API, including server-side operations (§4.1).
- **The forge is new code.** Forgejo (v17, v19) is the reference for behaviour, scope and look, not a codebase to fork (§4.2).
- **The forge is API-first.** An OpenAPI spec generates the Go controllers, the clients, the SPA's types and the MCP tools (§4.3).
- Codeboard is owned outright and becomes headless; its UI moves into the forge.
- The UI is a new Vue 3 + Vite SPA with the forge as its backend. It keeps Forgejo's look, rewritten rather than copied (§4.7).
- The v1 scope cuts are confirmed as deferrals, and the OCI registry will be a separate service like gitdb (§4.8).

## 1. The idea

Build a software delivery platform for teams whose code is written increasingly by agents. The forge is the system of record and the policy enforcement point.

| Layer | Component | Role |
|---|---|---|
| Product surface | **Forge**: new Go service, built API-first, with Forgejo as the template | Issues, PRs, reviews, Actions, identity, permissions, merge queue, review tiers, audit |
| UI | **Forge SPA**: Vue 3 + Vite, keeping Forgejo's look | Every page, including graph and memory views |
| Git storage | **gitdb** | Replicated, quorum-written git with a public gRPC git API. Postgres is the only source of truth for refs. |
| Code intelligence | **Codeboard**, headless | Code graph, team memory, agent messaging. Serves MCP and gRPC. |
| Software factory | **forge-operator** plus native forge features | Sandboxes, runners, egress, identity provisioning |
| Delivery | pivot, crucible, hypergit | Bootstrap, clusters, SaaS control plane |

The forge-operator software-factory designs were written against unmodified Gitea and Forgejo, and many of their hardest parts work around forge limits. §5 maps each one to a native feature.

Building the forge new, on gitdb from day one, also removes the most expensive part of the earlier plan. There are no 140 git exec sites to rewrite, no temp clones to retire and no fork to keep in sync.

## 2. Starting point

| Piece | State | What it lacks here |
|---|---|---|
| gitdb | M0–M1 done. M2–M4 code-complete; the hardware soak, game day and benchmarks are still open. Smart HTTP and SSH git, plus a REST admin API. | No API for reading repo content and no server-side writes (§4.1). No post-receive hooks or events. Its own identity model. No LFS. |
| Forgejo v17 | **Reference only.** 543 API operations in Swagger 2.0 generated from code comments, about 40 service packages, MySQL, Postgres and SQLite, three generations of migrations, and git exec on local paths throughout. Mixed MIT and GPLv3+ files. | It's not a base to build on: [research/forge-rewrite.md](research/forge-rewrite.md). |
| Codeboard | Proof of concept. Heavily tested, about 50 ADRs. Graph built client-side. Postgres with pgvector and pgGraph. MCP and gRPC. Vue portal. | No server-side ingestion. GitHub-only PR tools. One org per deployment. Duplicates source in `code_blobs`. Weak UI. |
| forge-operator | Forge CRDs, anvil, WAF and MCP shipped. 11 software-factory proposals in phases 0–4. | Targets Gitea and Forgejo through their APIs and databases. It needs a driver for the new forge. |

## 3. Target architecture

```mermaid
flowchart TB
  subgraph clients[Clients]
    dev[Developers: git + browser]
    agents[Agents: Claude Code, ForgeAgent, AgentRun]
    runners[forgejo-runner / gitea-runner: CI + agent sandboxes]
  end

  subgraph edge[Edge]
    waf[forge-waf: Coraza]
    idp[OIDC IdP + SPIRE]
    gw[Model gateway: agentgateway / LiteLLM]
  end

  spec[[OpenAPI spec: source of truth]]

  subgraph forge[Forge: new, stateless pods]
    spa[Vue 3 SPA: generated TS types]
    uiapi["/api/ui: cookie + CrossOriginProtection"]
    pubapi["/api/v1: tokens, OAuth, SPIFFE"]
    mcp[MCP: generated from spec + Codeboard tools]
    runnerapi[Runner service: actions-proto, connect-rpc]
    core[Domain services: repos, issues, PRs, reviews, merge queue, review tiers, Actions, audit]
    db[(Postgres: sqlc, RLS)]
  end

  usercontent[User-content origin: raw files, attachments, previews]

  subgraph gitdb[gitdb]
    router[router: SSH/HTTPS git, receive-pack tee]
    gapi[gRPC git API: Repo, Ref, Commit, Tree, Diff, Blame, Archive, Operation, Conflict, Events]
    nodes[(nodes x3: NVMe)]
    gpg[(Postgres: refs, ref_log)]
  end

  bus{{Events: gitdb ref_log + forge outbox, cursor streams}}

  subgraph cb[Codeboard: headless]
    cbapi[MCP + gRPC]
    ingest[ingest worker]
    cbpg[(Postgres: pgvector, pgGraph)]
  end

  subgraph op[forge-operator]
    crds[Forge, User/bot, Runner/agent, ForgeAgent, AgentRun, Repo]
  end

  spec -.generates.-> uiapi
  spec -.generates.-> pubapi
  spec -.generates.-> spa
  spec -.generates.-> mcp
  spec -.generates client.-> crds

  dev -->|git| waf --> router
  dev -->|https| waf --> spa
  spa --> uiapi --> core
  agents --> pubapi --> core
  agents --> mcp --> core
  mcp --> cbapi
  agents --> gw
  runners --> runnerapi --> core
  runners -->|clone| router
  dev --> usercontent

  core --> db
  core -->|gRPC| gapi
  core -->|graph, impact, memory| cbapi
  router --> nodes
  gapi --> nodes
  router -->|ref CAS| gpg
  gapi -->|ops: ref CAS| gpg
  router -->|authz + pre-receive policy| core
  gpg --> bus
  core --> bus
  bus --> core
  bus --> ingest -->|trees, blobs| gapi
  ingest --> cbpg
  cbapi --> cbpg

  idp --> core
  idp --> cbapi
  idp --> router
  crds --> forge
  crds --> gitdb
  crds --> cb
```

### 3.1 Who owns what

| Concern | Owner | Notes |
|---|---|---|
| API contract | **OpenAPI spec** (forge), **protobuf** (gitdb, Codeboard, runner protocol) | Code is generated from the contracts, never the other way round. CI checks for breaking changes in both. |
| Authentication | **OIDC IdP**, plus **SPIRE** for workloads | No local passwords. Agents use JWT-SVIDs for the forge, gitdb, Codeboard and the model gateway. |
| Users, orgs, teams, permissions, branch protection | **Forge** | The single authz model. gitdb asks it; Codeboard syncs from it (§4.4). |
| Refs, objects, replication, backups | **gitdb** | The forge stores repo metadata only. It has no local repos and no `git` binary, ever. |
| Git transport | **gitdb router** | It has to be in the push path to tee packs. |
| Reads, diff, blame, archive, merge, edits, conflicts | **gitdb gRPC API** | §4.1 |
| Push and ref events | **gitdb** | `ref_log` outbox |
| PR, issue and review events | **Forge** | A transactional outbox in the same stream API |
| Code graph, memory, agent signals | **Codeboard** | Headless |
| Sandboxes, runners, egress, identity provisioning | **forge-operator** | §5 |
| Merge queue, review tiers, run approval, audit, agent tasks | **Forge (native)** | §5 |
| LFS, attachments, release assets | **Forge, on S3** | Served from the user-content origin |
| OCI images and packages (post-v1) | **Registry service**, separate like gitdb | Forge is the authz source; S3 blobs plus Postgres metadata (§4.8) |
| UI | **Forge SPA** | §4.7 |

## 4. Components and seams

### 4.1 gitdb public git API (decided)

gitdb exposes a **versioned public gRPC API**, `gitdb.git.v1`, alongside its internal node protocol. It's in the spirit of Gitaly, but smaller, and designed for a forge that never had local repos:

| Service | Examples |
|---|---|
| `RepositoryService` | Create, Delete, Fork (pool), SetHead, Size, Languages, Exists, ObjectFormat |
| `RefService` | ListRefs (paginated, prefix), FindBranch, FindTag, FindDefaultBranch, RefExists, UpdateRefs (CAS) |
| `CommitService` | GetCommit(s), ListCommits (path, range, author, pagination), CountCommits, IsAncestor, MergeBase, LastCommitForPaths |
| `TreeService` / `BlobService` | GetTreeEntries (recursive, paginated), GetBlob(s) (streamed, size-capped), path at revision |
| `DiffService` | CommitDiff, CompareDiff, DiffStats, RawPatch, FileList with renames |
| `BlameService` | Blame (range-limited, streamed) |
| `ArchiveService` | GetArchive (tar/zip, streamed, cached by tree id) |
| `OperationService` | MergeBranch (merge, squash, rebase, ff-only), CherryPick, Revert, CommitFiles (web edit, wiki, bot commits), CreateBranchFromCommit, **speculative merge** for the merge queue |
| `ConflictService` | CheckMergeable, ListConflicts, ResolveConflicts |
| `EventService` | StreamRefUpdates (cursor = global sequence; per repo, ordered by generation) |

Design rules:
- **Reads go only to replicas whose `applied_generation` equals the repo's generation.** Every response carries that generation. The forge caches by `(repo, generation)` and uses it for HTTP `ETag`s.
- **Writes are ordinary ref transactions.**
  - Objects are computed with `merge-tree --write-tree` and `commit-tree` on one node, then fetched to the quorum.
  - They pass the same pre-receive policy as a push, then the Postgres CAS.
  - The expected old oid makes them idempotent.
- **Designed for the page, not for git.** The new forge's API has few, coarse calls per page, so gitdb gets composite RPCs such as `GetTreeWithLastCommits` and `GetPullRequestView` from the start. The OpenAPI operations and the gRPC methods are designed together.
- **Single-node mode** (1 replica, quorum 1) for development and small installs. It is the forge's only storage path.
- Build on `internal/gitexec` (`cat-file --batch` ObjectReader, IsAncestor, NewObjects).

### 4.2 The forge: new code, with Forgejo as the template

Forgejo's backend is loosely organised, has rewritten its own modules and migrations more than once, and runs git on local paths everywhere. So we take its **behaviour, scope and look**, not its code. See [research/forge-rewrite.md](research/forge-rewrite.md).

- **What we take from it:**
  - The feature inventory (`services/*`).
  - The domain concepts (`models/*`: units, team permissions, protected branches, reviews).
  - Edge cases and the security history (the release notes, plus the forge-operator spikes).
  - The API vocabulary (its Swagger 2.0 spec seeds ours).
  - The visual design.
- **Stack:**
  - Go and `net/http`.
  - **Postgres only**, with **sqlc + goose**, the same as gitdb and Codeboard.
  - Connect-RPC for internal services.
  - The transactional event outbox (§4.5).
  - S3 for blobs.
  - Stateless pods.
- **Compatibility we keep,** so existing tools work:
  - git (through gitdb);
  - the **Actions runner protocol** (`actions-proto`, connect-rpc), so forgejo-runner and **gitea-runner** work. The agent-runner design depends on gitea-runner's Kubernetes backend.
  - GitHub-Actions workflow syntax, plus the artifacts v4, cache and OIDC token endpoints;
  - Gitea/GitHub-shaped **webhook payloads** for Argo CD, Woodpecker and Renovate;
  - optionally, a **Gitea API compat shim** limited to what tea, Renovate, gitea-mq and Woodpecker call.
- **v1 scope cuts (confirmed).** These are deferred, not dropped; all of them are wanted later (§4.8):
  - Packages registry: use an external OCI registry until ours exists.
  - Projects, federation and Pages.
  - Wiki: v1 is a repo plus markdown.
  - Push mirrors.
  - Local passwords: v1 is OIDC only.
  - Locales: English first, with the i18n plumbing in place from the start.
- **Naming:** a new product name and module path.

### 4.3 API-first: the spec generates the code

The Hyperspike repos already follow this pattern. hypergit and Codeboard both use `oapi-codegen` strict servers, and gitdb uses sqlc and buf.

| Generated from the spec | Tool |
|---|---|
| Go server interfaces and models (strict, `net/http`) | **oapi-codegen** (`std-http-server`, `strict-server`, Codeboard's config as the starting point) |
| Go client (forge-operator, Codeboard's forge adapter, CLI, tests) | oapi-codegen client |
| SPA types and fetch client | **openapi-typescript + openapi-fetch**: types only, so few dependencies |
| MCP tools | Generated per operation, filtered by tag, and federated with Codeboard's tools. Replaces gitea-mcp. |
| Authz middleware table | From `x-permission` on every operation |
| Webhook and event payload types | Schemas in the same spec |

Conventions:
- **OpenAPI 3.0.x** to start (oapi-codegen's 3.1 support is partial). Files per domain, bundled with Redocly.
- **One spec, two mounts:**
  - `/api/v1`: tokens, OAuth or SPIFFE.
  - `/api/ui`: cookie plus `CrossOriginProtection`.

  Both share the generated handlers, and `x-surface: public | ui | both` marks the difference.
- **`x-permission` on every operation**, for example `{unit: code, level: write, scope: write:repository}`. A test fails when an operation lacks one.
- Linting (Spectral or Redocly) rejects:
  - a GET with a write permission or a body;
  - a missing `x-permission`;
  - page-number pagination.
- **oasdiff** breaking-change checks in CI, alongside `buf breaking`.
- Other conventions:
  - `application/problem+json` errors (RFC 9457);
  - cursor pagination;
  - `ETag` from the gitdb generation;
  - `Idempotency-Key` on operations like merge.
- **The first spec** is converted from Forgejo's Swagger 2.0 (349 paths, 543 operations), then redesigned domain by domain as each domain is built.

### 4.4 Identity and authorization

- **The forge is the single source of authz.**
  - The gitdb router gets an `AuthzProvider` plugin that asks the forge `can(principal, repo, op, ref)`. It is cached and invalidated by events.
  - Branch protection runs through gitdb's existing PolicyHook.
  - gitdb's own grants survive only for standalone gitdb.
- **One token issuer.** Either the forge issues the tokens that gitdb and Codeboard verify, or all three trust the IdP. *Decision needed* (§8).
- **Workloads use SPIFFE natively.** A bot is bound to a SPIFFE ID with scopes and a repo list, managed through the API. This fixes the Authorized Integration quirks the forge-operator spike found.
- **Codeboard scopes are derived from the forge** (org → org, team → team, repo → project), synced from forge events. This needs Codeboard's multi-org work.

### 4.5 Events

- **gitdb source:** `ref_log`, with a sequence column, served through `EventService.StreamRefUpdates`.
- **Forge source:** a transactional outbox: PR opened or synchronized, review submitted, issue labeled, run finished.
- **Delivery:** consumers keep a cursor and resume. Delivery is at least once, with idempotent handlers. Internal consumers (the forge's own workers, Codeboard ingest, forge-operator) use streams. **External webhooks** are one more consumer.
- **Transport:** Postgres outbox plus gRPC streaming to start. NATS JetStream if fan-out grows.

### 4.6 Codeboard: headless, UI into the forge

- **Retire the Vue portal.** Admin functions come from the forge. Memory review becomes a forge view.
- **Graph features as forge UI:**

  | Where | What it shows |
  |---|---|
  | Repo "Graph" tab | Communities, hubs, `GRAPH_REPORT.md` |
  | Symbol pages | Definition, callers and callees, tests |
  | PR "Impact" panel | `graph_impact`: affected symbols and packages, tests to run, communities touched |
  | Review-tier badge | §5 |
  | Repo/org "Memory" tab | Decisions, conventions, lessons |

  The forge calls Codeboard's gRPC on the server side and exposes the results through its own spec.
- **Server-side ingest worker:**
  - Lift `client.Repo` and `Syncer` into a shared package.
  - Consume `StreamRefUpdates`.
  - Read trees as an `fs.FS` over gitdb's Tree and Blob services.
  - Extract (pure Go, WASM tree-sitter) and ingest.
  - Drop `code_blobs`, or keep it as a cache.
- **Keep the local client and daemon** for agent-side work.
- **Forge adapter:** built on the generated forge client, replacing the GitHub-only PR tools.
- **Also needed:** multi-org support, a new module path, and fixes for pgGraph's production concerns (superuser install, 2 GB per backend, `_sync_log` leaks).

### 4.7 UI: Vue 3 + Vite SPA (decided)

- **Shape:** the forge serves the SPA and `/api/ui`.
- **Keep Forgejo's look for now (decided), by rewriting it, not copying.** Recreate the visual design in new Vue components and new CSS: colours, spacing, typography, page layouts, and the light, dark, auto and colour-blind themes. Copy no Forgejo CSS, templates or locale files. That keeps the forge's licence a free choice (§7), and leaves room to evolve the look later.
- **CSRF:** stateless `CrossOriginProtection`, as Forgejo has done since v14 (#9830). There are no tokens to plumb through.
  - JSON-only bodies and a custom header on `/api/ui`.
  - No state-changing GETs (enforced by the spec lint, §4.3).
  - Origin checks on WebSocket and SSE.
  - Hosted at the root of its origin.
- **No tokens in the browser** (RFC 10017).
- **XSS containment:**
  - runtime-only Vue;
  - a single server-sanitized HTML path, inserted through one DOMPurify plus Trusted Types component;
  - `vue/no-v-html` everywhere else;
  - a strict CSP;
  - **a separate user-content origin**.
- **Supply chain:** few dependencies, pnpm with a release-age delay and no install scripts, and hermetic builds whose assets are embedded in the forge binary or image.
- **Vite** is a build tool only.

Details: [research/ui-security.md](research/ui-security.md).

### 4.8 After v1: deferred features, and the OCI registry as its own service

Everything cut from v1 in §4.2 is on the roadmap. Each is built API-first in the same spec, except where noted.

| Feature | Plan |
|---|---|
| **Packages / OCI registry** | **A separate, independently scalable service, built the way gitdb is** (below). |
| Projects (boards) | Forge domain, in the spec. Agents can use them as work queues. |
| Wiki | Starts as a repo plus markdown, which needs no special storage. A richer UI comes later, still backed by gitdb. |
| Push mirrors | A forge worker driven by `StreamRefUpdates`, pushing through gitdb. |
| Pages | Static sites from a repo or a CI artifact, served from the user-content origin (§4.7). |
| Federation (ForgeFed) | Deferred until the protocol settles. |
| Local passwords | Optional, for installs without an IdP. Comes with WebAuthn and TOTP. |
| More locales | i18n plumbing from day one, so this only needs translations. |

**OCI registry: its own service, like gitdb**

The forge should not serve registry traffic itself, any more than it serves git packs. Image pushes and pulls are large, bursty and need their own scaling and storage. CI and agents will drive them as hard as they drive git.

- **Shape:** a stateless **registry front end** implementing the OCI Distribution Spec (push, pull, referrers, tags, catalog).
  - Blobs live in **S3**: content-addressed, deduplicated, and served through presigned redirects so bytes skip the front end.
  - Metadata lives in **Postgres**: manifests, tags, referrers, quotas, retention and the audit log.
  - The front end, blob store and metadata scale separately, as gitdb's router, nodes and Postgres do.
- **Auth:** the forge is the authz source, as for gitdb (§4.4). Docker and OCI clients use the registry token flow, with tokens minted by the forge. CI jobs and agents use SPIFFE or job OIDC tokens. Repository mapping is `<owner>/<repo>/<image>`, with permissions from the repo.
- **Events:** push and delete events go to the same bus (§4.5). The forge shows packages on repo pages, CI can trigger on image pushes, and Codeboard can link images to the commits that built them.
- **Supply chain:** this is where signatures (cosign/sigstore referrers), SBOMs and attestations attach. It ties into the agent provenance story (which bot and which run built an artifact) and into the SOC 2 evidence.
- **Other package formats** (npm, Go modules, PyPI, Maven, Helm) come later, as protocol front ends over the same blob and metadata store. Forgejo supports about 20 formats in `services/packages`, which is the reference for each protocol's quirks.
- **Deployment:** its own CRD in forge-operator, like gitdb's `NodeSet`. It runs in single-node mode beside the forge for small installs, and scales out separately for large ones.
- **Prior art to study:** distribution/distribution (the CNCF registry), Zot (OCI-native, single binary), Harbor (Postgres plus a storage driver), and GitHub's and GitLab's registries as split-out services.

## 5. Software factory: from workaround to native

How the forge-operator designs change with a forge we write:

| # | Design | Built today around | With our stack |
|---|---|---|---|
| 1 | **Bot users** | No bot type on Forgejo ≤ 17; repo-limited tokens take only repo and issue scopes; tokens minted with admin credentials | Bots are a first-class principal kind: restricted by default, with tokens and SPIFFE bindings scoped by repo and operation (`x-permission`). |
| 2 | **Agent runners** | gitea-runner Kubernetes backend, Cilium FQDN egress | **Unchanged.** It stays in the operator; runner protocol compatibility keeps gitea-runner. Runners bind to an org natively, so forge-wide runners can't take agent work. |
| 3 | **Audit** | anvil derives Forgejo audit from DB writes | A native audit log, written in the same transaction as each change, joined with gitdb's `audit_log` and `ref_log`. Feeds the SOC 2 / Probo evidence. |
| 4 | **MCP** | gitea-mcp, plus gaps in Forgejo's API | MCP tools generated from the spec, so every API operation is a tool, federated with Codeboard's tools. |
| 6 | **Workload identity** | Authorized Integrations: CLI only, audience quirks, JWKS cache with no refetch on an unknown `kid` | SPIFFE as the default agent credential, with an API for it from day one. |
| 7 | **Merge queue** | gitea-mq; no conflict API | Native, on gitdb speculative merges. Conflicts come back as data an agent can act on. |
| 8 | **Forge profile `Agents`** | app.ini tuning | Gone. Stateless forge pods, git load on gitdb, one queue and one database. |
| 10 | **ForgeAgent** | Fork, home repo and main repo layout to close two sandbox escapes: workflows from the pushed branch running on any runner with secrets, and job tokens that can always write | A **trusted-workflow policy** in the Actions engine: bot pushes and PRs run only default-branch workflows, on agent runners, with no secrets, and job token permissions are enforced. The layout can shrink to `refs/heads/agent/<name>/*` guarded by gitdb ref rules. *Validate with the escape spike against the new engine.* |
| 9 | **AgentRun** | Success inferred from a PR that references the issue | A native "agent task" resource: issue, run, PR and status. Sandboxes stay in the operator. |
| 11 | **Review tiers** | Path globs; classifier in the controller | A classifier in the forge with **Codeboard blast radius**: exported symbols, dependents, communities, deleted tests. Path rules are the floor, and the graph can only raise a tier. |
| – | **Run approval** | A person approves every agent PR's CI run | With the trusted-workflow policy, low-tier agent PRs run CI without approval. |

**After this:**
- **forge-operator** keeps the Kubernetes side: deploying the forge, gitdb and Codeboard; runners, sandboxes, egress and SPIRE; and declarative Users, Orgs, Repos and ForgeAgents through the generated client.
- **The forge** owns the product semantics.
- **anvil** is not needed for the new forge.

## 6. Build sequence

| Stage | What | Proves |
|---|---|---|
| **S0** | Codeboard ingest worker against **stock Forgejo v17** (webhook, clone, ingest). Ship forge-operator software-factory Phases 1–2 on Forgejo. | Early value from the graph and the factory, while the new forge is built. Stock Forgejo is the interim forge. |
| **S1** | gitdb public API, reads (`RepositoryService` to `ArchiveService`), `EventService` and single-node mode. | The API surface and latency. |
| **S2** | Forge skeleton: the spec toolchain (bundle, lint, oasdiff, oapi-codegen, openapi-typescript), Postgres with sqlc, OIDC login, users, orgs, teams and permissions with `x-permission`, repos on gitdb, the code browser, and the AuthzProvider. SPA shell with the Forgejo theme. | The API-first workflow end to end. The forge renders a repo from gitdb. |
| **S3** | Issues, PRs and reviews. gitdb `OperationService` and `ConflictService`. Webhooks and the event outbox. | A usable forge for code review. |
| **S4** | Actions: the runner protocol (forgejo-runner and gitea-runner), workflow engine with trusted-workflow policy, artifacts, cache and OIDC tokens. forge-operator gets a driver for the new forge. | CI, plus the agent sandbox, on the new forge. |
| **S5** | Codeboard headless: reads from gitdb, scopes from the forge, multi-org, graph UI, portal retired. Native factory features: merge queue, graph-based review tiers, agent tasks, generated MCP, audit. Migration import from Forgejo, Gitea and GitHub. | The full SDLC loop, and a way for users to move to it. |

S0 and S1 run in parallel. gitdb's hardware validation must finish before S2 is used by anyone else.

## 7. Deployment and licence

**Deployment shapes (still open):**
1. **Self-hosted, single tenant.** pivot bootstraps a hub, and forge-operator deploys the forge, gitdb and Codeboard. Kubernetes only.
2. **Hosted, multi-tenant.** hypergit is the control plane. Either one stack per tenant, or a shared gitdb (already org-fenced) with per-tenant forges.
3. **BYOC.** crucible clusters in the customer's cloud.

**Licence:** a new forge is a new work. Its licence is our choice, because we copy nothing from Forgejo: no code, CSS, templates or locale files. Forgejo is read for behaviour, and its look is recreated.

gitdb and Codeboard (Apache-2.0) are separate programs either way.

## 8. Decisions

**Settled:**
- gitdb gets a public gRPC git API, including server-side operations (§4.1).
- **The forge is new code, with Forgejo v17/v19 as the reference.** It is not a fork (§4.2).
- **The forge is API-first from an OpenAPI spec**, which generates the controllers, clients, SPA types and MCP tools (§4.3).
- Codeboard is free to refactor; it goes headless and its UI moves into the forge.
- The UI is a Vue 3 + Vite SPA (§4.7).
- **Keep Forgejo's look for now, as a rewrite.** New components and CSS recreate the design; no Forgejo CSS, templates or locale files are copied (§4.7).
- **The v1 scope cuts are confirmed as deferrals.** Every cut feature is wanted later (§4.2, §4.8).
- **The OCI registry will be its own independently scalable service, like gitdb.** It is post-v1 (§4.8).

**Still open:**
1. **Forge licence:** a free choice now, since nothing is copied from Forgejo. Options: Apache-2.0 (matches Codeboard), GPLv3+ or AGPL, or source-available.
2. **Token issuer:** the forge issues tokens that gitdb, the registry and Codeboard verify (recommended), or all of them trust the IdP.
3. **Gitea API compat shim:** build one for third-party tools, or only the native API.
4. **ForgeAgent layout:** keep fork and home repo, or trusted-workflow policy plus a ref namespace (spike).
5. **User-content domain** and how it is provisioned (§4.7).
6. **Product framing:** self-hosted first or SaaS first.
7. **Event transport:** Postgres outbox (recommended), or NATS.
8. **gitdb and registry licences.**

## 9. Next spikes

1. **Forgejo feature inventory:** walk `services/*`, `models/*` and the Swagger spec, and produce a domain map with operation counts, a v1/later/never call per feature, and links to the reference code. This replaces draft 2's call-site census.
2. **Spec toolchain:** convert Forgejo's Swagger 2.0 to OpenAPI 3.0, take one domain (repos and branches), and generate the oapi-codegen strict server, the TS client and MCP tools from it. Settle `x-permission`, `x-surface`, errors and pagination, and wire lint and oasdiff into CI.
3. **Page-shaped gitdb RPCs:** design repo home, tree, PR files and blame as OpenAPI operations together with their gitdb composite RPCs, then measure them on single-node gitdb.
4. **Speculative merge in gitdb:** `MergeBranch` and a merge-queue batch on `merge-tree --write-tree`, through Promote and CAS.
5. **Runner protocol:** a minimal connect-rpc runner service from `actions-proto` that gitea-runner (Kubernetes backend) and forgejo-runner can register with and run a job on.
6. **Look rewrite:** catalogue Forgejo's visual design (themes, components, page layouts) from screenshots and the running UI, then build new Vue design tokens and base components that recreate it. Copy no CSS.
7. **S0 ingest worker:** webhook, clone and Codeboard Ingest against stock Forgejo.
