# A new forge, using Forgejo as the template: research notes (2026-12-20)

Source: Forgejo `main` @2e26657, which has the same structure as v17. A read-only copy is at `/private/tmp/claude-501/s/442257822259/scratchpad/forgejo-src`; that location is ephemeral.

## Why not fork
- **Git access is everywhere.**
  - Git is reached by exec'ing `git` on local paths: about 140 `NewCommand` calls outside `modules/git`, about 180 `RepoPath()` calls and about 130 repo opens.
  - Temp clones sit in the PR, edit and wiki paths. One of them was a critical RCE fixed in 15.0.9 and 16.0.5: `git apply` in a temp bare repo, a variant of an RCE fixed in 15.0.6.
  - Every one of these is a rewrite in a fork.
- **The code is layered, but loosely.** Code spans `models/`, `modules/`, `services/` and `routers/`, with a mix of Gitea and Forgejo files:
  - about 1,550 MIT files (from Gitea);
  - about 430 GPL-3.0-or-later files (Forgejo).
- **Migrations have been rewritten more than once.** `gitea_migrations`, `forgejo_migrations_legacy` and `forgejo_migrations` all exist.
- **Two ORMs.** It uses xorm plus hand-written SQL, and supports three databases.
- **The API is documented from code comments.** It is Swagger 2.0 generated from annotations in the code: `templates/swagger/v1_json.tmpl`, about 34.8k lines, 349 paths and 543 operations. The spec follows the code; the code is not derived from the spec.
- **Many queue, indexer and storage backends.** Queues: level, channel, Redis. Indexers: bleve, Elasticsearch, zoekt, Meilisearch. Storage: local and MinIO.

## What "Forgejo as template" means
Use it as the **reference for behaviour and scope**, not as code to keep.

