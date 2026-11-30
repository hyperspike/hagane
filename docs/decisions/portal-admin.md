# Decision: administration in the portal

Status: proposed, 2026-11-30. Nothing below is built. It would supersede
the "Not in v1: … member or scope administration" line of
[portal.md](portal.md#what-the-portal-can-and-cannot-do-v1) and builds on
[web-ui.md](web-ui.md). Sign-in, sessions, CSRF tokens, the Origin check
and `AuthMethod = portal` stay as `portal.md` describes them.

## Problem

Every administrative change goes through the operator CLI
(`codeboard scope|principal|member|token|idp-groups ...`), which runs
against the database as the operator, outside row-level security. That
means:

- **Maintainers can't administer what they maintain.** A maintainer of a
  project scope can read its member list (`MembersView.vue`), but the page
  sends them to "the operator CLI or API" to change it, and they usually
  have no operator access.
- **The owner needs shell access to the database host** for routine work
  such as adding a person to a team, creating a project scope or changing
  the source policy.
- **Operator changes bypass the normal checks.** They skip the per-principal
  authorization and are audited as the operator, not as the person who
  asked for the change.

Most of the service layer for this already exists, written to run as the
acting principal under row-level security, but no adapter calls it:

| Service method | Rule it enforces | Exposed today |
| --- | --- | --- |
| `memory.Service.CreateScopeAs` | cascading maintainer covering the parent | no |
| `memory.Service.GrantMember` | maintainer on the scope; a cascading grant also needs a cascading maintainer grant | no |
| `memory.Service.RevokeMember` | maintainer on the scope | no |
| `memory.Service.ListMembers` | maintainer | `GET /scope/members` |
| `sourcepolicy.Service.SetMode` | maintainer of the scope itself | no |
| `sourcepolicy.Service.SetCeiling` | maintainer of the organization root | no |
| `sourcepolicy.Service.SetDocImports` | maintainer of the scope itself | `/scope/doc-imports` |
| `reference.PrivateModulesSettings.Set` | maintainer of the organization root itself | no |
| `codegraph.Service.SetFetchDependencies` | maintainer of the repository's scope itself | no |
| `codegraph` drop | (as the API) | `POST /graphs/drop` |
| `AgentService.ListAgents` / `RetireAgent` | (Connect-RPC) | list only |

Each one checks the rule in Go, is enforced again by row-level security,
and writes an audit event as the acting principal. Denied attempts are
audited too (`auditDenial`). The database also protects the organization
owner's root grant: `cb_scope_members_before_change` (migration 00003)
refuses any change to it except from the operator.

## Decision (proposed)

Add an **Admin** area to the web UI. It is built in two phases. Phase 1
only wraps the service methods above. Phase 2 adds new service code for
the work that is still operator-only.

### Where it lives

- **Routes.** `/admin/<scope>` with tabs: Members, Scopes, Policy,
  Repositories, Agents. `/admin` redirects to the first scope the viewer
  maintains. The existing `/members/<scope>` stays as a link target and
  points to the Members tab when the viewer can edit.
- **Visibility.** The tabs show only when the viewer is a maintainer, and
  hiding them is a convenience only: every API call is checked on the
  server by the methods above. `GET /session` gains a `maintains: [scope
  path]` list (scopes with a direct or cascading maintainer grant) so the
  UI can decide what to show without probing.
- **API.** New paths in `api/openapi.yaml` under `/admin/...`. Generated
  code is regenerated and committed as usual (`make generate`,
  `make check-generate`). Each change is a `POST` with the CSRF header and
  the Origin check, the same as approve and reject.

### Phase 1: wrap what exists

1. **Members** (`POST /admin/members/grant`, `POST /admin/members/revoke`).
   - Grant or change a role (reader, writer, maintainer) and the cascade
     flag; revoke.
   - The cascade checkbox is disabled unless the viewer holds a cascading
     maintainer grant covering the scope. `GrantMember` refuses it anyway.
   - **IdP-sourced rows are read-only.** Group sync deletes and reinserts
     `source = 'idp'` memberships at each sign-in (migration 00005), so a
     manual edit would silently revert. The UI shows them with their
     source and links to the group mapping instead (phase 2).
   - **The owner's root grant is read-only.** The database trigger
     refuses changes to it; the UI says so rather than surfacing the
     error.
   - **Lockout guard.** `RevokeMember` and `GrantMember` refuse, as
     `ErrForbidden` with a clear message, to remove or downgrade the
     caller's own grant when it is the caller's only maintainer grant
     covering that scope. Today a maintainer can revoke themselves and
     only an operator can undo it. This is a small change to
     `internal/memory/admin.go`, not just a UI check.
2. **Choosing whom to add.** Principals are global, not tenant-owned
   (`migrations/00003`: protected by privileges, not RLS), so the picker
   must not list every principal in the instance. It lists **principals
   who already have any membership in the same organization**, searched by
   display name or handle, through a new query that joins `scope_access`
   on the organization. People with no membership yet are added in phase 2
   (invite or create), or by the owner through the operator CLI meanwhile.
   Service principals (agents) show with their kind and are allowed, as
   they are in the CLI.
3. **Child scopes** (`POST /admin/scopes`). Create a child with a level,
   slug and name, using `CreateScopeAs`. The level choices come from the
   organization's `allowed_levels`; max depth is enforced by the database.
   Moving or deleting scopes stays out, as does re-parenting, which
   `portal.md` also excluded (see `scope-tree.md`).
4. **Policy** (`GET/POST /admin/policy`). One form per scope for the
   source mode (`off`, `index`, `full`, `inherit`) and doc imports. On the
   organization root it also shows the source ceiling and the
   private-module patterns. The effective policy (`Effective`) is shown
   beside each setting, so it is clear when a ceiling caps a mode.
5. **Repositories** (`GET /admin/repos`, `POST /admin/repos/settings`).
   The repositories synced into the scope, each showing its last sync
   commit, a "fetch dependencies" toggle (`SetFetchDependencies`) and the
   existing drop action, moved here from the graph pages.
6. **Agents.** The existing list, plus Retire for maintainers, through
   `RetireAgent`.

### Phase 2: owner tools (new service code)

These are operator-only today. Each needs a service method that runs as
the signed-in principal under row-level security, with audit events,
before it gets a page. None of them reuses the operator paths.

| Page | Replaces CLI | Needs |
| --- | --- | --- |
| People | `principal create/list/disable/enable` | an org-membership relation for principals (today principals are global), so an owner can list and disable people in their organization without seeing other tenants' principals |
| Handles | none yet | [client-identity.md](client-identity.md) says "an administrator can set" a person's handle, but no path does today; set-once (handles are immutable), with the same format and collision rules as provisioning |
| Identities | `principal identities/link-identity/unlink-identity` | owner-only unlink; linking stays the person's own Connect SSO flow, never done for someone else |
| Group mappings | `idp-groups` | CRUD on IdP group → (scope, role, cascade) as the owner, with a preview of whom it would affect |
| Organization | `scope config` (levels, max depth) | `ConfigureOrg` as a principal; it already refuses changes that would invalidate existing scopes |
| Tokens | `token create/list/revoke` | each person manages **their own** tokens on `/account`; the owner can list and revoke (never issue) others' tokens |

Issuing a token for someone else, and creating the organization or its
owner, stay CLI-only. A browser session must never be able to mint
credentials for another principal.

### Audit

Admin changes are audited as the acting person, telling the portal apart
from MCP and CLI changes by the attribution the portal already records.
Every portal request carries `channel: portal` and `auth_method: portal`
(`internal/portal/portal.go`), and `memory.InsertAudit` copies the
request's attribution into each event's `details.attribution`, denials
included. So no new column is needed. Operator CLI changes have no
actor and no portal attribution.

- The audit page (`/audit/<scope>`) shows the channel beside each event
  and gains a filter on it: a new `Channel` field on `AuditFilter`,
  matching `details->'attribution'->>'channel'` (the existing `Client`
  filter matches client, application and OAuth client names only). With
  it a maintainer can list the changes made in the Admin area.
- Admin handlers must keep that attribution on the context they pass to
  the service methods; an integration test checks that a grant made
  through the API is stored with `auth_method = portal`.
- A change made after a fresh sign-in also records
  `signed_in_at` in the event's details.

### Fresh sign-in for sensitive changes

The changes are: granting maintainer, any cascading grant, the source
ceiling, and everything in phase 2. For these, the session must have
signed in within the last 10 minutes (configurable,
`CODEBOARD_PORTAL_ADMIN_REAUTH`, `0` to disable). Otherwise the API
answers `401` with `reauth_required`, and the UI sends the viewer through
sign-in again with `next`, as it does on expiry.

- With SSO this is the same `prompt=login&max_age=0` round trip as
  Connect SSO.
- With token sign-in it asks for the token again.
- Reader and writer grants, scope creation and repository toggles do not
  need it.

This needs a `signed_in_at` column on `portal_sessions`, set at login and
never moved by activity. Rotation already issues a new session at every
login.

## Alternatives

| Option | Why not |
| --- | --- |
| Keep administration in the CLI | Leaves maintainers unable to manage their own scopes, and keeps routine changes on the operator path, outside row-level security and audited as the operator. |
| A separate admin app or port | Two sign-ins, two CSP and session configurations, and a second deployable, for a handful of forms. The portal already has the session, CSRF and per-principal transaction model. |
| Call the operator methods from the portal behind an owner check | Moves administration out from under row-level security: one bug in the check and the portal has operator power. The `...As` methods already exist for exactly this. |
| List all principals in the picker | Principals are global; this would leak other tenants' people. |
| No fresh sign-in | A stolen session cookie (12 h absolute lifetime) could grant itself maintainer or open the source ceiling. The cost is one extra sign-in for rare changes. |

## Security tests (`integration/security/`)

- A writer, or a maintainer with only an inherited grant, calling every
  phase 1 endpoint gets `403` or `404` and leaves an audit denial.
- A maintainer of a non-cascading grant cannot grant `cascade = true` or
  create a child scope.
- A maintainer cannot grant a role in a scope of another organization,
  whether named by path or by id, and the picker never returns principals
  from another organization.
- The owner's root grant cannot be changed through the API, and a
  maintainer cannot remove their own last maintainer grant on a scope.
- Changes without the CSRF header, with a foreign Origin, or with a
  bearer token instead of a portal session are refused.
- A sensitive change with an old `signed_in_at` gets `reauth_required`
  and changes nothing.
- Editing an IdP-sourced membership is refused.

## Open questions

- Should a cascading maintainer of the organization see every scope's
  admin tabs, or only scopes where they hold a direct grant? This proposal
  says every scope covered by the cascade, which matches what the service
  methods already allow.
- Should phase 2's org membership for principals be explicit (an
  `org_principals` table) or derived (any membership in the organization)?
  Derived is simpler, but it means a person with all grants revoked
  disappears from People and cannot be re-added from the UI.
