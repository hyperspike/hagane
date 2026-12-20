# Inventory: identity and permissions (Forgejo v17.0.4)

Paths are relative to Forgejo v17.0.4.

## Permission model
- **Access modes** (`models/perm/access_mode.go`): None 0, Read 1, Write 2, Admin 3, Owner 4. `ParseAccessMode` never yields Owner.
- **Units** (`models/unit/unit.go`): Code 1, Issues 2, PullRequests 3, Releases 4, Wiki 5, ExternalWiki 6, ExternalTracker 7, Projects 8, Packages 9, Actions 10.
  - **Defaults:**
    - Normal repo: everything except the External* units.
    - Fork: Code and PRs.
    - Mirror: no PRs and no Actions.
  - **External* units** max out at Read and are never defaults. They exclude their internal counterparts: Issues vs ExternalTracker, Wiki vs ExternalWiki.
  - `DISABLED_REPO_UNITS` turns units off across the instance.
  - A team's overall `authorize` is the minimum of its unit modes, ignoring External* units (`routers/web/org/teams.go:332`).
- **Per-repo unit default** (`models/repo/repo_unit.go:43-73`): `DefaultPermissions` is Unset or Write. Write exists for a globally writable wiki. **It lowers even an Admin collaborator's wiki mode to Write.**
- **Access table** (`models/perm/access/access.go`):
  - A denormalised `access(user, repo, mode)` = max(collaboration, team.authorize).
  - It is recalculated on every collaborator, team or repo change. The real owner is never stored.
  - **Stale rows silently keep access.** The new design should derive access live, or recalculate in the same transaction.
- **Teams** (`models/organization/team.go`):
  - Fields: `authorize`, a per-unit `TeamUnit`, `IncludesAllRepositories` (new repos are added automatically, `modules/repository/create.go`), and `CanCreateOrgRepo`.
  - The Owners team is identified **by name** and has Owner mode.
  - Group sync never removes the last owner (`services/auth/source/source_group_sync.go:225`).
- **Visibility:**
  - User and org: Public, Limited (any signed-in user) or Private (members only).
  - Repo: only `IsPrivate`. There is **no "internal" repo**; a Limited owner has that effect.
  - `HasOrgOrUserVisible` (`models/organization/org.go:472`):
    - Anonymous and ghost users see Public owners only.
    - Admins and the owner always see the owner.
    - For a Private owner, or a restricted viewer, membership is needed.
- **Restricted users** get no implicit public read and no unit defaults, and see only orgs they belong to. Explicit team and collaborator grants still apply.
- **Site admin** gets Owner on every repo, unless a token reducer suppresses it (`routers/api/v1/permissions/helpers.go`).
- **Blocks** (`services/user/block.go`):
  - A block removes follows both ways, unwatches the blocker's repos, removes collaborator status on the blocker's personal repos, and cancels transfers.
  - Checked in:
    - issue and PR creation (`services/issue/issue.go:33`, `services/pull/pull.go:45`);
    - comments and reactions (the poster or the repo owner as blocker, `services/issue/comments.go:51`);
    - transfer (`services/repository/transfer.go:365`);
    - adding a collaborator.
- **Moderation** (`models/moderation/*`):
  - Reports on a user, repo, issue or comment.
  - Categories: spam, malware, illegal content, other.
  - Statuses: open, handled, ignored.
  - A shadow copy of the content is kept.
  - Behind `[moderation] ENABLED`, with `KEEP_RESOLVED_REPORTS_FOR` = 168h.

## Tokens
- **Scopes** (`models/auth/access_token_scope.go`):
  - `all`, `public-only`, plus read/write for nine categories: activitypub, admin, misc, notification, organization, package, issue, repository, user.
  - Stored as a bitmap; write implies read.
  - The required level comes from the HTTP method: POST, PUT, PATCH and DELETE need write (`routers/api/v1/api.go:293`).
  - `HasScope` requires **all** the listed scopes.
  - Session and basic-password auth carry no scope and pass through.
