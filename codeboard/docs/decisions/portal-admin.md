# Decision: administration in the portal

Status: accepted, 2026-11-30, and being built in the order of "Open
questions" below. Built so far: `org_members` with handles (migration
`00048`) and organization-bound credentials (migration `00049`). It
supersedes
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

- **One admin area per administered subtree, not tabs on every scope.**
  A cascading maintainer can administer every scope under their grant,
  and the UI lets them, but it does not repeat a set of admin tabs on
  each of those scopes. Instead `/admin/<scope>` opens at the top of what
  the viewer administers and shows the whole subtree at once:
  - **Members** is one matrix of people × scopes. Each cell shows the
    direct role, or the role inherited by cascade with the scope it comes
    from, and whether it is manual or IdP-sourced. Grants and revokes are
    made on a cell. A person's row answers "where does their access come
    from" without visiting each scope.
  - **Policy** is one table of scopes × settings (source mode, doc
    imports), each with its effective value, so an inherited mode or a
    ceiling capping it is visible in one place.
  - **Scopes**, **Repositories** and **Agents** are likewise single lists
    over the subtree, each row naming its scope.
  - A scope tree on the side narrows any tab to one branch.
- **Routes.** `/admin` opens the highest scope the viewer administers.
  A viewer whose cascading grants sit in separate branches gets a chooser.
  `/admin/<scope>` narrows to a branch. The existing `/members/<scope>`
  stays as a link target and points to the narrowed Members tab when the
  viewer can edit.
- **Visibility.** The Admin link shows only to maintainers, and hiding it
  is a convenience only: every API call is checked on the server by the
  methods above. `GET /session` gains a `maintains: [scope path]` list
  (the scopes with a direct or cascading maintainer grant) so the UI can
  decide what to show without probing. A maintainer of one scope without
  cascade sees that scope alone, with the same tabs.
- **Subtree reads.** The consolidated views need list endpoints over a
  subtree, such as `GET /admin/members?root=<scope>`, rather than one call
  per scope. They are new read methods that use `scope_closure` and run as
  the viewer under row-level security, so a scope the viewer cannot
  administer never appears in them.
- **API.** New paths in `api/openapi.yaml` under `/admin/...`. Generated
  code is regenerated and committed as usual (`make generate`,
  `make check-generate`). Each change is a `POST` with the CSRF header and
  the Origin check, the same as approve and reject.

### Organizations and people

A principal is an account. An organization is a tenant. Neither should
be defined by the other. Today a principal is global (`principals`, with
no organization), and the only link from a person to an organization is
being granted a scope in it (`scope_members`, `scope_access`). That
conflates "belongs to the organization" with "has access to some scope",
and it puts organization-level facts on the global account:
`principals.disabled_at` disables someone everywhere, and
`principals.handle` is unique across the whole instance even though
[client-identity.md](client-identity.md) says it is unique across the
organization.

Add an explicit membership relation, `org_members`, that both sides read
through:

| Column | Meaning |
| --- | --- |
| `org_id`, `principal_id` | primary key; `org_id` references the organization root |
| `status` | `pending` (pre-created, not yet claimed), `active` or `suspended` |
| `source` | `init`, `manual`, `idp`, `scim` (later) or `agent` (service principals) |
| `handle` | the person's handle in this organization (see below) |
| `added_by`, `added_at`, `updated_at` | provenance |

- **From the organization's side** the owner lists, adds, suspends and
  removes people. This is the People page and the phase 1 picker, which
  needs nothing beyond this relation.
- **From the person's side** `/account` lists the organizations they
  belong to and lets them switch. Their account-level data (display name,
  identities, their own tokens) stays on the principal and is the same in
  every organization.
- **Grants require membership.** `scope_members` gets a foreign key
  `(org_id, principal_id)` to `org_members`, so a person cannot hold a
  grant in an organization they don't belong to. Removing someone from
  the organization deletes their grants there in the same transaction,
  and both are audited.
- **Suspension is per organization.** `scope_access` is maintained with
  suspended members left out, so suspension takes effect on the next
  transaction like a revoke, and lifting it restores the grants
  unchanged. `principals.disabled_at` stays as the operator's global
  switch.
- **Handles belong to the organization.** `org_members.handle` replaces
  `principals.handle`, unique per organization and immutable once set,
  as [client-identity.md](client-identity.md) already describes. An agent
  already works inside one organization's scopes, so its handle
  (`@dan/codeboard-9f3a1c2e`) is read in that organization: `agent_list`
  and signal addresses resolve the person's part through `org_members`.
  `released_handles` gains `org_id`, so a handle released in one
  organization is never reissued there but is unaffected elsewhere. The
  migration copies each principal's handle into every `org_members` row
  it has, where it cannot collide because it is unique today. It then
  stops writing `principals.handle` and drops it in a later migration,
  once nothing reads it.
