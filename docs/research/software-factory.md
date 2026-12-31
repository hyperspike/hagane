# forge-operator software factory designs: research notes (2026-12-20)

Source: `forge-operator/docs/design/software-factory*.md` (main). Supporting material: `docs/reports/Code factories for forge operator.md` and `docs/research_notes/`.

## Thesis
- The forge, not the agent product, is where policy is enforced.
- forge-operator owns identities, the sandbox, the audit trail, and forge settings for agent scale.
- It never ships an agent CLI or a model server.
- Cross-cutting rules:
  - Controllers check capabilities, not versions.
  - Fail closed.
  - Reference other tools, don't bundle them (agentgateway, LiteLLM, kagent, agent-sandbox, SPIRE).
  - No proprietary binaries.
  - Small specs, with no embedded PodTemplateSpec.

## Proposals and status
| # | Proposal | Phase | Status |
|---|---|---|---|
| 1 | Bot users: `bot`, `tokens[].repositories`, `rotateAfterHours`, `gracePeriodMinutes` | 1 | Ready for review |
| 2 | Agent runners: `Runner.spec.agent` (RuntimeClass, deadline, egress to the forge, the model gateway, FQDNs and CIDRs, plus `MODEL_GATEWAY_URL`) | 1 | Ready for review |
| 3 | Forgejo audit through anvil | 2 | Draft |
| 4 | `Forge.spec.mcp`: gitea-mcp in stateless HTTP mode, with per-request bot tokens | 2 | Building (#899) |
| 5 | Seeded agent workflows | 2 | Replaced by 10 |
| 6 | Workload identity: Forgejo Authorized Integrations accepting SA tokens or JWT-SVIDs | 3 | SPIRE pass done; SA pass needs a cluster |
| 7 | Merge queue: gitea-mq first, then a `MergeQueue` controller | 3 | Outline |
| 8 | `Forge.spec.profile: Agents` | 3 | Outline |
| 9 | `AgentRun` on agent-sandbox or Agent Substrate | 4 | Deferred |
| 10 | `ForgeAgent` | 2 | Outline (the centrepiece) |
| 11 | Review by blast radius | 3 | Outline |

## Facts that matter for a forked forge
- **Sandbox escapes** (#857, `hack/spikes/sandbox-escape.sh`), reproduced on Gitea 1.27.3 and Forgejo 17.0.2:
  - A `push` runs workflows from the pushed branch (`services/actions/notifier_helper.go`).
  - `runs-on` picks any runner serving the repo, its owner or the instance.
  - In-repo runs get every repo and owner secret.
  - The Forgejo job token can always write (`GetActionRepoPermission`), and `permissions:` only warns.
  - Non-fork PRs are implicitly trusted (`userIsImplicitlyTrustedWithPullRequest`).
  - The fix today is option A: a restricted bot, a fork for branches, and a home repo for jobs.
- **Gaps in the Forgejo 17 API** (MCP spike):
  - no review reply or resolve;
  - no projects API;
  - no workflow list or jobs;
  - no enable or disable for workflows;
  - no run approval;
  - no package version listing.
- **Repo-limited tokens:**
  - They take only repository and issue scopes.
  - They still allow API writes such as opening issues on unlisted public repos (#870).
  - `prohibit_login` also blocks API tokens, so a bot can't be a login-disabled user.
- **Authorized Integrations** (Forgejo v16+):
  - CLI only, no REST API.
  - The audience is Forgejo's own `u:<uid>:<uuid>`, not the forge's URL.
  - An `ALLOWED_DOMAINS` setting is needed for issuers on private addresses.
  - The JWKS is cached for 10 minutes, with no refetch on an unknown `kid`.
  - Errors are unhelpful.
- **Review tiers** rest on branch protection:
  - an approvals allowlist;
  - `dismissStaleApprovals`;
  - `blockOnOfficialReviewRequests`.
  - CODEOWNERS auto-requests must stay off.
- **Review tiers' open questions:**
  - run approvals (approving each CI run is "probably most of the queue");
  - contracts that aren't paths (`apidiff`);
  - large PRs.
- **Merge queue:** the Gitea and Forgejo APIs can't resolve conflicts, so a conflicted PR is dropped from the queue with a comment.
- **ForgeAgent's open questions:**
  - image per agent;
  - finding rogue runners;
  - missed webhooks (polling);
  - where the prompt lives;
  - microVMs outside the cluster (#850);
  - budgets.

The native rewrite of each item is in [the architecture](../design/architecture.md) §5.
