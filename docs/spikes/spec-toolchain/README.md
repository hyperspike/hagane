# Spike 2: the spec toolchain (2026-12-20)

**Question:** can one OpenAPI spec drive the forge end to end, and what conventions does that need? The chain to test:
- lint;
- bundle;
- a Go strict server and Go client;
- SPA types;
- MCP tools;
- an authz and audit table;
- breaking-change and policy gates.

**Answer: yes.** The pipeline runs in a few seconds with `make all`. Getting there surfaced a set of conventions, which are listed in the "Conventions" section below. They go into architecture §4.3.

## What's here

| Path | What it is |
|---|---|
| `spec/` | The hand-written spec: repositories, branches and agent approvals, 20 paths, 29 operations, about 1.2k lines. [Spike 3](../page-views/README.md) later added the `code` tag (7 operations, now 36, and 26 MCP tools). `permissions.yaml` is the permission catalogue, its roles and its OAuth scopes. |
| `redocly.yaml` | Lint rules. Every operation needs `x-permission`, `x-surface` and `x-agent`, and every write needs `x-audit`. Also: no body on GET, cursor pagination only, camelCase operation ids, RFC 9457 problems on 4xx. |
| `cmd/specgen` | Checks the conventions Redocly can't express, generates `internal/specmeta` (the per-operation table and flattened roles) and `mcp/tools.json`, and runs the **policy diff** (`-base`). |
| `internal/api`, `internal/client` | oapi-codegen v2.9.0 output: a strict `net/http` server and a Go client. |
| `web/src/api` | openapi-typescript types, and an openapi-fetch client that `tsc` checks. |
| `internal/server` | The spike server, described below. |
| `internal/mcpgw` | The MCP gateway: serves `mcp/tools.json` over streamable HTTP (Go MCP SDK v1.8.0) and turns each tool call into one REST call. |
| `cmd/forgejo-convert` | Converts Forgejo v17's Swagger 2.0 to OpenAPI 3.0 and reports on the result. |

**The spike server** puts the generated handlers behind spec-driven middleware, on an in-memory store:
- authn per mount;
- surface, permission, agent mode and audit checks;
- request validation;
- problem+json errors.

**Its 16 tests** (13 on the API, 3 through MCP) cover:
- visibility: public, limited, internal and private, across two enterprises;
- 404 versus 403;
- agents capped by their human, `x-agent` allow, approve and deny, and on-behalf-of audit;
- the approval flow end to end, and token scopes;
- every response checked against the spec (status declared, body and headers valid);
- cursor paging;
- branch names containing `/`;
- soft delete and restore for repos and branches;
- `If-Match` (428 and 412) and unarchive through pointer fields;
- validation problems with field errors;
- idempotent create, audited once;
- `CrossOriginProtection` on `/api/ui`.

```sh
make all        # lint, bundle, generate, go test, tsc
make breaking   # oasdiff against main's bundle
make policy     # fail if x-permission / x-agent / x-audit got looser than main
make serve      # curl -H 'Authorization: Bearer tok-alice' localhost:8080/api/v1/repos/acme/widgets
                # claude mcp add --transport http forge http://localhost:8080/mcp --header 'Authorization: Bearer tok-agent-bob'
```

## Results

**Generated sizes for this domain:**
- server: 5.7k lines;
- client: 7.5k lines;
- TS types: 1.6k lines;
- specmeta: 125 lines;
- MCP tools: 19, from 29 operations (the 10 `x-agent: deny` operations are left out).

Hand-written Go, including the tests, is about 2.9k lines.

### Forgejo's API as a starting point
Converting it with kin-openapi's `openapi2conv` gives 331 paths, 512 operations and 248 schemas, and the result validates as OpenAPI 3.0. **Generating a Go strict server from it needed three fixes:**
1. **Two paths put a parameter beside literal text in one segment** (`/git/commits/{sha}.{diffType}`, `/pulls/{index}.{diffType}`). `net/http`'s ServeMux can't route them, so they have to be redesigned.
2. **79 schema and response components share a name.** oapi-codegen makes one Go type per name, so these collide. `x-go-name` on the response doesn't fix it: the strict server then refers to types it never declares. The components have to be renamed.
3. **Swagger's global `consumes` adds a `text/plain` request body to 44 operations.** Those don't compile, so the variants have to be dropped.