- **public-only** (`routers/api/v1/permissions/check_token_public_only.go`) checks only the **first** matching category.
- **Repo-limited tokens** (`services/authz/*`, `models/auth/access_token_resource.go`):
  - At least one repo, not combined with public-only, and only issue and repository scopes.
  - Reducers:
    - `SpecificRepos`: listed repos keep their mode. Other public repos of Public owners are capped at Read. Everything else is None.
    - `PublicRepos`: private repos, or repos of non-Public owners, become None.
  - **Both disable admin override.**
- **OAuth2 provider** (`models/auth/oauth2.go`, `routers/web/auth/oauth.go`):
  - Apps are confidential or public.
  - **Redirect URIs** match case-insensitively (path included), ignoring a trailing slash, and ignoring the port on loopback for public clients.
  - **PKCE** (S256 or plain) is required for public clients and compared in constant time.
  - **Grants** are one per (user, app), with a counter that detects refresh-token reuse when `InvalidateRefreshTokens` is set.
  - **Silent re-grant** happens only for confidential clients.
  - **OIDC** scopes: openid, profile, email, groups. The groups claim includes non-public groups only with `all`, `read:organization` or `read:admin`. `ENABLE_ADDITIONAL_GRANT_SCOPES` maps grant scopes to API scopes.
  - Builtin apps (git-credential-oauth, GCM) can't be edited.
- **Authorized Integrations** (`models/auth/authorized_integration.go`):
  - External JWTs, looked up by exact `iss` plus `aud`.
  - Claim rules: eq, in, glob, glob-in and nested. They are evaluated **before** the JWKS is fetched, which limits SSRF.
  - The `jwks_uri` host must equal the issuer host. Only asymmetric algorithms are accepted.
  - Same scopes and reducers as tokens.
- **Deploy keys** (`models/asymkey/ssh_key_deploy.go`): one repo, Read or Write. Over SSH only the key mode is checked.
- **SSH certificates:** `SSH_TRUSTED_USER_CA_KEYS`. `SSH_AUTHORIZED_PRINCIPALS_ALLOW` is `username`, `email` (activated only) or `anything`.
- **Commit signing** (`models/asymkey/gpg_key_object_verification.go:458`, `ssh_key_object_verification.go`):
  - The committer email must be an activated email of the key owner.
  - Trust models: Default, Committer, Collaborator, CollaboratorCommitter.

## Authentication
- **Sources:** Plain, LDAP (BindDN), DLDAP (simple bind), SMTP, PAM, OAuth2/OIDC, Remote.
  - LDAP and OAuth2 map groups to teams (optionally removing), and to quota groups.
  - OAuth2 also maps groups to admin and restricted flags, and an attribute to SSH keys.
  - `SkipLocalTwoFA` per source.
  - **The IdP is trusted with privilege**, so the mapping is security-critical.
- **Auth chains** (order matters):
  - API (`routers/api/shared/middleware.go:50`): OAuth2 → HTTPSign → AccessToken → ActionRuntime → ActionTask → AuthorizedIntegration → Basic → ReverseProxy (optional).
  - Web: ReverseProxy → Session.
  - Mixed and LFS routes have their own chains (`routers/web/web.go:107-160`).
- **2FA:**
  - TOTP with replay protection (`LastUsedPasscode`) and a hashed scratch code.
  - A WebAuthn user can't use basic password auth.
  - TOTP over basic auth goes in `X-Forgejo-OTP`.
  - Git over HTTP refuses password auth for 2FA users.
  - `GLOBAL_TWO_FACTOR_REQUIREMENT` = none, all or admin.
- **Reverse proxy:** `X-WEBAUTH-USER`, `X-WEBAUTH-EMAIL` and `X-WEBAUTH-FULLNAME`, accepted only from `REVERSE_PROXY_TRUSTED_PROXIES` (default loopback). Optional auto-register.
- **Quotas** (`models/quota/*`):
  - Rules: a limit (-1 means unlimited) over subjects `size:all`, `size:repos:{all,public,private}`, `size:git:{all,lfs}`, `size:assets:*`, `size:wiki`. A subject falls back to its parent.
  - Evaluation:
    - Within a group, a deny wins.
    - Across groups, an allow wins.
    - Groups exist but none matches: deny.
    - No groups: the defaults apply.
  - `Evaluate` uses `<` and `Acceptable` uses `<=`.

