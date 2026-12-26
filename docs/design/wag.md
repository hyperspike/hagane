# Workload authorization grants: outside agents with their own identity (design, 2026-12-24)

A **workload authorization grant** (WAG) lets an agent running on another platform call Hagane as itself, with no token for anyone to store. The draft is [draft-carleton-workload-authz-grant](https://datatracker.ietf.org/doc/draft-carleton-workload-authz-grant/), co-written by Anthropic, Okta, OpenAI, Ping Identity and Defakto. Claude Managed Agents sends grants today, both hosted and self-hosted ([Anthropic: accept grants](https://platform.claude.com/docs/en/managed-agents/accept-workload-authorization-grants)). Okta is building support.

This design makes Hagane the authorization server and MCP server those agents call. It also ties them into [security signals](security-signals.md): each outside agent is a principal of its own, so its behaviour is mapped, flagged, frozen and refused like any other agent's.

Status: agreed 2026-12-24, with the answers under [Decided](#decided). All four slices built by 2026-12-26; not yet tried with a real platform ([below](#trying-it-with-claude-managed-agents)).

Built 2026-12-25: slices 1 and 2 (00187, 00188), tested against a fake issuer only. They differ from the text below in these ways:
- **Permissions** are `enterprise.agentissuers.read` and `.write`, held by the enterprise's owners. `enterprise.agents.write` didn't exist.
- **Binding** is `PUT` and `DELETE /orgs/{org}/agents/{login}/wag`, or `.../bots/{login}/wag` for a bot, not a field of `POST /orgs/{org}/agents`. Which endpoint you use is the `as`. `GET` of an agent or bot shows its `wag`. Rebinding revokes the tokens the old binding had.
- **`aud_tenant`** is required only when several enterprises trust one issuer. When it's present, it must name the issuer's enterprise by slug.
- **The jti** is kept in the `wag_jtis` table, in the same transaction that mints the token. Valkey isn't used for it.
- **The default scope** (no `scope` in the request) is the grant's own `scope` claim, then the binding's `scopes`. With neither, the token isn't narrowed beyond the agent's own permissions.
- **`/mcp` now needs a bearer token Hagane accepts.** Without one it answers 401 with `WWW-Authenticate: Bearer resource_metadata=...`. The metadata is at `/.well-known/oauth-protected-resource/mcp`, and also at the bare path. Tool failures were already tool errors.
- **Renewals overlap.** A wag token isn't revoked when the next one is minted, so for up to 15 minutes two live tokens share the run `wag:<agent_id>`. The `credentials_run` index leaves out kind `wag` to allow this. The trust boundary keys taint on the run, so both tokens share it (TestWagTrustBoundary).
- **Grants are audited** as `agent.wag.granted` until slice 3's `auth.grant` signals exist. Refused grants are logged at debug level only.
- **Task claims** with a wag token work, but the task token is capped at the wag token's expiry, at most 15 minutes. The agent then needs a new grant, and a new task token from it, which the claim API doesn't offer yet.
- ~~No SPA~~: built with slice 4, below.

Built 2026-12-26: slices 3 (00191) and 4 (00192), and the SPA, again tested against a fake issuer only. They differ from the text below in these ways:
- **`auth.grant` signals** are recorded only once the grant names an issuer some enterprise trusts (and, with several, the one `aud_tenant` picks): a signal belongs to an enterprise. Their `reason` is the check that refused it: issuer, aud_tenant, signature, typ, aud, time, unbound, pending, rejected, binding, jti, replay, resource, scope, policy or store. `verified` is false when the signature didn't verify, so the `agent_id` and `workspace` are only claimed.
- **The rules** ship in notify, as every built-in does for its first release (security-signals §9): grant-replay freezes only once an owner sets it to enforce. grant-unbound counts only verified grants. grant-refusals leaves out pending and rejected agents' retries, so a waiting agent can't throttle its approved siblings. grant-new-workspace counts by agent and by issuer, and an agent's (or issuer's) first grant is no new workspace. A fifth, **grant-pending** (low, notify), raises a finding for the org's owners when a bound workspace's agent asks to join: the "owners are notified" of §2.2.
- **Sightings:** wag credentials keep none. A 15-minute token from the platform's addresses says nothing by network; the `auth.grant` signals are the outside agent's places, and grant-new-workspace compares them.
- **Grants are still audited** as `agent.wag.granted`, alongside the signals: the audit log keeps them longer.
- **Clearing the taint** is `DELETE /orgs/{org}/agents/{login}/wag/taint` (or `.../bots/...`), audited as `agent.wag.untainted`. It forgets the run's whole state, its fan-out count too. The binding's `taint` shows what it read and when it lapses.
- **Workspace bindings** are `/orgs/{org}/agent-workspaces`, not a `wag: {issuer, workspace}` on an agent, and the requests are `/orgs/{org}/agent-requests`, not `GET /orgs/{org}/agents?state=pending`: a waiting agent is a request, not yet a principal. Approving names its login (and display name, the nickname by default) and makes the principal; an agent gets the binding's repo roles, a bot gets none (give them as to any bot). A bot workspace takes org.bots.write to bind and to approve. Rejected agents stay refused until the workspace is unbound, which forgets its requests and keeps the agents already approved. Audited as `agent.wag.workspace.bound` and `.unbound`, `agent.wag.approved` and `.rejected`.
- **Audit streams** may carry `auth.grant`, as OCSF Authentication. (Streams also kept only the first six classes asked for; they now keep api.refused, credential.use and security.finding too.)
- **The SPA:** the enterprise's Workload identity page trusts platforms' issuers; an agent's or org bot's page binds its outside agent, shows its taint and clears it; Org settings › Outside agents binds workspaces and approves or rejects their agents.

## How a grant works

1. A customer adds a `wag` credential for Hagane's MCP URL on their agent platform. The platform gives them an **issuer URL** for their organization, such as `https://identity.anthropic.com/issuers/iss_…`. The customer registers that issuer with Hagane.
2. When an agent calls Hagane's MCP server, the platform signs a **grant**. It's a JWT with `typ: oauth-wag+jwt` that expires within 45 seconds. It names the issuer, the agent (`sub`, `agent_id`), the workspace, and optionally a scope and an `aud_tenant`.
3. The platform sends the grant to Hagane's token endpoint as an RFC 7523 JWT bearer grant (`assertion`, `resource`, `scope`), with no client authentication.
4. Hagane checks the grant and returns a short-lived bearer token with no refresh token. The platform calls the MCP server with that token, and signs a new grant when the token nears expiry or gets a 401.

All sessions of one agent share its token. So a token identifies an **agent**, not a session or run.

## What there is today

- **Agents are principals** with an `on_behalf_of` human. Their permissions are the intersection of their own grants and their human's (00019). Their tokens carry a `run` (00028), and `x-agent` policy and approvals apply to them.
- **SPIFFE federation** (00021) is the closest pattern. An enterprise trusts a trust domain and its keys, fetched from its bundle endpoint and refreshed. A bot is bound to a SPIFFE ID, and a verified JWT-SVID becomes a `svid` credential until it expires.
- **The MCP gateway** (`internal/mcpgw`) serves the generated tools and forwards the caller's bearer token to the API. It has no OAuth metadata.
- **Hagane is no OAuth authorization server.** It has no token endpoint and no RFC 8414 or RFC 9728 metadata. Its issuers (gitdb, registry, Actions OIDC) sign tokens for others to verify.

## 1. Decisions

- **An outside agent is bound either as an agent or as a bot,** and the binding chooses (`as: agent | bot`, default `agent`). Either way it is a principal of its own, keyed by (issuer, `agent_id`):
  - **As an agent,** it has a **sponsor**, the person who bound it, as its `on_behalf_of`. Its permissions are its own grants intersected with the sponsor's. `x-agent` policy, approvals, never force-pushing, and findings all go through the sponsor. If the sponsor leaves or is frozen, the agent stops. This is for agents that do a person's or a team's work.
  - **As a bot,** it has no human. Its permissions are its own grants, and `x-agent` policy doesn't apply: an operation marked `approve` is refused, since there is no one to approve it. Findings go to the org's owners. This is for the agents WAG describes as acting for no one user, such as a triage agent. Binding as a bot takes an org owner, since bots belong to the org.
  - **Both kinds are held to the trust boundary** (security-signals §6) and the agent signals. The boundary keys on the credential's kind (`wag`), not the principal's, so an AI on another platform is never exempt because it was bound as a bot.
- **Trusting an issuer is an enterprise act; binding agents is an org act.** This follows SPIFFE: enterprise owners trust domains, and the org that owns a bot binds it.
- **Tokens are Hagane's ordinary opaque tokens,** of a new credential kind, `wag`. They last 15 minutes, have no refresh, and are accepted on the API and the MCP gateway. The API and the gateway are one authority, so restricting the audience to the gateway adds nothing: the gateway forwards to the same API with the same token.
- **The issuer and its keys are discovered,** never pasted, for hosted platforms. Self-hosted platforms (a self-hosted Managed Agents deployment) can paste their JWKS instead, as a SPIFFE domain can.

## 2. Trust

### 2.1 Issuers

The table `agent_issuers` (enterprise):

| Column | Meaning |
|---|---|
| `issuer` | the exact URL, such as `https://identity.anthropic.com/issuers/iss_…` |
| `platform` | `anthropic`, or `other`. With `anthropic`, the URL must start with `https://identity.anthropic.com/issuers/`, and `tenant` must equal its last segment |
| `jwks` | pasted keys (self-hosted platforms); else fetched |
| `tenant` | a required `tenant` claim, for issuers that serve several customers |
| `refreshed_at`, `refresh_error` | as on SPIFFE domains |

Operations: `GET`/`POST /enterprises/{enterprise}/agent-issuers` and `DELETE .../{id}` (`enterprise.agents.write`), audited as `enterprise.agentissuer.created` and `.deleted`. `x-agent: deny`: an agent never adds an issuer.

**Keys.** Keys are fetched only for a stored issuer:
- Hagane reads `{issuer}/.well-known/openid-configuration`, checks that its `issuer` matches exactly, and fetches `jwks_uri`.
- Both fetches go through `internal/egress`, the SSRF guard, as SPIFFE bundle fetches do.
- A key set is cached for at most 5 minutes, and fetched again when a grant names an unknown `kid`, at most once a minute per issuer.
- Only `ES256`, `ES384`, `ES512` and `RS256` keys are accepted, and a grant's `alg` must equal its key's. `none` and HMAC are never accepted.

Deleting an issuer revokes its `wag` credentials at once, as `hagane_revoke_svids` does for a trust domain.

### 2.2 Binding agents

An org binds an outside agent to one of its agent principals: `POST /orgs/{org}/agents` with `wag: {issuer, agent_id}`, or `PATCH` an existing agent.
- The binding is unique per (issuer, `agent_id`).
- **The sponsor** (agent bindings) is the caller, and must be an org member allowed to manage agents. An owner can move an agent to another sponsor, or rebind it as a bot.
- **A workspace binding** (`wag: {issuer, workspace}`) covers the agents of that workspace, each with an owner's approval:
  - The first grant from an `agent_id` not yet bound makes a **pending** principal, with the binding's kind, grants and sponsor. The grant is refused (`invalid_grant`), and the org's owners are notified.
  - An owner approves or rejects it: `GET /orgs/{org}/agents?state=pending`, `POST /orgs/{org}/agents/{agent}/approve`, `.../reject`, audited as `agent.wag.approved` and `.rejected`. `x-agent: deny`.
  - After approval, the platform's next grant succeeds. It backs off after a refusal, so the agent may take a little while to arrive.
  - A rejected `agent_id` stays rejected; its grants are refused without notifying again.
  - Every agent in a workspace still has its own identity, its own signals and its own freeze.
- **The binding's limits:** `scopes` (the most a token may carry) and `repo_ids` (the repos it may touch). They narrow further what the agent's grants allow.
- Audited as `agent.wag.bound` and `.unbound`.

Identity is (`iss`, `agent_id`). `sub` is shown but not keyed on, because the platform may change its format. `nickname` is the customer's label, shown as the agent's display name until an owner renames it, and never used to decide anything.

## 3. The token endpoint

`POST /oauth/token` serves only `urn:ietf:params:oauth:grant-type:jwt-bearer`, and only for WAG. It is a plain form endpoint outside the API surfaces: no CORS, no cookies, rate-limited per issuer (security-signals' `anonymous` class, keyed by issuer).

Checks, in this order, each with its own refusal reason:
1. `iss` is a stored issuer, and its `tenant` matches if one is set or required by the platform. Unknown: `invalid_grant`.
2. The signature verifies with the issuer's key named by `kid`, and `alg` matches the key.
3. `typ` is `oauth-wag+jwt`.
4. `aud` is exactly Hagane's issuer URL, as a string or as the only array item.
5. `nbf ≤ now ≤ exp`, with 5 seconds of skew. A grant whose `exp` is more than 60 seconds after `iat` is refused.
6. `resource` is Hagane's MCP URL, or its API URL.
7. If the instance hosts several enterprises, `aud_tenant` is required and must name the issuer's enterprise.
8. (`iss`, `agent_id`) is bound and approved. A workspace binding's new agents wait for approval (§2.2). The agent, and its sponsor if it has one, aren't frozen, deleted or deactivated. Otherwise `invalid_grant`.
9. `scope`, or the binding's default when absent, is within the binding's `scopes`, the agent's grants, and the org's token policy (`allowed_scopes`). Otherwise `invalid_scope`.
10. `jti` hasn't been seen, which is checked with `SET NX` in Valkey until `exp` plus the skew. Without Valkey, a table `wag_jtis` pruned by `exp` does the same.

**On success,** Hagane mints a credential of kind `wag`:
- 15 minutes long (`expires_in: 900`), with no refresh token;
- with the granted scopes and the binding's `repo_ids`;
- `run` set to `wag:<agent_id>`, so the audit log's `run` filter finds everything one outside agent did. Its sessions share one token, so there is no finer run to name.

**Metadata:**
- `/.well-known/oauth-authorization-server` (RFC 8414) gives `issuer`, `token_endpoint`, `grant_types_supported` with jwt-bearer, and `authorization_grant_profiles_supported` with `urn:ietf:params:oauth:grant-profile:wag`.
- The MCP gateway serves `/.well-known/oauth-protected-resource` (RFC 9728), with `resource` its URL and `authorization_servers` Hagane's issuer.
- Its 401s carry `WWW-Authenticate` with `resource_metadata`.
- Neither metadata endpoint redirects.

**At the gateway:**
- 401 for a missing or invalid token, which makes the platform sign a new grant. 403 for a missing scope.
- Once a tool has started, a failure is a tool error, never a 401 or 403, so the platform doesn't send the call again and run the tool twice. The gateway maps API answers to MCP results already; it must map a mid-call 401 or 403 the same way.
- Tokens never appear in tool results.

## 4. Behaviour and security signals

Outside agents get everything the [security signals](security-signals.md) design gives agents, plus:

- **A new signal class, `auth.grant`,** for each token request. It records the issuer, workspace, `agent_id`, scope, outcome and refusal reason (one of the ten checks). Refused grants are the signal of a misconfigured or hijacked platform account.
- **Sightings key on (issuer, workspace)** for `wag` credentials, not on the network. Every grant comes from the platform's own addresses, so a new network means nothing. A new workspace for a known agent does mean something.
- **New built-in rules:**

| Rule | Kind, group, window | Default | Response, mode |
|---|---|---|---|
| `grant-replay` | any reused `jti` | 1 | freeze the agent, enforce (a replayed grant means a stolen one) |
| `grant-unbound` | distinct unbound `agent_id`s from a trusted issuer, outside any workspace binding (those wait as pending instead) | 5 / 1 h | notify the enterprise's owners |
| `grant-refusals` | `auth.grant` refused, per issuer | 50 / 10 min | throttle the issuer, enforce |
| `grant-new-workspace` | first_seen workspace for a bound agent or issuer | | notify |

- **Freezing an outside agent** refuses its grants (`invalid_grant`) and revokes its live token. The platform backs off after a refused grant, so a frozen agent stops calling soon. The agent's security page shows the platform, the workspace and the issuer, so the sponsor knows where to look.
- **The trust boundary** (security-signals §6) keys its taint on the agent (`wag:<agent_id>`) and keeps it for 24 hours. All of an agent's sessions share one token, and a 15-minute token must not reset the taint each time it's renewed. This is stricter for outside agents than for Hagane's own runs: one tainted session taints the agent's other sessions for the day. The sponsor (or, for a bot, an org owner) can clear the taint from the agent's page, which is audited.
- **Approvals.** An outside agent's `x-agent: approve` calls go to its sponsor, as for any agent; a bot's are refused. Managed Agents has its own tool-confirmation step as well. The two don't conflict: the platform's confirmation is the customer's, Hagane's approval is the sponsor's.

## 5. What's left out

- **Claude Tag's tokens,** whose format is different and which don't pass these checks ([Claude Tag: connect an authorization server](https://claude.com/docs/claude-tag/admins/federated-access/authorization-server)). They'd be a second grant profile on the same endpoint, later.
- **Hagane as a grant issuer,** signing grants for its own agents to call other MCP servers. Hagane's agents call out through the forge operator's MCP egress, which is a separate design.
- **WAF integration** (the forge operator has a WAF deployment): taking its blocks as signals, and pushing findings back as block rules. Later.
- **Identity-provider policy over outside agents** (Okta deciding which agents get access). Okta's support is still being built, and the Anthropic docs call it beta.

## 6. Order of work

1. Issuers, key discovery, and bindings (one migration, claimed with the peers).
2. The token endpoint, `wag` credentials, the metadata, and the gateway's 401 and tool-error mapping. Tested against a fake issuer in `servertest`, then against a real Managed Agents beta organization, which needs Anthropic to grant access ([request form](https://claude.com/form/workload-authorization-grants)).
3. `auth.grant` signals and the four rules. This lands with security signals' slice 3, since the rule engine comes from there.
4. Workspace bindings and pending approval.

Slices 1 and 2 don't depend on security signals and can land first.

## Trying it with Claude Managed Agents

Everything above was tested against a fake issuer in `servertest`. To try it for real ([Anthropic's guide](https://platform.claude.com/docs/en/managed-agents/workload-authorization-grants), and [what a server must do](https://platform.claude.com/docs/en/managed-agents/accept-workload-authorization-grants)):

1. **Access.** Workload authorization grants are a Managed Agents beta, by request ([form](https://claude.com/form/workload-authorization-grants)). Mention Hagane as the server you'll test.
2. **A reachable Hagane.** `HAGANE_BASE_URL` must be a public `https` URL on the default port, since Anthropic calls `/oauth/token` and `/mcp` from its own addresses. Its metadata then says `issuer` and `aud` are that URL, and `resource` is `<base>/mcp`. Check: `curl <base>/.well-known/oauth-protected-resource/mcp` and `curl <base>/.well-known/oauth-authorization-server`.
3. **A credential.** In the Claude Console or the API, make a vault and add a `wag` credential with `mcp_server_url` `<base>/mcp` and, if you like, a `scope` such as `repo:read`. Copy the `issuer` from the response.
4. **Trust it.** As an enterprise owner: Enterprise settings › Workload identity › Trust a platform, Claude Managed Agents, the issuer. Hagane fetches its keys at once, so this also checks the egress.
5. **Bind.** Either bind one agent (its `agent_…` id, on an agent's or bot's page), or bind the session's workspace (`wrkspc_…`) under Org settings › Outside agents, then run a session and approve the request that appears.
6. **Run a session** with the vault and a message that needs one of Hagane's tools. In the session's events, an `agent.mcp_tool_result` without `is_error` means it worked. In Hagane: the agent's `auth.grant` signals on the enterprise's security page, its `agent.wag.granted` audit records, and `wag:<agent_id>` as the run.
7. **Refusals to try:** unbind and check that the next call fails with `mcp_authentication_failed_error`; freeze the agent; delete the issuer. After a refusal, Anthropic backs off before it signs again, even for new sessions; replacing the credential retries at once.

What only a real run shows: Anthropic's real `kid` rotation through discovery, its addresses through the egress guard and the rate limits, and whether a 401 in the middle of a session renews as the guide says.

## Decided

Answered 2026-12-24:
1. **Both:** a binding makes an outside agent either a sponsored agent (the default) or a bot. Both are held to the trust boundary.
2. **A workspace's new agents wait for an owner's approval** before their grants succeed.
3. **Tokens last 15 minutes.**