After those fixes the generated code is 99.9k lines, compiles, and passes `go vet`. openapi-typescript turns the same spec into 22k lines in about 0.2 seconds. **Linted against our rules** it fails in these ways:
- all 512 operations lack `x-permission`, `x-surface` and `x-agent`;
- 249 writes lack `x-audit`;
- 107 parameters use page-number pagination;
- 29 4xx responses are not problem details;
- 17 operation ids are not camelCase;
- 14 paths are ambiguous, for example `issues/comments/{id}` against `issues/{index}/…`.

**Conclusion:** the converted spec is a **checklist of operations to cover, not a base to edit.** That matches the plan in §4.3: redesign each domain as it is built.

### Gotchas, and what we do about them
| Finding | Decision |
|---|---|
| oapi-codegen makes one Go type per component name across schemas, parameters and responses. Our first bundle collided on `Branch`. | **Suffixes:** parameter components end in `Param` and response components in `Response`. specgen enforces this. |
| Strict middleware receives the **Go handler name** (`GetRepository`), not the `operationId`. | specgen also emits `specmeta.ByHandler`, keyed by the Go name. |
| With Codeboard's no-pointer settings, a PATCH body can't tell `false` or `""` from "not sent", so a repo could never be unarchived. | **Partial-update schemas (`Update*`) set `x-go-type-skip-optional-pointer: false` on every field.** specgen enforces this. |
| The generated **client** with no-pointer settings sends empty optional query parameters (`state=`), which the server's validator rejects. | The client config uses pointers. The server keeps no-pointer models. |
| With no-pointer models, a `nullable` field is **left out** when empty rather than sent as `null` (`deleted_at`, `next_cursor`). | Acceptable: clients treat an absent field as null, and the generated client decodes it to `nil`. Document it. |
| The strict server **doesn't validate** request bodies or parameters (patterns, lengths, enums). | Use the kin-openapi validator middleware (`oapi-codegen/nethttp-middleware`) on each mount, with a `Prefix` and the spec's `servers` cleared. Its errors become problem+json with field paths. Handlers still check what a schema can't express, such as git ref names. |
| Schema **defaults** (`default_branch: main`, `limit: 30`) are not applied by codegen. | **The request validator fills them in** (kin-openapi does, for bodies and query parameters, unless `SkipSettingDefaults`), so handlers see them already set. One subtlety: a default on a `$ref`'d schema needs `allOf` around the ref, as for `visibility`. The handler guard panics if a default ever goes missing. |
| Problems: the generated typed 404 and 409 responses would make every handler build per-operation types. | Handlers and middleware **return a `*Problem` error**, and the strict server's `ResponseErrorHandlerFunc` writes `application/problem+json`. That loses the compile-time link to the documented responses, so **a conformance check in the tests** routes every response the tests provoke back through the spec: the status must be declared on the operation (or listed in the shared default's `x-statuses`) and the body and headers must validate. It found two real gaps on its first run: 400 wasn't declared on most operations, and `CrossOriginProtection`'s denial was `text/plain`. |
| Branch names containing `/`. | Works as is. The client escapes `/` as `%2F`, ServeMux keeps the escaped name as one segment, and the generated binder treats the value as already unescaped. No `{branch...}` wildcard is needed. |
| `x-permission` as `{unit, level, scope}` (draft §4.3). | **A single permission name from the catalogue** (`repo.branches.write`). The catalogue gives its resource kind (`repo`, `org` or `self`), and specgen checks that the path can locate that resource. Roles are data, so this is the custom-roles design. |
| oasdiff catches API breaks (new required property, lowered maximum, path removed) but **treats extensions as opaque**: loosening `x-agent: deny` to `allow` passes. | **`specgen -base`** (`make policy`) fails when `x-permission` changes, `x-agent` loosens, or `x-audit` is removed. In CI that needs a security-review label. |
| openapi-typescript 7.13 needs **TypeScript 5.x**, not 7. | Pin TS 5.9.3. |
| openapi-typescript **applies `redocly.yaml` from the working directory**, so TS generation also refuses a spec that breaks our rules. | Useful. Keep the config at the spec root. |
| Redocly ships almost daily (18 releases in the last month). | npm with exact pins, `ignore-scripts`, and `min-release-age=7` in `.npmrc`. The install is 32 packages and `npm audit` is clean. Updates are deliberate. |

