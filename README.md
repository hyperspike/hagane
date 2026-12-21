# Hagane

Hagane (鋼, Japanese for "steel") is the Hyperspike forge: a software delivery platform for teams whose code is written increasingly by agents. It is the system of record and the policy enforcement point for issues, pull requests, reviews, Actions, identity, permissions, the merge queue, review tiers and audit.

Status: **stage S2 in progress.** The spec toolchain from spike 2 runs at the root. The server runs on PostgreSQL (enterprise > org > repo tenancy under row-level security, roles as data, approvals and the audit log in the request's transaction) and on gitdb through its public API. `make all` runs lint, bundle, codegen (including sqlc), the tests and `tsc`.

| Path | What it is |
|---|---|
| `spec/` | The OpenAPI spec, by domain, and `permissions.yaml` (the permission catalogue, roles and scopes) |
| `dist/openapi.yaml` | The committed bundle: the base for `make breaking` and `make policy` |
| `cmd/specgen` | Convention checks, the policy diff, and the generated `internal/specmeta` and `mcp/tools.json` |
| `internal/api`, `client/` | oapi-codegen output: the strict server, and a Go client other modules can import |
| `internal/server` | Spec-driven middleware (authn, surface, permission, agent policy, audit, validation, problems) and handlers |
| `internal/mcpgw` | The MCP gateway: one REST call per tool call |
| `internal/store` | goose migrations, sqlc queries (`internal/store/db`), the request transaction and the permission function |
| `internal/fixture` | The development and test data set (`make serve` seeds it) |
| `internal/authz` | gitdb's AuthzProvider (`gitdb.authz.v1`): gitdb asks Hagane who may read, push, force-push, delete a ref or administer a repo |
| `internal/issuer` | Hagane as a token issuer: ES256 signing keys, `/.well-known/openid-configuration` and JWKS, and the tokens gitdb verifies |
| `internal/login` | OIDC sign-in for the SPA (`/login/{idp}`, `/logout`); `idptest` is a mock IdP for tests |
| `internal/scim` | SCIM 2.0 provisioning (`/scim/v2/Users`, `/Groups`): IdPs create, change and deactivate users and push their groups |
| `internal/gitdb` | `server.Git` on gitdb: gitdb's gRPC API through the `github.com/hyperspike/gitdb/api` client: `gitdb.git.v1` for repo contents and refs, `gitdb.admin.v1` for creating and renaming repos and syncing users |
| `tools/` | A separate module for heavy build tools (sqlc) |
| `web/` | The SPA: Vue 3 and vue-router, built by Vite into `web/dist`, which the binary embeds and serves at `/` (package `web`, with the CSP) |
| `web/src/api` | The SPA's generated types and client |
| `web/tokens.json` | The design tokens (from [spike 6](docs/spikes/ui-look/README.md)); `make generate` writes `web/src/styles/tokens.css` and the Octicons subset in `web/src/icons.gen.ts` |

## What it is

- **New code.** Forgejo v17 and v19 are the reference for behaviour, scope and look. They are not a codebase to fork, and nothing is copied from them: no code, CSS, templates or locale files.
- **API-first.** An OpenAPI 3.0 spec generates the Go server (oapi-codegen strict, `net/http`), the Go client, the SPA's types (openapi-typescript) and the MCP tools.
  - Every operation carries `x-permission`, `x-agent` and, on writes, `x-audit`.
- **Storage on gitdb.** Hagane has no local repos and no `git` binary. Git transport, reads, diffs, blame, merges, edits and conflicts all go through gitdb's public gRPC API (`gitdb.git.v1`, gitdb milestone M5, built 2026-12-20).
- **Postgres only**, with sqlc and goose. A transactional event outbox, S3 for blobs, and stateless pods.
- **UI:** a Vue 3 + Vite SPA, served by Hagane at `/` and talking to `/api/ui`. It recreates Forgejo's look and copies none of it.
- **Compatibility:**
  - the Actions runner protocol (forgejo-runner and gitea-runner);
  - GitHub Actions workflow syntax;
  - Gitea- and GitHub-shaped webhook payloads.

## Running it

- `make all`: the whole pipeline. Tests start PostgreSQL in Docker (testcontainers), or use `HAGANE_TEST_DATABASE_URL`.
- `make serve`: a development PostgreSQL in Docker, migrated and seeded, and the server on `127.0.0.1:8080`. Try `curl -H 'Authorization: Bearer tok-alice' localhost:8080/api/v1/repos/acme/widgets`.
- `make web-dev`: the SPA on `127.0.0.1:5173` with hot reload, proxying `/api/ui` to `make serve` with the fixture's session for alice (set `HAGANE_DEV_SESSION` for another). Open `localhost:5173/acme/widgets`.
- `make web`: build the SPA into `web/dist`; `make build` does it first. A binary built without it says so at `/`. `make web-check` type-checks the SPA, runs its unit tests, and lets only `SafeHtml.vue` insert HTML (Markdown from `getRenderedFile`, sanitized again by DOMPurify under Trusted Types).
- `hagane migrate` (as the schema owner, `HAGANE_MIGRATE_DATABASE_URL`) and `hagane serve` (as `hagane_app`, `HAGANE_DATABASE_URL`).

**Secrets.** (The issuer's signing keys are under *Signing keys*, below.) The secrets Hagane has to use, not just check (an identity provider's client secret, an audit stream's HMAC key or Splunk token), are sealed outside Postgres and stored only as ciphertext (`hgs1:…`). Each one is bound to its table, column and row, so a value copied to another row, or a backup without the key, opens to nothing.
- **OpenBao** (or Vault) Transit, for production: `HAGANE_BAO_ADDR` and `HAGANE_BAO_TOKEN_FILE`, re-read on each use so an agent can renew the token. The mount is `HAGANE_BAO_TRANSIT_MOUNT` (default `transit`) and the key `HAGANE_BAO_TRANSIT_KEY` (default `hagane-secrets`, an aes256-gcm96 key created on first use). The token needs create and read on the key, and encrypt and decrypt with it. The key never leaves OpenBao, and rotating it there leaves old values opening.
- **A key file**, for development: `hagane secrets keygen <file>`, then `HAGANE_SECRETS_KEY_FILE`. The file must be mode 0600.
- With neither, `hagane serve` warns and refuses to take secrets (503 `no_secret_store`) rather than keep them in the clear.

`hagane secrets check` says whether the store answers. `hagane secrets migrate` seals, in place, the secrets stored before sealing; until then they're still used as they are. AWS, GCP and Azure KMS come later, behind the same interface.

**gitdb.** `hagane serve` uses gitdb when `HAGANE_GITDB_ADDR` is set (with `HAGANE_GITDB_TOKEN`, and `HAGANE_GITDB_INSECURE=1` for plaintext), and an in-memory fake otherwise. The mapping:
- one gitdb org per Hagane org (`orgs.gitdb_org`), and each repo stores gitdb's `int64` id (`repos.gitdb_id`), by which every call addresses it;
- a live repo's gitdb path is `org/<lowercased name>`. Renames carry over with a 30-day redirect, and a soft delete renames the gitdb repo to `deleted-<uuid>` so the name is free (restore renames it back);
- Hagane calls as its forge service account, which needs an org-admin grant in each gitdb org, and `act_as` (`gitdb service-account act-as <org> <name> on`). On `gitdb.git.v1` it acts for the signed-in user (`gitdb-acting-for`): gitdb's ref log and event stream record the service account and that user, and gitdb asks the AuthzProvider about the user. An agent's calls act for its human. A user `hagane sync-gitdb-users` hasn't reached yet is the service account's alone, as are creating a repo (gitdb would ask about a repo Hagane hasn't recorded yet) and renaming a branch (to gitdb a delete and a HEAD move, which need more than the rename does). A user disabled in gitdb is refused through Hagane too. `hagane serve` warns at startup when the service account lacks `act_as`: every signed-in user's gitdb call is refused until it has it;
- gitdb stores SHA-1 repos only, so `object_format` defaults to `sha1` and `sha256` is refused;
- users, bots, agents and orgs share one namespace, as in gitdb (every gitdb user has a personal org).

**Signing in.** Each enterprise names its OIDC identity providers (`identity_providers`), added with `hagane idp add <slug> --enterprise <slug> --issuer <url> --client-id <id> [--client-secret-file <file>] [--name <name>]`, as the schema owner. The name is what the SPA's sign-in button says (`listIdentityProviders`, which anyone may call). For Entra ID, `--entra-tenant <tenant id>` in place of `--issuer` sets the tenant's own issuer and `oid` as the subject (Entra's `sub` is pairwise). `oid` is unique only within a tenant, so the store refuses an Entra provider on `/common` or `/organizations`, on another tenant's issuer, or with another subject claim, and sign-in also checks the token's `tid`. `GET /login/{idp}` runs the authorization-code flow with PKCE, a nonce, and a state bound to the browser by a cookie. The callback verifies the ID token and signs in the person linked to its subject (`external_identities`):
- the subject is the ID token's `sub`, or the claim the IdP's `subject_claim` names, so it matches the `externalId` SCIM provisioned;
- an unknown subject is refused unless the IdP has `auto_provision`, which creates a user in the IdP's enterprise named by `preferred_username`. The name must be free (users and orgs share one namespace) and follow gitdb's rules;
- the session is the `__Host-session` cookie (Secure, HttpOnly, SameSite=Lax), which only `/api/ui` reads. It ends at the IdP's lifetime (12h by default), after its idle timeout (2h), at `POST /logout`, or when the IdP is disabled;
- every sign-in, refused sign-in and sign-out is audited with the IdP's `amr` and `acr`, the source address and the user agent.

The enterprise's owners also manage providers through the API (`/api/v1/enterprises/{enterprise}/identity-providers`, `enterprise.idps.write`, granted only by the scope `enterprise:sso`, since whoever controls sign-in controls every account). They can add one (`oidc`, or `entra` with its tenant), change it, or disable it, which ends its sessions at once. A provider's settings never include its secret: `client_secret` is write-only (on create or update; `""` removes it), sealed in the secret store, and `has_client_secret` says whether there is one. `hagane idp secret <slug> --client-secret-file <file>` sets it too. A provider may **require an authentication context** (`required_acr`, any of): sign-in asks for it (`acr_values`) and refuses an ID token whose `acr` is none of them (`acr_insufficient`).

**Per-org SSO.** The enterprise's owners can require a provider for an org (`PUT /enterprises/{enterprise}/orgs/{org}/sso`). People then reach the org's teams and repos, past what anyone may see, only with a session from that provider, or with a token while they have an identity there (from SCIM or a sign-in; deprovisioning takes it away). An agent is held to its human's identity; bots aren't held. Over git, where there's no session, the identity decides. The API answers 403 `sso_required` and names where to sign in. Enterprise operations aren't held, so the enterprise's owners can always change or lift the requirement.

**Provisioning (SCIM 2.0).** An IdP provisions its enterprise's people at `/scim/v2` with a bearer token of its own (`hagane scim-token <idp>`, as the schema owner; an earlier token keeps working for a day, so rotating breaks nothing). It sees and changes only the users and groups it provisioned. Filters are `attribute eq "value"` (`userName`, `externalId` or `id` on users; `displayName`, `externalId` or `id` on groups), which is what Entra and Okta send; PATCH takes both their styles (paths with string booleans, or a value object). Bulk, sorting and ETags aren't offered.
- **Users.** A user's login is its `userName`, or the part before `@`, and doesn't change. It signs in as its `externalId`, which is required: the IdP's immutable id for the person (Entra's objectId, Okta's user id), as its ID tokens carry it in the IdP's `subject_claim`. Never the `userName`: an IdP can give an email address to someone else, who would then sign in to the account it used to name. A person already linked to that subject (who signed in before SCIM) is adopted, not duplicated. Attributes Hagane doesn't keep are ignored.
- **Deprovisioning.** `active: false`, or a DELETE, takes effect in the same transaction: the account and its agents are soft-deleted, and every token and session they hold is revoked. gitdb's AuthzProvider is told at once and refuses them, and their gitdb identity is unlinked, so a git token already issued stops on its next use. Reactivating restores the account, not its old credentials or its agents. A DELETE also drops the user from its groups; the IdP creating it again adopts the same account.
- **gitdb.** Creating or reactivating a user makes its gitdb user and links it to Hagane's issuer then, so it needn't wait for `hagane sync-gitdb-users`. A gitdb failure is logged and the sync catches up.
- **Groups** are the enterprise's IdP groups, with their members (users of the same IdP). A team linked to a group takes its members from it (see Teams), so SCIM changing the group changes the team's access at once.
- Every change is audited (`scim.user.created`, `.updated`, `.deleted`, `scim.group.*`, `scim.token.created`) with the IdP as the actor.

Setup, per IdP: `hagane scim-token <idp>` prints the base URL (`$HAGANE_BASE_URL/scim/v2`) and the token for the IdP's provisioning settings.

**Members and collaborators.** An org's members (`/api/v1/orgs/{org}/members`) are its own, each with an org role, and those who are members only through its teams (`"direct": false`). Its members see them (`org.members.read`) and its owners manage them (`org.members.write`). Agents may read but not change members:
- `PUT .../members/{login}` with `{"role": "owner"}` adds a user or bot of the enterprise, or changes their role. The default role is `member`. You can give only a role whose permissions you hold, and that rule is RLS's (`hagane_org_role_grantable`) as well as the handler's. The org always keeps an owner, so demoting or removing the last one is a 409;
- `DELETE .../members/{login}` takes everything away in one transaction: the membership, their place on the org's teams, and their own roles on its repos. Rejoining restores none of it. Someone on a team linked to an IdP group is a 409, because the IdP must drop them from the group;
- a collaborator has a role on one repo of their own (`PUT /api/v1/repos/{owner}/{repo}/collaborators/{login}` with `{"role": "write"}`, `repo.collaborators.write`, held by admins). They must be a member of the repo's org first, so an outside contributor is added as a `member` with no teams. The grant counts only while they stay a member (`"active"`). Writers can list collaborators.

**Custom roles.** A role is a set of the catalogue's permissions (`spec/permissions.yaml`). Built-in roles are its presets. An enterprise adds its own repo and org roles (`/api/v1/enterprises/{enterprise}/roles`), which are given exactly as built-in ones are: to teams on repos, to collaborators and to org members:
- a repo role holds only `repo.*` permissions and an org role only `org.*` ones. An org role may also carry a repo role on every repo of the org (`"repo_role": "read"`), as `owner` carries `admin`. A custom name can't be a built-in role's, so a name always means one role;
- changing a role's permissions changes everyone's access at once, gitdb's included. A role that someone holds, or that an org role carries, can't be deleted (409). Built-in roles can't be changed;
- every principal of the enterprise sees its roles (`enterprise.roles.read`). Its owners manage them (`enterprise.roles.write`). The first owner is made with `hagane enterprise-owner <enterprise> <login>` as the schema owner (`-remove` reverses it), and that is audited. There is no API for owners yet;
- nobody can give a role whose permissions they don't hold (see Members), so a custom role can't be used to escalate.

**Teams.** A team is in one org (`/api/v1/orgs/{org}/teams`), with members and a role on each of its repos (`PUT .../teams/{team}/repos/{repo}` with `{"role": "write"}`). Its members are members of the org (the built-in `member` role) and hold the team's repo roles. That's in the permission function, so the API, RLS and gitdb all see it at once:
- members are the enterprise's users and bots, added by login, or the members of an IdP group (`PUT .../teams/{team}/idp-group`, from the groups `GET /api/v1/orgs/{org}/idp-groups` lists). A linked team's members can't be changed by hand. Linking drops its own list, and unlinking leaves it empty;
- org owners manage teams (`org.teams.write`) and members see them (`org.teams.read`). Agents may read teams but not change them;
- a team's maintainers (`PUT .../members/{login}` with `{"role": "maintainer"}`) add, promote and remove its members and rename and describe it, as the built-in team role `maintainer` allows. Org owners hold that role on every team. Deleting a team, its repo roles and its IdP group stay the owners', and a trigger keeps that so under RLS too. An IdP-linked team has no maintainers: the IdP manages its members;
- a team's repo list shows only the repos the caller can see;
- deleting a team takes its access away at once. Its slug is then free for a new team, which starts empty.

- teams nest: a team may have a parent in its org (`"parent": "eng"` on creating or updating it). Members of a team hold the repo roles of every team above it, but aren't members of those teams. Only org owners move a team, since that changes access. The tree can't loop, nests at most 8 deep, and a team with child teams can't be deleted until they're moved or deleted.

**Bots and agents** belong to an org and are members of it. Neither has a password or a session; both authenticate with short-lived tokens:
- a **bot** is a service identity. The org's owners manage it (`/api/v1/orgs/{org}/bots`, `org.bots.write`), and it gets access as anyone does, through teams and collaborator roles. It may be bound to a SPIFFE ID (`spiffe_id`), one bot per ID, in a trust domain its enterprise trusts, and then authenticate as itself with a **JWT-SVID**, sent as its bearer token (see below);
- an **agent** acts for the member who created it (`POST /orgs/{org}/agents`, `org.agents.create`, users only). It can do only what both it and its human may, so its human gives it repo roles directly (`PUT /orgs/{org}/agents/{login}/repos/{repo}`) without `repo.collaborators.write`. Its human and the org's owners (`org.agents.write`) manage it; other members only see it;
- tokens (`.../{login}/tokens`) always expire: a bot's in at most 30 days (1 day by default), an agent's in at most 7 days (8 hours by default). `scopes` and `repositories` narrow one. A caller whose own token is narrowed mints only within it. The secret is shown once and stored as a hash;
- agents create and manage no bots or agents, their own tokens included;
- deleting one revokes its tokens and takes its teams, roles and membership at once. Its login stays taken.

**SPIFFE.** An enterprise's owners choose which SPIFFE trust domains it trusts (`/api/v1/enterprises/{enterprise}/trust-domains`, `enterprise.spiffe.write`). A domain's JWT bundle is either uploaded (public keys only; RSA keys need 2048 bits) or fetched from its SPIFFE bundle endpoint (the https_web profile). A fetched bundle is refreshed as its `spiffe_refresh_hint` says, at once when an SVID names an unknown `kid`, and must come from a public address unless `HAGANE_SPIFFE_ALLOW_PRIVATE=1`.

A JWT-SVID is accepted when all of these hold:
- an asymmetric key of its subject's domain signed it (never `none` or HMAC);
- its `aud` names Hagane (`HAGANE_SPIFFE_AUDIENCE`, the base URL by default);
- it hasn't expired, and expires within an hour;
- a live bot is bound to its subject.

A verified SVID becomes a credential of kind `svid` that expires with it. Its later requests take the ordinary lookup, and the audit names the bot and that credential. New keys, unbinding the bot, or no longer trusting the domain revoke these credentials at once. Agents and users can't authenticate this way. SVID credentials are forgotten a week after they expire.

The enterprise's owners also keep **bots of the enterprise's own** (`/api/v1/enterprises/{enterprise}/bots`, `enterprise.bots.write`, scope `enterprise:bots`): service identities, such as CI or a scanner, that outlive any one org. One is in no org until an org's owners add it (`setOrgMember`), and then gets access through teams and collaborator roles as any bot does. Deleting an org leaves it be. Its tokens name repositories as `org/name`, and only ones the minter can see.

**Per-run tokens**: a bot's or agent's token may be minted for one run (`run`: a CI job or an agent session, as its runner names it). A run names one token of its principal (a second is a 409). Every audit record made with that token carries the run, and `?run=` on the audit log and its export finds them. The run is part of the record's hashed canonical form, appended only when set, so older records verify as before.

**Rulesets** are the skeleton of the rules engine (`internal/rules`). A ruleset belongs to the enterprise (`/api/v1/enterprises/{enterprise}/rulesets`), an org (`/orgs/{org}/rulesets`) or a repo (`/repos/{owner}/{repo}/rulesets`). It restricts what may happen to the branches or tags it matches, in the repos it matches:
- rules: `creation` (nobody may create a matching ref), `update` (nobody may move an existing one, merging included), `deletion`, `non_fast_forward` (no force-push), `agents` (agents may not change a matching ref) `pull_request` (a matching branch moves only by merging a pull request, which must meet the rule's parameters; see Required reviews) `required_status_checks` (a pull request into a matching branch merges only once its head's required statuses succeed; it refuses no push; see Status checks) and `merge_queue` (a pull request into a matching branch merges through the branch's merge queue; see Merge queue);
- conditions are globs on the ref name, plus `~DEFAULT_BRANCH` and `~ALL`. An org's or enterprise's ruleset also picks its repos: by name (`repository_name`, case-insensitive), by custom property (`repository_property`: every `include` target matched, no `exclude` one), or both. A repo's own ruleset follows the repo through a transfer;
- every layer applies, so the most restrictive wins. A ruleset's bypass actors are exempt from it alone. An actor is a user or bot, a team of the repo's org, or a repo role (whoever holds all of its permissions on the repo). Agents never bypass;
- `enforcement` is `active`, `disabled` or `evaluate`. Evaluate refuses nothing and audits what it would have refused (`ruleset.evaluated`), so a policy can be tried first;
- the same rules hold over git and the API. Hagane's branch writes check them before calling gitdb. Over git, the AuthzProvider checks deletes and force-pushes (DELETE_REF, FORCE_PUSH) and the `agents` rule. Hagane also serves gitdb's **policy hook** (`gitdb.hook.v1`, on `HAGANE_AUTHZ_LISTEN`), which sees each ref's old and new ids and so decides `creation` and `update` exactly. Point gitdb's `policy_hook_addr` at it and set `HAGANE_GITDB_POLICY_HOOK=1`. Without the hook, Check can't tell a create from an update, so either rule refuses any write to its refs: it fails closed. A change to a ruleset tells gitdb at once. A refused API write is a 403 `ruleset_violation`, and over git the push is refused with the ruleset's name;
- `GET /repos/{owner}/{repo}/rules?ref=` lists what applies to a ref from every layer, and whether you bypass it, for anyone who can read the code. The enterprise's owners manage its rulesets, an org's owners the org's, and a repo's admins the repo's (maintainers can read them).

**Custom properties** label repos for rulesets to select on. The enterprise's owners define them (`/api/v1/enterprises/{enterprise}/properties`): a name, a type (`string`, `single_select`, `multi_select` or `true_false`), the allowed values of a select, and a default. A required property must have a default, so every repo has a value. A repo's values are read and replaced at `/repos/{owner}/{repo}/properties`. A property's `editable_by` says who sets them: `enterprise` (the default: only its owners, in bulk with `PATCH /enterprises/{enterprise}/repo-properties`) or `repo_admins`. Under the default, a repo's admins can't move their repo out of a ruleset by relabelling it. A property a ruleset selects on can't be deleted, and an allowed value a repo holds can't be removed. A change to a repo's values tells gitdb at once, as a ruleset change does.

**Linear history** (`required_linear_history`): no merge commit reaches a matching branch. Over git, the policy hook walks the push's new commits from each such ref's new tip and refuses one that brings a merge. Through Hagane, a pull request merges into it by squash or rebase (a fast-forward is checked for merges in what it brings), auto-merge and the merge queue can't be set to `merge`, and update-branch on a protected head must rebase. Required reviews and checks are pull-request rules, below. Not yet: signed commits.

**Transfers.** A repo moves to another org of its enterprise in two steps, as in gitdb:
- its admin offers it (`POST /api/v1/repos/{owner}/{repo}/transfer` with `{"new_owner": "beta"}`), and can withdraw the offer (`DELETE` on the same path);
- the new org's owners (`org.transfers.respond`) see the offer (`GET /api/v1/orgs/{org}/transfers`) and accept or decline it (`POST .../transfers/{id}/accept` or `/reject`). An offerer who may accept for the new org completes the transfer in one call.

How it behaves:
- gitdb holds the repo read-only while it's on offer, and the offer lapses after 7 days;
- on accepting, the repo is the new org's in Hagane at once. gitdb's reconciler moves its git path within seconds, and the old path stops working;
- the old org's teams lose their roles on the repo. The new org gives roles to its own teams on accepting (`{"teams": [{"team": "core", "role": "write"}]}`). People's own repo grants stay, and count only for members of the new org;
- the repo keeps its name, so a repo by that name in the new org is a 409. Transfers out of the enterprise are refused.


**gitdb asks Hagane.** With `HAGANE_AUTHZ_LISTEN` set, `hagane serve` also serves gitdb's AuthzProvider. gitdb's router then asks Hagane about every git fetch and push and every gitdb API call, and gitdb's own grants count for nothing:
- principals and repos are named by gitdb's ids. `hagane sync-gitdb-users` creates Hagane's users and bots in gitdb and records their ids (agents act through Hagane's API). A re-run is safe: a user gitdb already has is looked up, and one a gitdb admin disabled stays disabled, with a warning. An account gitdb has and Hagane doesn't is refused;
- the decision uses the same permission functions as Hagane's API: read needs `repo.contents.read`, push `repo.branches.write`, force-push and ref deletion `repo.branches.delete`, and SetHead `repo.settings.write`. Nobody rewrites or deletes the default branch over git, and agents can't rewrite or delete branches over git at all, since those need an approval through Hagane's API;
- the forge's own account (`HAGANE_GITDB_FORGE_ID`) may do anything, since Hagane authorized the request first; acting for a user, it gets that user's answer;
- gitdb caches answers for a minute. A change to a membership, grant, role or repo notifies `hagane_authz` from the database, and the provider streams it to gitdb (Watch), so it applies at once. gitdb re-checks every write uncached right before it commits, so a revoked push is refused even without a notice.

**Git tokens.** Hagane signs the tokens gitdb accepts for git over HTTPS. `POST /api/v1/user/git-tokens` returns a JWT (ES256, `aud: gitdb`, `sub`: the principal's id) to use as the git password. gitdb asks Hagane about everything it does, so it can do no more than its user. Its `gitdb_scope` claim also keeps it within the credential that asked: that credential's repositories, and read-only unless it may push. Agents don't get them. Setup, once per gitdb:

```sh
gitdb issuer add --oidc $HAGANE_BASE_URL --audience gitdb --user-tokens
hagane sync-gitdb-users        # create Hagane's users in gitdb and link them to Hagane's issuer
```

Leave `--auto-provision` off: Hagane links users itself, and with it on, the next token for an unlinked subject would make a fresh gitdb user. `hagane serve` checks gitdb's trust at startup and warns if git tokens won't work.

**Signing keys.** With OpenBao (`HAGANE_BAO_ADDR`), the issuer signs with a Transit `ecdsa-p256` key, `HAGANE_BAO_ISSUER_KEY` (default `hagane-issuer`, created on first use). The private key never leaves OpenBao. Each version of the key is one JWKS key, and its `kid` is the key's thumbprint. The token needs read and create on the key, update on `sign/<key>`, and to rotate, update on `keys/<key>/rotate`.
- Without OpenBao (development), keys live in `signing_keys`, and `hagane serve` warns.
- On a server's first start with OpenBao, the keys in `signing_keys` are handed over: their private halves are deleted, and their public keys stay published for 8h, so tokens they signed still verify.
- `hagane rotate-signing-key` signs with a new key, on either backend, and keeps the previous one published, so rotate no more often than tokens live (8h at most).

The gitdb tests run gitdb in-process (`github.com/hyperspike/gitdb/gitdbtest`) on the same test PostgreSQL. Until gitdb is published, `go.mod` replaces both gitdb modules with `../gitdb`, so this repo needs gitdb checked out beside it.

**Audit log.** Every audited write (`x-audit`), sign-in, SCIM change, git rule evaluation and CLI change is recorded in the same transaction as the change itself. Each record carries the actor, the human an agent acted for, the credential, the approval, the source address, the user agent, the org it concerns and a `detail` object saying what changed:
- each enterprise's records form a **hash chain**: `seq` counts them from 1, and `hash` is `sha256(prev_hash || canonical)`. The canonical form is a JSON array of the fields in a fixed order, documented on `verifyEnterpriseAuditLog`, so a verifier outside Hagane can recompute it. Records can't be changed or deleted, by the server or the schema owner, outside an explicit maintenance session. `GET /api/v1/enterprises/{enterprise}/audit-log/verify[?from_seq=]` recomputes the chain and names the first broken record;
- the enterprise's owners read all of it (`/enterprises/{enterprise}/audit-log`, `enterprise.audit.read`), and an org's owners read the records about their org and its repos (`/orgs/{org}/audit-log`, `org.audit.read`). Agents read none of it. Filters: `actor`, `event` (exact, or a prefix ending in `.`), `resource`, `org`, `since` and `until`. Pages are newest first;
- writes to one enterprise's log are serialized (one advisory lock per enterprise, held until commit). That is fine at this scale, and is the thing to watch under load;
- **anchors**: hourly, the server's audit worker writes each enterprise's chain head (seq and hash) to S3 under Object Lock in compliance mode (`HAGANE_AUDIT_ANCHOR_BUCKET=s3://bucket/prefix`; the bucket must have Object Lock, which startup checks). Until it expires (7 years by default) nobody can change or delete it, including the bucket's owner and the database's. Verify checks every anchored record against its anchor, which catches rewriting the whole chain from some record on. `GET .../audit-log/anchors` lists them, each with its object's location and version;
- **export**: `GET /enterprises/{enterprise}/audit-log/export` (and `/orgs/{org}/audit-log/export`) returns up to 50,000 records, oldest first, as JSON lines or CSV (`format=csv`), with the list's filters. `X-Hagane-Next-Seq` says where the rest starts. CSV cells that a spreadsheet would read as a formula are prefixed with `'`;
- **SIEM streams** (`/enterprises/{enterprise}/audit-log/streams`, `enterprise.audit.write`) deliver records in order, at least once, in batches. `https` posts JSON lines signed with HMAC-SHA256 (`X-Hagane-Signature: sha256=…`). `splunk_hec` posts to a Splunk HTTP Event Collector. A failing stream backs off from 10s up to 15 minutes, and shows `last_error`. A stream starts at the chain's head unless `backfill`. Its URL must be HTTPS and must resolve to a public address (checked on the address dialled; `HAGANE_AUDIT_STREAM_ALLOW_PRIVATE=1` lifts that). Its secret is write-only and sealed in the secret store;
- **retention** (`PUT .../audit-log/settings`, `{"retention_days": 400}`, at least 30, null to keep everything) removes records older than that, but only up to an anchored record that every enabled stream has delivered. The chain then verifies from the first record kept, against that anchor (`first_seq` in verify). Each removal is itself audited (`audit.pruned`). Without anchors nothing is removed;
- several replicas can run the worker: each job takes a transaction-scoped advisory lock first.

Not yet: the Iceberg export.

**Behind a proxy.** `HAGANE_TRUSTED_PROXIES` lists the proxies (CIDRs or addresses) whose `X-Forwarded-For` names the client, for the audit log's `source_ip` and sign-in records. The header is read right to left, skipping the trusted proxies' own addresses, and the first address that isn't one is the client. Anything to its left was written by the client and is ignored, as is the header from a peer that isn't trusted. Unset, the peer is the client. Trusting every address (`0.0.0.0/0`) is refused.

**Creating an org.** `POST /api/v1/enterprises/{enterprise}/orgs` (`createOrganization`, with `enterprise.orgs.create`, which the enterprise's owners hold; a token needs `enterprise:admin`) makes an org whose owner is the caller, a user. Its login must be a name no user, org or reserved word has (409 `name_taken`). Hagane then creates the org in gitdb as its service account. If gitdb fails, the request rolls back, and a retry finds gitdb's org already there. With Hagane as gitdb's authz provider, the service account needs no grant on the new org. `getAuthenticatedUser` lists the caller's `enterprise_permissions` (as the token's scopes allow), so a page can offer this only to those who may. `PATCH /orgs/{org}` (`updateOrganization`, with `org.profile.write`) sets its display name; the login doesn't change. Reserved names (00022, 00050) are the site's own top-level paths, the web app's (`/login`, `/new`, `/organizations`) among them.

**Deleting an org.** `DELETE /api/v1/orgs/{org}` (its owners; a token needs the `org:delete` scope, which no other scope includes) soft-deletes the org with its live repos, bots and agents, and revokes the bots' and agents' tokens. Nothing of it is reachable over the API or git. The enterprise's owners see deleted orgs (`GET /enterprises/{enterprise}/deleted-orgs`) and may restore one (`POST .../deleted-orgs/{org}/restore`, `enterprise.orgs.restore`) until its retention passes. It comes back with exactly what was deleted with it; tokens stay revoked.

**Retention and legal hold.** A deleted repo, branch, user, bot, agent or org stays restorable for the enterprise's `deleted_retention_days`: 90 by default, at least 7 (`PUT /api/v1/enterprises/{enterprise}/retention`). After that, the server's hourly purge erases it, from gitdb first and then from Hagane. If gitdb fails, the purge leaves it for the next round:
- **a repo** is erased from gitdb at once, skipping gitdb's own delete grace, then from Hagane with its grants, team grants, rulesets, transfers and branch restore points (`repo.purged`);
- **a branch's** restore point is forgotten (gitdb collects the objects itself);
- **a user, bot or agent** is erased from gitdb (`EraseUser`). Hagane keeps a tombstone, `deleted-<id>`, so what names it still resolves, but deletes its credentials, identities, SCIM record, memberships and grants (`principal.purged`). Its login is free again;
- **an org** waits until its repos, bots and agents are purged. Then it is erased from gitdb (`EraseOrg`: its replicas, pools and backups go and its key is destroyed), and Hagane keeps a tombstone, `deleted-org-<id>`, without teams, members or rulesets (`org.purged`). Its name is free again;
- **the audit log** keeps the login, source address and user agent with which a purged user acted. Its records are hash-chained and can't be edited, so they go only with the audit log's own retention.

A **legal hold** (`/enterprises/{enterprise}/legal-holds`, `enterprise.holds.write`, enterprise owners) stops that for what it covers:
- *scopes:* the whole enterprise, an org, a repo, or a user. An org hold also covers the org's bots and agents, and repos the org has since transferred away. A user hold also covers the user's agents. A repo hold names every repo the name had in the org when it was placed, live or deleted, by id, so a rename doesn't escape it;
- *audit log:* while any hold in an enterprise is active, its audit log is not pruned either;
- *immutable:* a hold is never changed or deleted, by the server or the database's owner. It is only released (`POST .../legal-holds/{id}/release`), once;
- *confidential:* holds and their reasons are seen only with `enterprise.holds.read`. A held repo's admins notice nothing except that it isn't purged. Tokens need the `legal:read` or `legal:admin` scope; `enterprise:admin` doesn't reach holds;
- *races:* a hold and a purge in the same enterprise take turns (an advisory lock), so a hold placed mid-purge waits and a purge after it sees the hold.

Not yet: crypto-shred of a user's audit trail, which a hold will refuse.

**Issues** (S3; `/repos/{owner}/{repo}/issues`). Issues share one number sequence per repo with the pull requests to come, and a number is never reused.
- **Who may do what:** reading takes `repo.issues.read`. Opening, commenting and reacting take `repo.issues.create`. Both are in the read role, so anyone signed in who can read a public repo may open an issue in it. Authors edit and close their own issues and comments; an agent's human counts as the author. `repo.issues.triage` (the write role) does all that to anyone's, and sets labels, assignees, the milestone and the lock. Setting any of those without triage is a 403, never dropped silently. Deleting (`repo.issues.delete`, admin) is soft and audited. The scopes are `issues:read` and `issues:write`.
- **Locked and archived:** while an issue is locked, only triagers comment, react or edit (409 `locked`). An archived repo takes no writes (409 `archived`). `viewer_can` on each issue and comment says what the caller may do.
- **Labels and milestones** (`repo.labels.write`): an exclusive label allows one label of its scope per issue (its name up to the last `/`, like `kind/bug`). Adding another replaces it. Archived labels stay on their issues.
- **Assignees:** at most 10, each of whom must be able to read the repo's issues themselves.
- **Timeline and search:** the timeline (`listIssueTimeline`) interleaves comments with what changed: closed, reopened, renamed, labeled, assigned, milestoned and locked, and their reverses. `q` searches titles and bodies with Postgres full-text search.
- **Bylines:** authors, assignees and actors appear even across enterprises on a public repo, through `hagane_principal_refs`. A purged principal is `ghost`.

**Event outbox** (`listRepoEvents`, 00035). Every issue, comment, label and milestone change writes an event in the same transaction: `issue.opened`, `issue.labeled`, `issue_comment.created` and so on, each carrying the resource after the change and what changed. Each enterprise's events are numbered gapless in commit order, so a consumer resumes with `after=<last seq>` and never skips one. Delivery is at least once, so dedupe on `id`. A reader sees only the events about what they may read: issue events need `repo.issues.read`.

**Push events** (00044, `internal/server/pushes.go`). `hagane serve` consumes gitdb's `StreamRefUpdates`, every committed ref change by git or API, from a cursor it stores. The first run starts from now. Each (repo, generation) is handled once.
- **The outbox:** each branch or tag change writes `push.created`, `push.updated` or `push.deleted` (readable with `repo.contents.read`): the ref, before and after, `via` git or api, and the pusher. The pusher is the user a service acted for, else whoever pushed. If Hagane doesn't know them, or it's Hagane's own write, the actor is `hagane`, a bot.
- **Open pull requests:** a push to a head updates `head_sha`, adds a `head_updated` entry, writes `pull.synchronize` and mirrors a fork's head into the base. Hagane's own head writes (updating the branch, applying suggestions) record this in their request, and the stream finds nothing left to do.
- **Merges outside Hagane:** a push to a base records its new tip. If the head is now in the base, pushed there outside Hagane, the pull request is merged by the pusher, with no `merge_method`, and closed (`pull.merged`, with `outside`). It's audited as `pull.merged` (operation `push`, by the pusher) in the same transaction (00049). Hagane's own merges are left to their request.
- **Events are lighter:** `pull.*` events from the stream carry the pull request's number and branches, not the whole pull request.
- **Running:** the consumer runs as no one, through worker-only functions, and prunes its record of handled transactions after 30 days.

**Webhooks** (00038, `internal/webhook`; `/repos/{owner}/{repo}/hooks`, `/orgs/{org}/hooks`). A repo's admins (`repo.webhooks.*`) or an org's owners (`org.webhooks.*`, every repo's events) create a hook with an HTTPS URL and event patterns: an exact type (`issue.opened`), a prefix (`issue.*`) or `*`.
- **Who gets what:** delivery starts with the next event, and a hook is delivered only the events its creator may still read. A creator who loses access, or is purged, stops their hooks' deliveries. Events while a hook is inactive are skipped, not queued.
- **The request:** each delivery is a POST of the event as JSON. It is signed the Standard Webhooks way: `webhook-id` (the event id), `webhook-timestamp`, and `webhook-signature` (`v1,` and the base64 HMAC-SHA256 of `id.timestamp.body`, keyed by the bytes after `whsec_`). It also carries `X-Hub-Signature-256` (`sha256=` and the hex HMAC of the body, keyed by the secret as it is) for GitHub-style receivers, and `X-Hagane-Event` and `X-Hagane-Delivery`.
- **The secret:** without one given, the server makes a `whsec_` secret and shows it once, as it does on `rotate_secret`. It is sealed in the secret store (503 without one).
- **Retries:** any 2xx is delivered. Anything else is retried after 10s, 1m, 5m, 30m, 2h, 6h and 12h, then the delivery fails: a dead letter, which redelivery puts back in the queue with the same `webhook-id`.
- **Order and duplicates:** delivery is at least once, and a delivery is claimed for a 2-minute lease, so a worker that dies mid-send means it goes again. Receivers dedupe on `webhook-id` and order by `seq`.
- **Deliveries and the network:** deliveries are listed for 30 days. The worker runs in `hagane serve` and refuses private, loopback and link-local addresses unless `HAGANE_WEBHOOK_ALLOW_PRIVATE=1`.

**Pull requests** (00040; `/repos/{owner}/{repo}/pulls`). A pull request is an issue of kind `pull`. Its title, body, state, labels, assignees, milestone, comments, reactions, lock and timeline are the issue's, through the issues API at the same number, which marks it with `pull_request` and leaves it out of `listIssues`.
- **Branches:** both are in the repo itself. Hagane keeps the commits it last saw, and `getPull` and every write read the branches afresh: ahead and behind, files changed, and `mergeable` from gitdb's merge-tree. Renaming a branch takes open pull requests with it.
- **Permissions:** `repo.pulls.read` and `repo.pulls.create` (the read role) read, open, review and comment on lines. `repo.pulls.merge` (write) merges, updates branches and dismisses reviews. Triagers edit anyone's and ask for reviews; authors edit and close their own. The scopes are `pulls:read` and `pulls:write`.
- **Merging:** methods are `merge`, `squash`, `rebase` and `fast_forward`, through gitdb's `MergeBranch` as the caller. The base's rulesets apply as to a push. `sha` pins the head you reviewed (409 `head_moved`), and `delete_branch` removes the head afterwards. Conflicts are 409 `merge_conflict`, with their paths. An agent's merge waits for its human (`x-agent: approve`). The merge happens in gitdb before the request's transaction commits, so every check comes first.
- **Update branch:** merges base into head, or rebases head onto base (`REBASE_ONTO_SOURCE`). The head's rulesets apply.
- **Reviews:** a review approves, requests changes or comments, on the head commit it names. Authors only comment on their own. Once the head moves, a review is `stale` and a line comment `outdated`. The review decision comes from each reviewer's latest approval or request for changes that isn't dismissed. Mergers dismiss reviews.
- **Line comments:** they thread by `in_reply_to` (a reply to a reply joins the thread), and cover one line or a range (`start_line` to `line`). The pull request's author, the thread's author or a triager resolves a thread. A new thread started outside a review gets a `line_commented` timeline entry (path, line, side, commit), so it sits in order with the rest of the conversation.
- **Review requests** (`requestPullReviewers`): users who can read the pull request, or teams of the repo's org (`team_reviewers`). A team member's review answers the team's request.
- **Pending reviews** (00042): `event: pending` starts a review that only its author sees, enforced by row security. Line comments join it with `review_id`, and `submitPullReview` publishes it as approve, request changes or comment. Until then nothing about it reaches the timeline or the outbox. `deletePullReview` discards it, and each author may have one pending review per pull request.
- **Suggestions:** a line comment with a fenced `suggestion` block proposes those lines in place of its line or range. `applyPullSuggestions` commits one or more of them to the head as the caller, in one commit through gitdb's `CommitFiles`, and resolves their threads. Applying needs `repo.branches.write` and passes the head's rulesets. A suggestion applies only on the current head, on the right side, and where it doesn't overlap another.
- **Events:** the outbox gets `pull.*`, `pull_review.*`, `pull_review_comment.*` and `pull_review_thread.*`, readable with `repo.pulls.read`.

**Forks** (00043, `internal/server/forks.go`; `/repos/{owner}/{repo}/forks`). `createFork` forks a repo into an org where you hold `org.repos.create`, through gitdb's `ForkRepo` as the service account. The fork shares its network's object pool. It takes the source's visibility, except that a non-public source forked into another enterprise is private there. With `default_branch_only` (the default), only the default branch is kept. `listForks` lists a repo's forks you can see. `syncForkBranch` fast-forwards a fork's branch to the upstream's of the same name, and a diverged branch is a 409.
- **Pull requests from forks:** `head_repo` (`owner/name`) names a repo of the base's network that you can read. Hagane mirrors the head's tip into the base as `refs/pull/N/head`, as the service account, whenever it reads the head. Compare, review, required reviews and merging then work in the base alone, so the base's readers needn't see a private fork. Updating the head and applying suggestions write to the fork as the caller, and need `repo.branches.write` there. `delete_branch` doesn't reach a fork. Renaming the fork's branch takes the pull request along. Over git, nobody pushes `refs/pull/` (Hagane's AuthzProvider).

**Required reviews** (00041, `internal/server/required.go`). A ruleset's `pull_request` rule on the base sets what a pull request needs before it merges. Its parameters are `required_approving_review_count` (0-10), `dismiss_stale_reviews_on_push`, `require_code_owner_review` and `required_review_thread_resolution`.
- **What counts:** each reviewer's latest approval or request for changes that isn't dismissed. It counts only from someone who may merge (`repo.pulls.merge`) and isn't the author or the author's human. With `dismiss_stale_reviews_on_push`, an approval counts only for the head as it is now. Any request for changes blocks.
- **Blockers:** `getPull` lists what each rule still needs as `merge_blockers` (`approvals`, `changes_requested`, `code_owners`, `threads`), naming the ruleset. `viewer_can.merge` is false while one blocks you. Merging then is a 409 `merge_blocked`. A rule in evaluate mode, or one you bypass, only reports; the merge audits `ruleset.evaluated`.
- **Over git:** the branch takes no direct push, so a pull request merges as Hagane's service account, after Hagane has checked the caller and every rule.
- **CODEOWNERS:** read from the base, at `.hagane/CODEOWNERS`, `.github/CODEOWNERS`, `CODEOWNERS` or `docs/CODEOWNERS`, the first found. Lines are a gitignore-style pattern and owners (`@login`, `@org/team`), and the last matching line wins. A team of the repo's org counts its members. Opening a pull request asks its files' owners, users and teams, for reviews.

**Status checks** (00045, `internal/server/statuses.go`). CI reports on a commit with `createCommitStatus` (`POST /repos/{owner}/{repo}/statuses/{sha}`): a state (`pending`, `success`, `failure`, `error`) in a context (default `default`), with a description and an http(s) `target_url`.
- **Who:** it needs `repo.statuses.write`, which the write role holds. The `repo:status` OAuth scope grants only it, for CI tokens.
- **Reading:** each POST adds a record; a commit's status in a context is its latest. `getCombinedStatus` (`GET .../commits/{sha}/status`) lists them and combines them: failure if any failed or errored, pending if any is pending or none reported, else success. Each status writes `status.created` to the outbox. A commit takes at most 1000.
- **Required:** a `required_status_checks` rule names its contexts (`required_status_checks: [{context}]`). Until each has succeeded on the head, the pull request's `merge_blockers` include `status_checks`. With `strict_required_status_checks_policy`, a head missing commits of the base is blocked as `behind` until the branch is updated, so the checks ran on what will merge. Statuses for a fork's head are set on the base repo.

**Auto-merge** (00046, `internal/server/automerge.go`). `enablePullAutoMerge` (`PUT .../pulls/{number}/auto-merge`) asks Hagane to merge a pull request once nothing blocks it, with a method and commit title and message; `disablePullAutoMerge` stops it. It needs `repo.pulls.merge`; agents can't enable it, since their merges wait for approval. `auto_merge` on the pull request shows who enabled it and, after a try that didn't merge, why (`last_error`).
- **The merge:** a worker in `hagane serve` runs `mergePull` as the enabler, through the same authorization, rules, audit record (`pull.merged`, by them) and events as their own request would. A token they enabled it with narrows the merge as it narrowed them. A session doesn't narrow.
- **When:** at once, then whenever a write may have unblocked it: a successful status on the head, a review, a resolved thread, ready for review, or a push to its branches. Otherwise it backs off from 30 seconds to 15 minutes. A try that's blocked, a draft or conflicted waits.
- **Ending:** it ends when the pull request merges or closes, when it's disabled, when the enabler can no longer merge it, or when the token it was enabled with is revoked or expires. Each end other than a merge leaves an `auto_merge_disabled` timeline entry with a reason, and `pull.automerge.disabled`.

**Merge queue** (00047, `internal/server/queue.go`). A `merge_queue` rule on a branch sends its pull requests through a queue, and `mergePull` is refused with 409 `merge_queue` (unless you bypass the ruleset). Its parameters are `merge_method` (merge, squash or rebase; default merge), `max_entries_to_build` (1-100, default 5) and `check_response_timeout_minutes` (1-360, default 60).
- **Queueing:** `enqueuePull` (`PUT .../pulls/{number}/queue`) needs `repo.pulls.merge`; an agent's waits for approval. The pull request must be open, not a draft, and blocked by nothing except being behind its base, since the queue tests it on the tip. `dequeuePull` takes it out. `listMergeQueue` (`GET .../merge-queue?branch=`) lists a branch's queue; `merge_queue_entry` on the pull request shows its place. Auto-merge on a queued branch queues the pull request as its enabler instead of merging it.
- **Batches:** a worker in `hagane serve` batches the head of each queue with gitdb's `SpeculativeMerge`: candidate *i* is the branch's tip with entries 1 to *i* merged, published at `refs/merge-queue/<branch>/<entry>`. `merge_group.checks_requested` tells CI which candidates to check. CI reports the branch's required statuses (its `required_status_checks` contexts) on each candidate.
- **Landing:** the longest prefix whose candidate passed lands with one fast-forward of the branch. Those pull requests are merged by whoever queued them, closed, and get `pull.merged` (with `merge_queue`). With no required checks, a batch lands at once.
- **Leaving the queue:** an entry whose checks fail, or are still pending at the timeout, leaves with a `removed_from_merge_queue` timeline entry and `pull.dequeued`. So does an entry that conflicts, or whose pull request is pushed to, closed or made a draft. The entries after it are batched again. The batch's refs are deleted after it ends.
- **Audit:** queueing and dequeuing are audited by their requests. Each landed pull request gets a `pull.merged` record (operation `mergeQueue`, by whoever queued it), written in the same transaction as the merge (00049).

Not yet: cross-references and closing keywords, notifications and mentions, body edit history, issue templates, dependencies, pins, org-wide labels, and search across repos.

**How authorization is enforced.** Each request runs in one transaction that sets `hagane.principal_id` and `hagane.credential_id`. One SQL function, `hagane_effective_repo_perms`, computes what a request may do on a repo: visibility, repo grants (counted only for org members, which includes team members), the repo role an org role carries, team repo roles, the agent cap (the intersection with its human) and credential narrowing. The RLS policies call it, so a list query returns exact pages; the authorize middleware calls it too, for 404 versus 403 and `insufficient_scope`. The server connects as `hagane_app`, which owns nothing, so RLS always applies to it.

## Where the design lives

- Architecture: [docs/README.md](docs/README.md) (§4.2–§4.7 for Hagane). The research and the Forgejo feature inventory are in [docs/research/](docs/research/).
- Spikes: [docs/spikes/](docs/spikes/), starting with the spec toolchain. `make help` lists the build targets.
- Docs site: `make -C docs docs` (needs mdbook).
- gitdb public API: `gitdb/docs/milestones/m5-public-api.md`.

## Still open

- **Licence:** a free choice, since nothing is copied from Forgejo. No licence file yet.
- **Token issuer:** Hagane issues the tokens that gitdb, the registry and Codeboard verify (recommended), or they all trust the IdP.
- **Name clearance:** a trademark search in software classes 9 and 42.