- **Credentials belong to one organization.** Personal access tokens,
  agent credentials (`agents` gains `org_id`) and OAuth access tokens for
  MCP clients each carry an `org_id`. A request authenticated with one
  acts only in that organization: the organization is set in the
  transaction (`app.org`), and the access predicates behind row-level
  security match it against `scope_access.org_id`. This is enforced in
  the database as well as in Go. A token stops working while its owner is
  suspended in that organization, and a leaked token exposes one tenant,
  not every organization the person belongs to.
  - Portal sessions are not tied to one organization: the person switches
    between theirs, and each request carries the chosen one.
  - The migration assigns each existing credential its principal's only
    organization. A credential whose principal belongs to several is
    revoked and audited, and its owner issues a new one; check the count
    on the LAN install before landing it.
  - `codeboard token create` gains `--org`, required when the principal
    belongs to more than one organization.
- **IdP provisioning** creates or reactivates the `org_members` row
  (`source = 'idp'`) before syncing group grants. The SSO allow rules
  still decide who may sign in at all.
- **It is a tenant table**, with row-level security enabled and forced.
  Members of an organization can read its member list: the picker needs
  this, and it holds only the people they could already see through
  grants and history. Only a cascading maintainer of the organization
  root can write it, and not the owner's own row, which stays
  operator-only like the owner's root grant.
- **Migration** (forward-only): backfill one row per distinct
  `(org_id, principal_id)` in `scope_members`, plus each organization's
  owner (`source = 'init'`) and the principals behind its agents, then
  add the foreign key.