### Behaviour the middleware proves
- **404 versus 403:** a caller who can't see a repo gets 404. A caller who can see it but lacks the permission gets 403. The same rule will hold under RLS.
- **Agents:**
  - Effective permissions are the intersection of the agent's own grants and its human's. An agent granted admin, acting for a writer, can't change settings.
  - `x-agent: approve` answers 202 with a pending Approval (next section).
  - Audit records carry the actor, the actor kind and `on_behalf_of`, and for an approved call the approval and who approved it.
  - Sessions are human-only, so `/api/ui` never sees an agent.
- **Audit** comes from `x-audit`. An idempotent replay is not audited twice. In the forge the record is written in the change's transaction rather than after it.
- **`/api/ui`:** Go 1.25's `http.CrossOriginProtection` rejects cross-site POSTs and allows same-origin requests and GETs. The session cookie does nothing on `/api/v1`.
- **Listing:** the in-memory list filters by visibility in Go, so a page could come back short. In the forge the RLS policy does the filtering, so pages are exact.

## Approvals (`x-agent: approve`)
**The flow:**
1. An agent calls an `approve` operation, for example `deleteBranch`. Authorization runs first, so an approval can never stand in for a permission and can't be used to probe hidden repos.
2. Nothing runs. The API creates an **Approval** for the human the agent acts for and answers **202** with it, plus a `Location` header. The Approval records the operation, method, path, body and a `request_digest`, which is a SHA-256 of the operation, path, query and canonical body.
3. The human sees it in `GET /user/approvals`, the SPA's inbox, and approves or rejects it. Only that human can decide: an org owner can't, and an agent can't, its own request included. Both decision operations are `x-agent: deny`.
4. The agent repeats the identical call with **`Approval-Id`**. The middleware checks the digest, so the approval can't be spent on a different branch. Approvals are single-use and expire after an hour. Each failure has its own code: `approval_pending`, `approval_mismatch`, `approval_used` or `approval_expired`.
5. The audit trail reads `approval.requested`, `approval.granted`, then `branch.deleted`, with the approval id and the approver on the final record.

**Conventions:**
- Headers are not in the digest. That lets an agent retry a stale `If-Match` without asking again.
- specgen enforces that every `approve` operation declares `ApprovalHeaderParam` and a 202 `ApprovalRequiredResponse`.
- That 202 makes openapi-fetch type the SPA's `data` as "result or Approval", even though humans never get one. The SPA narrows it with a small `settled()` helper. Splitting the UI spec to avoid this isn't worth it.

**In the forge:**
- The Approval is a row in the change's own database, with a notification to the human.
- Enterprise and org policy can tighten `allow` to `approve`, but never loosen.
- An MCP client that supports elicitation could show the request inline. Polling `get_approval` is the floor.

## Tokens and scopes
`permissions.yaml` defines **OAuth scopes as bundles of catalogue permissions**, with `extends`. The spec's `oauth2` scheme lists the same scopes, and specgen fails if the two differ, or if any operation's permission isn't granted by some scope.

**A credential only narrows:**

  effective = principal's permissions (roles, org, visibility, agent cap) ∩ token permissions

