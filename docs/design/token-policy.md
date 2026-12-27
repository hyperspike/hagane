# Token policy and rate limits (design, 2026-12-24)

Roadmap item 5. Two parts that ship together:
- **Token policy:** an org (and its enterprise) decides which API tokens may touch its resources: their scopes, their lifetime, and whether an owner must approve them first.
- **Rate limits:** each principal gets a budget of requests, with separate budgets for bots and agents, exemptions, and a record of who was limited.

Status: agreed 2026-12-24, with the answers under [Decided](#decided).

## What there is today

- Credentials are `token`, `session` or `svid` (00001, 00005, 00021). A token can only narrow: `permissions` (from its scopes) and `repo_ids` intersect what its principal may do (`hagane_effective_repo_perms`).
- Lifetimes are Go constants: user tokens 30 days by default and 366 at most (`user_tokens.go`), bot tokens 24 hours and 30 days, agent tokens 8 hours and 7 days (`workloads.go`). Job tokens are 24 hours, set in SQL (00056). No org can change any of them.
- Approval exists only for agents' operations (`agentPolicy`, `x-agent: approve`). Nothing approves a token.
- Nothing limits request rates. The only 429 is `too_many_challenges` (signing keys).
- The closest pattern is IP allowlists (00117): a setting on `orgs` and `enterprises`, a SQL predicate (`hagane_ip_allows`), and enforcement inside `hagane_sso_satisfied`, which every permission check calls. Job tokens are exempt there.

## 1. Token policy

### What an org sets

`PUT /orgs/{org}/token-policy` and `PUT /enterprises/{enterprise}/token-policy` (owners; `org.admin`, `enterprise.admin`):

| Field | Meaning |
|---|---|
| `max_lifetime_days` | A token used here must have been made to expire within this many days of its creation. Unset: no limit beyond Hagane's own. |
| `allowed_scopes` | The scopes a token used here may carry. A token with any other scope is refused here. Unset: any. |
| `require_approval` | A user's token works here only once an owner has approved it for this org. |
| `bots_and_agents` | Whether the lifetime and scopes also bind the org's own bots and agents (default true). |

The enterprise's policy and the org's both apply; the stricter wins, as with rulesets and allowlists.

### Where it's enforced: at use, not only at creation

A user token isn't an org's: one token can reach several orgs, and an org's policy can change after the token is made. So the check is made **each time a token touches an org's resource**, in SQL, beside the IP allowlist: `hagane_token_policy_ok(credential, org)` inside `hagane_sso_satisfied`. A refusal is a 403 with its own code, `token_policy` (what failed: lifetime, scope or approval), not the sign-on code.

At creation, Hagane also refuses what can never work. A bot's or agent's token is made in its org, so its lifetime and scopes are checked then. A user token that names orgs (below) is checked against theirs.

Exempt, as from IP allowlists:
- sessions (the IdP's session policy governs them);
- job tokens (the workflow's `permissions:` and the run's repo bound them);
- SVIDs (the trust domain's policy).

### Approval

GitHub's model for fine-grained tokens, per org:
- `createUserToken` takes an optional `orgs` list. For each org whose policy requires approval, a pending request is made (`token_approvals`: credential, org, state, who decided, when, a reason).
- Using the token in an org without an approved request is a 403 `token_policy` (`approval_required`), which names the request, or makes one if the token didn't name the org.
- Owners list, approve and deny them: `GET /orgs/{org}/token-approvals`, `POST .../{id}/approve`, `.../deny`. Each is audited (`token.approval.approved`, `.denied`). Approving or denying notifies the token's owner.
- Revoking the token, or the user leaving the org, ends its approval.
- An org can also revoke an approved token's access without revoking the token.

Agents' tokens need no approval: an agent is the org's, made by someone who may manage it.

### Migration and API

Lifetime and scopes (00145, built): three columns on `orgs` and `enterprises` (`token_max_lifetime_days`, `token_allowed_scopes`, `token_policy_workloads`), `token_scopes` (the spec's scopes, synced at startup like the built-in roles, so SQL can expand a policy's), `hagane_token_policy_unmet`, and the redefined `hagane_sso_satisfied`, `hagane_sso_unmet` and `hagane_authorize_enterprise`. Four operations: `GET` and `PUT /orgs/{org}/token-policy` and `/enterprises/{enterprise}/token-policy` (`org.tokenpolicy.read` and `.write`, owners'; the same at the enterprise; scopes `org:security` and `enterprise:sso`). Members aren't given read: someone who may only grant what they hold would then be unable to make anyone a member with a custom role that lacks it.

As built:
- A token passes a lifetime limit when it was made to expire within that many days of its creation; one that never expires never passes. It passes a scope limit when its permissions all come from the allowed scopes; a full-access token never passes.
- A refused token reaches what anyone could (a public repo), and is told why when it holds more: 403 `token_policy`, saying lifetime or scopes. The enterprise's own operations, with a token its policy refuses, are only what every member holds, as from outside its IP allowlist.
- At creation, a bot's or agent's token is checked against its org's and enterprise's policies, an enterprise bot's against the enterprise's, and a person's against their enterprise's (an org's binds it only at use, since a person's token isn't one org's). A token that couldn't meet them is a 400 `token_policy`.
- **Git tokens.** A git token from `createGitToken` reaches any repo its person can, and gitdb asks Hagane about the person, not the credential that asked for it. So a token that any org of the enterprise refuses gets no git token at all (403 `token_policy`, naming the orgs). Git over HTTPS with the API token itself as the password (00123) is checked like any other use. Sessions are exempt here too.
- Users' own repos belong to no org, and no policy reaches them.

Approvals (00146, built): `require_approval` on the policy at either layer, and `token_approvals` (one per token and org: pending, approved, denied or revoked; who decided, when, and why). Four operations: `GET /orgs/{org}/token-approvals` and `POST .../{approval_id}/approve`, `/deny` and `/revoke` (`org.tokenapprovals.read` and `.write`, owners'; scope `org:security`), each decision audited (`token.approval.approved`, `.denied`, `.revoked`).

As built:
- Only a person's API token needs approval; bots' and agents' are the org's own.
- A token refused for want of one asks for it there and then: the request is written apart from the refused request's transaction, and the 403 `token_policy` names it and says whether it's waiting, denied or revoked. A token can also name orgs at creation (`orgs`), which asks them at once.
- A person sees their tokens' requests, and how each stands, in their token list (`approvals`).
- Approving works from pending, denied or revoked; denying only from pending; revoking only from approved (409 otherwise). Revoking ends the token's access here without revoking the token, and a member leaving the org revokes their approvals there.
- **Notifying the token's owner (00246, 2026-12-27).** An owner's decision (approved, denied or revoked, including the revocation when someone leaves the org) puts an access entry of kind `token` in the token's owner's inbox, named org/the token's name and linked to their tokens, where the reason shows. One entry per approval, unread again at each decision; a decision on your own token says nothing. Like the other access entries, it isn't mailed.

## 2. Rate limits

### Budgets

A token bucket per principal, refilled continuously:

| Class | Who | Default budget |
|---|---|---|
| `user` | a person, through an API token (or git, LFS, the registry) | 5,000 an hour, bursts of 500 |
| `session` | a person in the SPA, through their browser session | 10,000 an hour, bursts of 1,000 |
| `bot` | a bot | 5,000 an hour, bursts of 500 |
| `agent` | an agent | 1,000 an hour, bursts of 100 |
| `anonymous` | no credential, by client address | 300 an hour, bursts of 60 |
| `job` | an Actions job's token | exempt by default: its run is bounded already |

An agent's requests count against the agent, not against its human: a runaway agent can't lock its person out. In the same way a person's browser has a budget of its own, so a script on their token can't make the SPA unusable.

Each request costs 1. Writes (`POST`, `PUT`, `PATCH`, `DELETE`) cost 5, as secondary limits do elsewhere, so a loop of writes is stopped long before a loop of reads.

An enterprise can change its classes' budgets (`user`, `session`, `bot`, `agent`), and exempt principals of its own (a mirror bot, an importer): `GET`/`PUT /enterprises/{enterprise}/rate-limits` (`enterprise.ratelimits.read` and `.write`, owners; scope `enterprise:limits`). They're kept on `enterprises.rate_limits` and in `rate_limit_exemptions` (00137). Every Hagane reads them all at most once a minute, so a change holds within a minute; the process that took it, at once. Callers without a credential belong to no enterprise, so their budget is always Hagane's own.

### Where

One limiter, called right after a request's principal is known, on every path that authenticates:
- the API and MCP (`bearerAuth`), and the SPA (`sessionAuth`);
- git over HTTPS, LFS and the registry (`GitProxy`, `tokenCaller`);
- Gitea's API (`gitea_compat`).

The MCP gateway calls the API as the caller, so its requests count once, as theirs.

### Shared in Valkey

Buckets live in **Valkey** (`HAGANE_VALKEY_URL`), shared by every Hagane process, so a principal's budget is the same however many replicas serve it. This is also Hagane's first cache, so its client is a package of its own (`internal/cache`) that later uses can share.

- **Standalone or cluster:** the client finds out which it's talking to. Several seed addresses can be given for a cluster.
- **TLS:** `valkeys://` turns it on; `HAGANE_VALKEY_CA_FILE` trusts a private CA, and `HAGANE_VALKEY_CERT_FILE` and `_KEY_FILE` present a client certificate. The password comes from the URL or `HAGANE_VALKEY_PASSWORD_FILE`, re-read when it changes.
- **One round trip a request:** a Lua script takes from the bucket and refills it in one step. Each bucket is one key (`hagane:rl:<class>:<id>`, no hash tag, so a cluster spreads them) that expires once it would be full again, so idle principals cost nothing.
- **Without Valkey** (unset, as in development), each process keeps its own buckets in memory.
- **When Valkey fails**, a request is counted in its process's own buckets instead, so limits still hold per process and nothing stops. `hagane_cache_errors_total` counts the failures, and an alert fires when they persist.

### What a client sees

Every API response carries GitHub's headers, which Renovate, Terraform providers and `gh`-style clients already read: `X-RateLimit-Limit` (the bucket's size), `-Remaining`, `-Used` and `-Reset` (when it's full again). There's one budget across the API and git, so no `-Resource`. A refusal is a 429 problem, `rate_limited`, with `Retry-After`. `GET /rate_limit` reports the caller's budget without spending it, as GitHub's does.

### Who was limited

- Metrics: `hagane_rate_limited_total{class}`. No principal is a label.
- An audit record, `rate_limit.exceeded`, the first time a principal is refused in an hour, with its class and how many requests the hour before that had refused (`refused_before`, within a day). The hours are counted in Valkey too, so several Hagane processes write one record. It's written apart from the 429, which isn't held up for it. An enterprise's owners see it in their audit log and streams, which is the record of who was limited.
- An alert, `HaganeRateLimiting`, when refusals stay high.

## Order of work

1. `internal/cache` (Valkey: standalone, cluster, TLS), then the limiter on it, its headers, the metrics and `GET /rate_limit`, with defaults and no settings (no migration). Built.
2. Enterprise budgets and exemptions, and the `rate_limit.exceeded` audit record (00137). Built.
3. Token policy: lifetime and scopes, enforced at use and at creation (00145). Built.
4. Approvals (00146). Built; the notification to the token's owner came later (00246).

Each lands on its own; 1 is useful alone.

## Decided

Answered 2026-12-24:
1. **Buckets are shared in Valkey**, standalone or cluster, with TLS. It's Hagane's first cache, wired in now. Without it, buckets are per process.
2. **The default budgets** are as proposed: GitHub's 5,000 an hour for people and bots, 1,000 for agents, 300 for anonymous callers, writes costing 5, and job tokens exempt.
3. **A lifetime limit is retroactive:** a longer-lived token stops working in the org as soon as the limit is set.
4. **The SPA has its own budget** (`session`), apart from the person's tokens.