This lands at the start of phase 1, because the picker and the lockout
guard both need it, rather than deriving membership from grants first and
replacing that later.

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
   must not list every principal in the instance. It lists **active
   members of the organization** from `org_members` (see "Organizations
   and people"), searched by display name or handle. A person keeps their
   organization membership after their last grant is revoked, so they can
   be granted again. People who are not members yet are added in phase 2
   (People), or by the owner through the operator CLI meanwhile.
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
| People | `principal create/list/disable/enable` | add, suspend and remove through `org_members` (above), never touching the global principal; adding someone who has never signed in pre-creates them (below) |
| Handles | none yet | set a member's `org_members.handle` once, as [client-identity.md](client-identity.md) says an administrator can; same format and collision rules as provisioning |
| Identities | `principal identities/link-identity/unlink-identity` | owner-only unlink; linking stays the person's own Connect SSO flow, never done for someone else |
| Group mappings | `idp-groups` | CRUD on IdP group → (scope, role, cascade) as the owner, with a preview of whom it would affect |
| Organization | `scope config` (levels, max depth) | `ConfigureOrg` as a principal; it already refuses changes that would invalidate existing scopes |
| Tokens | `token create/list/revoke` | each person manages **their own** tokens on `/account`, each issued for one organization; the owner can list and revoke (never issue) the organization's tokens |

Issuing a token for someone else, and creating the organization or its
owner, stay CLI-only. A browser session must never be able to mint
credentials for another principal.

#### Adding someone who has never signed in

The owner pre-creates the person: a principal, an `org_members` row
(`status = 'pending'`, alongside `active` and `suspended`), any grants
and an optional handle. The grants take effect only once the row is
active. A pending person is claimed at their first SSO sign-in, which
must be bound to that principal by something other than email:

- **The owner knows the IdP subject** (for example from the IdP's admin
  console, or later from SCIM). They enter issuer and subject. The
  person's first sign-in with that `(issuer, subject)` signs in as the
  pre-created principal and activates the membership. This uses the
  existing mapping from issuer and subject to principal.
- **Otherwise, a claim link.** The owner gets a single-use link, valid
  for 7 days, stored hashed, and hands it over out of band. Opening it
  starts an SSO sign-in with `prompt=login`. The returned identity is
  linked to the pre-created principal, and the membership is activated,
  under the same rules as Connect SSO: the identity must be fresh and
  not linked elsewhere. If the person already has a principal, through
  another organization, the claim joins that principal instead and the
  placeholder is discarded, so one person never ends up with two
  accounts.

Pending rows expire with their claim link and are listed on People with
a "resend" action. Creation, claim and expiry are audited.

#### SCIM, later

SCIM 2.0 provisioning is planned but not part of this proposal. The model
above is chosen to fit it:

- SCIM Users map to principals plus `org_members` (`source = 'scim'`),
  with the IdP's identifier becoming the pre-created identity.
- `active: false` maps to `suspended`, and delete maps to removal.
- SCIM Groups map to the IdP group mappings.
- The SCIM endpoint authenticates with an organization-bound credential
  like any other, so a SCIM client can touch only its own organization.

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
- A grant to a principal with no `org_members` row in that organization
  fails on the foreign key, both through the API and in a direct insert
  as `codeboard_app`.
- A suspended member's next transaction has no access in that
  organization and keeps access in any other organization they belong
  to. Lifting the suspension restores the same grants.
- A member of one organization cannot read or write another
  organization's `org_members` rows. A maintainer of a non-root scope
  cannot add, suspend or remove organization members, and nobody but the
  operator can change the owner's row.
- A token, agent credential or OAuth token issued for one organization
  reads and writes nothing in another organization the same person
  belongs to, through the API, MCP or Connect-RPC. This must hold even
  when Go's check is bypassed, by a direct query with `app.org` set.
  It stops working while its owner is suspended in its organization.
- A claim link works once, expires, cannot be used by a different
  browser, and cannot claim an identity already linked to another
  principal. A pending member has no access before the claim. Nobody
  is matched to a pre-created principal by email.
- Handles: the same handle can exist in two organizations; a released
  handle is refused in its organization only; an agent handle does not
  resolve in an organization where its person is not a member.
- The consolidated subtree reads never return a scope, member or setting
  outside what the viewer administers, such as a sibling branch, or the
  children of a scope where the viewer's maintainer grant does not
  cascade.

## Settled in review

- A cascading maintainer administers every scope under their grant, from
  one consolidated Admin area.
- Organization membership is explicit (`org_members`), separating
  accounts from tenants.
- Handles belong to the organization; agent handles are read in their
  organization.
- People who have never signed in are pre-created and claimed by IdP
  subject or a claim link, never by email. SCIM comes later.
- Every credential is bound to one organization, enforced in the
  database.
- Admin changes are told apart in the audit log by the portal's existing
  attribution.

## Open questions

None outstanding. Implementation order: `org_members` (with handles),
then organization-bound credentials, then phase 1, then phase 2.

## Implementation notes

- **`org_members` (migration `00048`).**
  - `cb_refresh_scope_access` counts only grants of `active` members, and a
    trigger on `org_members` recomputes access when a status changes, so
    suspension and its lifting take effect on the next transaction.
  - Grants made by the operator (CLI, bootstrap) or by a definer function
    add the membership they need (`source` `manual`, `agent` for a service
    principal, `idp` for group sync). Grants made through RLS do not:
    `GrantMember` refuses a non-member with `ErrNotOrgMember`, and the
    foreign key refuses a direct insert.
  - A new organization's owner gets an `init` row from a trigger on
    `org_settings`.
  - IdP group sync creates the membership for each mapped organization and
    claims a pending one. It leaves a suspended one suspended: an
    administrator's suspension outranks group membership.
  - `released_handles` is tenant data now (RLS: members read their
    organization's). Handles released before the migration were global, so
    each stays released in every organization.
  - Agents gained `org_id`: the organization the agent's scopes are in, or
    its principal's only one. Agents spanning several organizations, or
    with none to choose, were retired. A new agent's organization is its
    credential's (next step), else its scopes', else the principal's only
    one. Its handle is claimed in that organization
    (`cb_claim_member_handle`).
  - `principals.handle` and the function that wrote it are gone from use; a
    later migration drops the column.
- **Organization-bound credentials (migration `00049`).**
  - The transaction carries the acting organization (`app.org_id`, read by
    `cb_org()`), set by `postgres.WithActorTx` from `Principal.OrgID`.
    `cb_org_ok(org)` is true only for that organization; a request with an
    auth method but no organization reaches nothing. Internal work with no
    auth method (workers, IdP group sync) is not bound.
  - The `scope_access` select policy applies `cb_org_ok`, which binds every
    access predicate that reads it. Own-row policies that bypass it
    (`agents`, `agent_presence`, `signal_deliveries`) and the definer
    functions that check access themselves gained the same check; the
    migration edits each stored definition and fails if the expected text
    is missing.
  - Personal access tokens carry `org_id`, required while live.
    `codeboard token create --org` names it (root path or id); it is
    required when the principal belongs to several organizations. A token
    stops working while its owner is not an active member there.
  - OAuth: the sign-in picks the organization. A person in one gets it; a
    person in several picks one on `/oauth/organization`, bound to the
    browser that signed in by a cookie whose hash is stored on the request;
    a person in none is refused (`access_denied`, audited as
    `no_organization`). The refresh token stores the organization, the
    access token carries it as the `org` claim, and the verifier refuses a
    token without one or whose owner is no longer an active member.
  - Agents: a new agent's organization is its credential's
    (`agents.org_id`); its credential does not attach to the same person
    acting in another organization, and it registers presence only in its
    organization's scopes. Signals fan out only to agents in the signal's
    organization.
  - Portal sessions store their current organization
    (`portal_sessions.org_id`): a token sign-in starts in the token's, an
    SSO sign-in in the person's only one, else none until they choose.
    `POST /api/v1/session/organization` switches among the person's active
    memberships, and `GET /session` lists them. A session whose
    organization is suspended falls back to the only remaining one, or
    none.
  - Existing credentials got their principal's only active organization;
    those of principals in several or none were revoked (and audited) or,
    for OAuth refresh tokens, deleted. On the LAN install, before landing:
    two organizations, no principal in more than one, so nothing was
    revoked.