## How a permission for (user, repo, unit) is computed
`models/perm/access/repo_permission.go:GetUserRepoPermission`:

1. Anonymous user on a private repo: None.
2. Check whether the user is a collaborator (`repo_model.IsCollaborator`).
3. `!HasOrgOrUserVisible(owner, user) && !collaborator`: None. **A collaborator bypasses owner visibility.**
4. Load the repo's units (minus globally disabled ones). Anonymous on a public repo: Read on all units.
5. Site admin or repo owner: Owner, with `UnitsMode=nil` (all enabled units).
6. Base mode: Read if the repo is public and the user isn't restricted, else None. An `access` table row overrides it.
7. **User-owned repo:**
   - Public repo, unrestricted user: each unit gets `DefaultPermissions.ToAccessMode(base)`.
   - Otherwise `UnitsMode=nil`, so the base mode applies to every enabled unit.
8. **Org-owned repo:**
   - A collaborator gets the base mode on every unit.
   - Teams that hold the repo (`GetUserRepoTeams`): a team with `authorize >= Admin` gives that mode on all units, and stops here.
   - Otherwise each unit gets the max across team unit modes.
   - Units no team grants, on a public repo for an unrestricted user, get the unit default (Unset means Read).
   - Units at None are dropped.
9. **Token reducer** (`GetUserRepoPermissionWithReducer`): reduces the base mode and every unit mode, and drops units at None.
10. **Actions task** on its own repo: Write on all units (Read for fork PRs) (`GetActionRepoPermission`).
11. **Result:**
    - The unit mode is `UnitsMode[unit]` if the map is set, else the base mode, but only if the unit is enabled.
    - No access, or the unit disabled: **404**.
    - Insufficient access: **403**, unless admin override is allowed (repo or site admin).
12. **Gates on top:**
    - token scope (category by method level);
    - public-only;
    - archived repos refuse writes;
    - mirrors are read-only;
    - `REQUIRE_SIGNIN_VIEW`.

**Proposed `x-permission` fields:** `unit`, `minMode`, `scopeCategory`, `publicOnlyCheck`, `adminOverride`, `notFoundIfUnitDisabled`, `rejectArchived`, `rejectMirror`.

## Security edge cases (design inputs)
- **Collaborators bypass Private owner visibility.**
- **Git write checks:** `git-receive-pack` is downgraded to a Read check at SSH (`routers/private/serv.go:339`) and HTTP (`githttp.go:188`), and the pre-receive hook enforces write per ref. **The gitdb AuthzProvider and PolicyHook must enforce write per ref**, or AGit-style pushes become an escalation.
- **SSH skips the permission check for public reads** (`serv.go:319`), and doesn't check that the Code unit is enabled.
- **Admin override is turned off by reducers only on the API path.** Git over HTTP applies the reducer separately.
- **Scope gaps:**
  - public-only checks only the first category;
  - session and basic auth carry no scope;
  - basic password auth is still allowed on the API.
- **The wiki "writable by all" default lowers Admins** to Write.
- **OAuth2 weak spots:** plain PKCE is accepted; redirect matching is case-insensitive on the path; refresh-token reuse goes undetected without `InvalidateRefreshTokens`.
- **Quota:** groups that exist but don't match deny.

## Decisions for the new forge
- **One permission function**, live (no denormalised `access` table, or one maintained in the same transaction). It's used by the REST and UI APIs, the gitdb AuthzProvider, the registry and Codeboard scope sync, so git and the API can't drift apart.
- **`x-permission` on every operation** with the fields above. Codegen produces the check, and a test asserts coverage.
- **Every request carries a scope.** Sessions get an implicit full user scope; there are no scope-less paths. No basic password auth on the API.
- **Write checks per ref**, in a single place (PolicyHook), for every push path.
- **Owners as a flag on the team**, not identified by name.
- **OAuth2:** S256 only, exact redirect URI matching (case-sensitive path), refresh-token rotation with reuse detection always on.
- **Visibility:** decide explicitly whether collaborators should bypass Private org visibility. Forgejo allows it.
- **Consider a real `internal` repo visibility** for enterprise and SaaS tenants, instead of relying on Limited owners.
- **IdP group mapping** (teams, admin, restricted) is privileged config. Audit every change to it.