| Take from Forgejo | How |
|---|---|
| **Feature scope and semantics** | Inventory `services/*`: actions, agit, automerge, issue, pull, repository, release, wiki, webhook, packages, mirror, migrations, federation and others. Each feature in the new forge links to the Forgejo code that defines its behaviour. |
| **Domain model** | `models/*`: repo, unit, perm, organization (teams, units), issues (labels, milestones, reviews), pull, actions, secret, webhook, asymkey, auth. Redesign it for Postgres-only with sqlc. Keep the concepts (units, team permissions, protected branches) and drop the cruft. |
| **Edge cases and security history** | The release notes (`release-notes-published/*.md`) form a list of bug classes to design out: state-changing GETs, temp-repo RCE, token scopes, permission gaps. The forge-operator spikes (sandbox escapes #857, repo-limited token gaps #870, Authorized Integration quirks) are design inputs too. |
| **API vocabulary** | Seed the new OpenAPI 3.x spec from the Swagger 2.0 spec (converted), then redesign it. The tool-facing paths stay recognisable. |
| **UI look** | **Decided: keep it for now, rewritten.** Recreate the visual design (the `theme-forgejo-{light,dark,auto}` themes, the colour-blind variants and the page layouts) as new Vue 3 components and CSS. Copy no CSS. |
| **i18n strings** | Write new strings; don't copy `options/locale`. |

## Compatibility surfaces worth keeping
These let the new forge reuse existing tools instead of rewriting them:

| Surface | Why | Notes |
|---|---|---|
| Git smart HTTP and SSH | Every client | Served by the gitdb router |
| **Actions runner protocol** (connect-rpc; Forgejo uses `code.forgejo.org/forgejo/actions-proto` v0.8.0) | Reuse forgejo-runner and gitea-runner. The forge-operator agent-runner design depends on **gitea-runner's Kubernetes backend** | Implement the runner service as a generated connect-rpc server from the proto |
| **Actions workflow syntax and runtime**: artifacts v4, cache, OIDC ID tokens (`routers/api/actions/{artifactsv4,id_token,oidc}.go`) | GitHub-Actions-compatible workflows and the existing actions | A large but well-specified surface |
| **Webhook payloads** (Gitea/GitHub shape) | Argo CD, Woodpecker, Renovate and others consume them | Generate them from schemas in the spec |
| **A subset of Gitea `/api/v1`** | tea, Renovate, Argo CD image updater, gitea-mq, Woodpecker, gitea-mcp | Optional **compat shim**: a separate generated surface, limited to the operations those tools call. The native API is free to differ. |
| **Migration import** from Forgejo, Gitea and GitHub | Adoption | Forgejo's `services/migrations` is the reference |

forge-operator, MCP and Codeboard are ours, so they move to the native API. The operator's Gitea SDK use is replaced by a client generated from the spec.

## API-first toolchain

The Hyperspike repos already have a pattern:
- hypergit uses `oapi-codegen` with the strict `nethttp` server and `@hey-api/openapi-ts`.
- Codeboard's portal uses `oapi-codegen` (`std-http-server`, `strict-server`, `prefer-skip-optional-pointer`) with `openapi-typescript` and `openapi-fetch`.
- gitdb uses sqlc, goose and buf.

| Concern | Choice | Why |
|---|---|---|
| Spec | **OpenAPI 3.0.x** to start, split into files per domain and bundled (Redocly CLI) | `oapi-codegen` supports 3.0 fully; 3.1 support is partial. Revisit later. |
| Go server | **oapi-codegen**, strict server on `net/http` | Same as Codeboard and hypergit. Typed request and response objects per operation. |
| Go client | oapi-codegen client | For forge-operator, the Codeboard forge adapter, the CLI and tests |
| TS client | **openapi-typescript + openapi-fetch** | Types only plus a thin fetch wrapper, which keeps the dependency count low (the supply-chain rule in `ui-security.md`). Codeboard already uses it. |
| Lint and breaking changes | Spectral or Redocly lint, plus **oasdiff** breaking-change check in CI | Mirrors `buf breaking` in gitdb |
| DB | Postgres only, **sqlc + goose**, RLS where useful | Same as gitdb and Codeboard |
| Internal RPC | Connect-RPC / gRPC via buf | gitdb, Codeboard, the runner protocol |
| MCP | Generated from the OpenAPI spec (tools per operation, filtered by tag), federated with Codeboard's tools | Replaces gitea-mcp, and closes the gaps the MCP spike found |

**Spec conventions to settle early:**
- **One spec, two mounts.** `/api/v1` uses token, OAuth or SPIFFE auth. `/api/ui` uses a cookie plus `CrossOriginProtection`. Both share the generated handlers. `x-surface: public | ui | both` marks the UI-only operations.
- **Authorization in the spec.** Every operation declares `x-permission`, for example `{unit: code, level: write, scope: write:repository}`. A generated table drives the middleware, and a test fails if any operation lacks one. Forgejo has a similar test (`RecordSignature`); here it becomes the source of truth.
- **No state-changing GETs:** lint the spec so a GET never has a request body or a write permission.
- **Errors:** `application/problem+json` (RFC 9457).
- **Pagination:** cursors, not page numbers.
- **Caching:** `ETag` from the gitdb generation on git-backed resources.
- **Writes:** `Idempotency-Key` on operations like merge.
- **Webhooks and events** are schemas in the same spec (`webhooks:` in 3.1, or `components` in 3.0), so payloads are generated and versioned too.

## Licence
- Forgejo as a whole is GPLv3+, though individual files carry either MIT or GPL headers.
- **Reading Forgejo for behaviour and writing new code** gives a new work, and you choose its licence.
- **Copying code, CSS, templates or locale files** carries their licence with them:
  - MIT files need attribution.
  - GPL files make the combined work GPLv3+.
- The theme CSS and the locale files need checking file by file before any copying.
- **A visual look is not copyrightable as such, but CSS files are.** Recreating the design (layout, spacing, colour tokens) in new Vue and CSS is fine. Copying the theme files is copying.
- **Decided: rewrite, copy nothing.** The look is recreated, so the forge's licence stays a free choice.

## Scope
Forgejo is large: 543 API operations and about 40 service packages. **v1 cuts are confirmed as deferrals: every item below is wanted later.** The OCI registry will be a separate scalable service, like gitdb (README §4.8).
- **Packages registry:** Forgejo supports about 20 formats. Defer, and use an external OCI registry first.
- **Projects, ForgeFed federation, Pages:** defer.
- **Wiki:** as a repo plus markdown.
- **Mirrors:** pull mirrors yes, push mirrors later.
- **Local password accounts:** none. OIDC only, plus bot and SPIFFE identities.
- **Mail:** notifications only.
- **i18n:** English first, with the i18n plumbing in place.