- **Repo-restricted tokens:** a fine-grained token can also be limited to a set of repos. Everywhere else it gets only what visibility gives any signed-in caller, so an org owner's widgets-only token can't write the org's other repos.
- **Errors:** when only the token is missing the permission, the API answers 403 `insufficient_scope` with `WWW-Authenticate: Bearer error="insufficient_scope", scope="…"` (RFC 6750), and specmeta lists the scopes that would grant it.
- **Policy diff:** `make policy` now also compares `permissions.yaml` with the base and fails when a role or scope **gains** a permission. Because roles and scopes `extend` one another, adding one permission to `repo:read` flags all three scopes built on it.

## MCP
`internal/mcpgw` serves the generated tools over streamable HTTP with the official Go MCP SDK (v1.8.0, the version Codeboard pins). **It has no authority of its own:** each tool call becomes one REST call to `/api/v1` with the caller's own `Authorization` header. Authz, `x-agent`, validation and audit therefore apply exactly as for a direct call, and the audit record looks the same.

**How tools map to the API:**
- `tools.json` now carries every argument's location (path, query or header). Headers become snake_case arguments (`if_match`, `idempotency_key`, `approval_id`), so the model can do conditional writes and approvals.
- Problems become tool errors (`isError`) carrying the problem body, so the model sees the API's own explanation.
- A 202 is **not** an error: the result includes the Approval and plain instructions to wait and repeat the call with `approval_id`.
- An `ETag` comes back as `_etag` in the structured result, ready for the next `if_match`.
- Annotations come from the spec. `deny` operations are not tools at all.

**Three tests run the tool list, reads, writes, problems and the whole approval flow through a real MCP client session.** The gateway is under 200 lines, so it doesn't need Codeboard's MCP server. Codeboard's server can mount it, or call the same API.

## Conventions to adopt (going into architecture §4.3)
1. OpenAPI 3.0.3, with files per domain under `spec/`, bundled by Redocly. The bundle is committed and is the base for breaking and policy diffs.
2. **Every operation declares:**
   - `x-permission`: a name from `permissions.yaml`;
   - `x-surface`: `both`, `public` or `ui`;
   - `x-agent`: `allow`, `approve` or `deny`.

   **Every write** also declares `x-audit: {event}`.
3. Component suffixes: `*Param` and `*Response`. `Update*` schemas use pointer fields.
4. Errors are `application/problem+json` (RFC 9457) with a stable `code` and field `errors[]`.
5. Pagination is `cursor` and `limit` (1 to 100, default 30) with `next_cursor`. Page numbers and offsets are forbidden.
6. Writes that take `If-Match` answer 428 when it's missing and 412 when it's stale. Creates accept `Idempotency-Key`.
7. Defaults live in the spec, and the validator applies them. Every status a handler can return is declared, with shared errors listed in `ErrorResponse`'s `x-statuses`, and the conformance test enforces this.
8. `x-agent: approve` operations take `Approval-Id` and declare a 202 `ApprovalRequiredResponse`.
9. Scopes live in `permissions.yaml`, and credentials only narrow.
10. Soft delete everywhere: `DELETE` returns 204 and leaves the resource restorable, `POST …/restore` brings it back, and lists take `?state=deleted`.
11. **Gates:** `redocly lint`, `specgen -check` (generated files current), `oasdiff breaking`, `specgen -base` (operation policy, roles and scopes), `go test` with the conformance check, `tsc`.

## Still open
All five follow-ups from the first pass are settled: defaults, problem conformance, scopes, approvals and MCP. What's left:
- **Approval delivery:** notifications, elicitation in MCP clients, and enterprise policy that tightens `allow` to `approve` per org.
- **Who mints tokens** (architecture §8, the token issuer), and whether fine-grained tokens are limited to repos only, or to orgs as well.
- **Next step:** spike 3 (page-shaped gitdb RPCs) uses this toolchain, and S2 starts from this layout. *Done 2026-12-20: the toolchain is promoted to the repo root (module `github.com/hyperspike/hagane`, with the client at `client/`). This copy stays as the spike's record.*
