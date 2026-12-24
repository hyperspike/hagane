# Token policy and rate limits (design, 2026-12-24)

Roadmap item 5. Two parts that ship together:
- **Token policy:** an org (and its enterprise) decides which API tokens may touch its resources: their scopes, their lifetime, and whether an owner must approve them first.
- **Rate limits:** each principal gets a budget of requests, with separate budgets for bots and agents, exemptions, and a record of who was limited.

Status: proposed. The questions at the end are open.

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

One migration: the four columns on `orgs` and `enterprises` (as 00117 did), `token_approvals`, `hagane_token_policy_ok`, and the redefined `hagane_sso_satisfied`. New operations: get and set the policy at both layers, and list, approve and deny approvals. About 8.

## 2. Rate limits

### Budgets

A token bucket per principal, refilled continuously:

| Class | Who | Default budget |
|---|---|---|
| `user` | a person, through any credential | 5,000 an hour, bursts of 500 |
| `bot` | a bot | 5,000 an hour, bursts of 500 |
| `agent` | an agent | 1,000 an hour, bursts of 100 |
| `anonymous` | no credential, by client address | 300 an hour, bursts of 60 |
| `job` | an Actions job's token | exempt by default: its run is bounded already |

An agent's requests count against the agent, not against its human: a runaway agent can't lock its person out.

Each request costs 1. Writes (`POST`, `PUT`, `PATCH`, `DELETE`) cost 5, as secondary limits do elsewhere, so a loop of writes is stopped long before a loop of reads.

An enterprise can change its classes' budgets, and exempt principals (a mirror bot, an importer): `GET`/`PUT /enterprises/{enterprise}/rate-limits`. Changes apply within a minute.

### Where

One limiter, called right after a request's principal is known, on every path that authenticates:
- the API and MCP (`bearerAuth`), and the SPA (`sessionAuth`);
- git over HTTPS, LFS and the registry (`GitProxy`, `tokenCaller`);
- Gitea's API (`gitea_compat`).

The MCP gateway calls the API as the caller, so its requests count once, as theirs.

### In memory, per process

Buckets live in each Hagane process, not in Postgres: a database write per request would cost more than the limit saves, and there's no other shared store. With several replicas behind a balancer, a principal gets up to its budget on each. `HAGANE_RATE_LIMIT_REPLICAS` divides the budgets by the replica count, for an even split. A shared store can come later if a customer needs exact limits.

### What a client sees

Every API response carries GitHub's headers, which Renovate, Terraform providers and `gh`-style clients already read: `X-RateLimit-Limit`, `-Remaining`, `-Used`, `-Reset` and `-Resource` (`core`, `git`). A refusal is a 429 problem, `rate_limited`, with `Retry-After`. `GET /rate_limit` reports the caller's budget without spending it, as GitHub's does.

### Who was limited

- Metrics: `hagane_rate_limited_total{class, resource}`, and `hagane_rate_limit_buckets` (how many principals have a bucket). No principal is a label.
- An audit record, `rate_limit.exceeded`, the first time a principal is refused in an hour, with how many requests were refused since. An enterprise's owners see it in their audit log and streams, which is the record of who was limited.
- An alert, `HaganeRateLimiting`, when refusals stay high.

## Order of work

1. The limiter, its headers, the metrics and `GET /rate_limit`, with defaults and no settings (no migration).
2. Enterprise budgets and exemptions (migration).
3. Token policy: lifetime and scopes, enforced at use and at creation (migration).
4. Approvals and their notifications.

Each lands on its own; 1 is useful alone.

## Open questions

1. **Per-process buckets.** Good enough for v1, with `HAGANE_RATE_LIMIT_REPLICAS`? The other way is one bucket per principal in Postgres, at a write per request.
2. **The default budgets.** GitHub's 5,000 an hour for people and bots, and a fifth of that for agents?
3. **Retroactive lifetime.** When an org sets a 30-day limit, should a 90-day token made last week stop working there at once (proposed), or only tokens made after the change?
4. **The SPA.** Should a person's browser session spend from the same budget as their tokens (proposed), or have its own?
