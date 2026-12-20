# Hyperspike forge ecosystem: research notes (2026-12-20)

## forge-operator (`forge-operator/`)
forge-operator deploys Gitea or Forgejo (both first-class, with capability checks rather than version checks).

- **The `Forge` CR** creates: a single-replica StatefulSet, Postgres (Zalando or CNPG), optional Valkey, Ingress or Gateway API, cert-manager TLS, object storage, backups, NetworkPolicies and ServiceMonitors.
- **CRDs:** User, Org, Repo, MigrateRepo, Runner, Auth, OAuthApp, Backup, Woodpecker and WAF.
- **anvil** (formerly gitea-spoon): a sidecar that writes the forge DB directly, with a separate build for each forge.
- **In main:**
  - `spec.mcp`: stateless gitea-mcp, with tokens supplied per bot.
  - `spec.waf`: Coraza plus CRS.
  - `User.spec.bot`.
  - `Runner.spec.agent`.
- **Proposed:** an `IdentityProvider` CRD (Keycloak or authentik).
- **SPIFFE:** the spike passed. Forgejo 17 Authorized Integrations accept JWT-SVIDs.

## Software factory (`forge-operator/docs/design/software-factory*.md`)
The thesis: *the forge, not the agent product, is the policy enforcement point.* It is declarative and agent-ready by construction. It never ships an agent CLI or model server; it detects agentgateway, LiteLLM, kagent, agent-sandbox and SPIRE by their CRDs. It fails closed.

There are 11 proposals:
1. Bot users.
2. Agent runner profile (RuntimeClass, deadline, FQDN egress that fails closed, model gateway).
3. Forgejo audit through anvil.
4. MCP.
5. (superseded)
6. Workload identity.
7. Merge queue (gitea-mq).
8. `profile: Agents`.
9. AgentRun.
10. **ForgeAgent**.
11. Review tiers.

**ForgeAgent:**
- A standing agent: an agent org, a bot, a token, a runner, a label, `command`, triggers and `allowedRepos`.
- Three repos:
  - the main repo (the bot can read);
  - a fork in the agent org (the bot can write, Actions off);
  - a home repo `<agent-org>/agent` that holds the workflow and secrets.
- The flow: an issue gets a label, the operator receives the webhook, a `workflow_dispatch` runs the job, the job pushes to the fork, a PR is opened, and a human approves the CI run.
- Consent goes both ways: `Repo.spec.agents` and `allowedRepos`.

**AgentRun:**
- One task, one sandbox, one PR.
- Sandbox backends: agent-sandbox SandboxClaim or Agent Substrate (gRPC CreateActor, snapshots of idle actors, egress gateway that injects the token).

**Review tiers:**
- `.forge/review.yaml` is read from the default branch.
- Tiers are Low, Standard and High. Unmatched paths default to Standard. Built-in High paths: workflows, build files, dependency manifests, CODEOWNERS.
- Enforced through branch protection:
  - Low: a triage bot approves, then the merge queue takes it.
  - Standard: a person approves.
  - High: a named owner by rotation.

## Other repos
- **pivot:** bootstrap to GitOps. Installs Forgejo 17.0.4 through forge-operator v0.10.1, plus Argo CD, plus an `infra` repo. `--crucible` makes the hub.
- **crucible:** multi-cloud cluster lifecycle (Network, Cluster, NodePool, Identity). The hub runs pivot. A short-lived seed creates each workload cluster. Early stage.
- **hypergit:** a SaaS manager (Go OpenAPI and Vue). Org → Tenant, payments, audit. Dormant.
- **infra:** OpenTofu for AWS, Google Workspace and Authentik.
- **gitea-spoon:** superseded by anvil. It uses a `replace forgejo.org` → source-checkout pattern that a Forgejo fork can reuse.

## Gap
Nothing ties gitdb or Codeboard into this stack yet. `TODO.md` only says "Finish scalable backend for gitea/forgejo".
