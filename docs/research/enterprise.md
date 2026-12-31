# Enterprise requirements: gap analysis (2026-12-20)

**Method:** web research across GitHub Enterprise Cloud and Server, GitLab Ultimate and Dedicated, Bitbucket Data Center, Azure DevOps and EU regulation. **Baseline already planned** (architecture §4.9):
- audit log with SIEM streaming;
- SCIM and OIDC, SSO enforcement;
- token governance and IP allowlists;
- protections, CODEOWNERS, signed commits;
- emergency override;
- secret scanning;
- per-org keys and crypto-shred, a residency field;
- bots and agents as principals with on-behalf-of attribution, per-run tokens;
- RLS tenancy.

Regulatory dates come from secondary sources; verify them against EUR-Lex.

## Tier 1: design up front (it changes the data model, spec or tenancy now)

| # | Feature | What leaders do | Why buyers care | Implication for us |
|---|---|---|---|---|
| 1 | **Enterprise account above orgs, with policy inheritance** | GHE enterprise accounts hold many orgs. Policies are enforced or delegated, and roles and rulesets are enterprise-wide ([GH](https://github.blog/changelog/2025-08-21-enterprises-can-create-organization-roles-for-use-across-their-enterprise-and-custom-role-limits-have-been-increased)) | Large customers run 10–500 orgs and want one control point | A `enterprise > org > repo` tree. **Every policy has an enforced, default or delegated state.** **The RLS tenant key is the enterprise.** |
| 2 | **Managed identities (EMU-style)** | IdP-owned accounts that can't create public content or collaborate outside the enterprise ([GH](https://docs.github.com/en/enterprise-cloud@latest/admin/identity-and-access-management/understanding-iam-for-enterprises/abilities-and-restrictions-of-managed-user-accounts)) | Insider risk and leak prevention | A `managed_by` enterprise on users and usernames scoped per enterprise. **Decide: can one user belong to several enterprises?** |
| 3 | **Custom roles and a permission catalogue** | GH custom repo, org and enterprise roles. GitLab custom member roles and admin roles ([GH](https://docs.github.com/en/enterprise-cloud@latest/organizations/managing-peoples-access-to-your-organization-with-roles/permissions-of-custom-organization-roles), [GL](https://docs.gitlab.com/user/custom_roles/)) | Least privilege, separation of duties, delegated admin | **Fine-grained permissions in the spec** (`x-permission` names a permission, not just a unit and level). **Roles are data.** Built-in roles are presets. Admin roles are custom too, which also gives scoped emergency override. |
| 4 | **Layered rulesets** (replacing branch protection) | GH rulesets at enterprise, org and repo level: stackable, with bypass actors, evaluate (dry-run) mode, and push rulesets ([GH](https://docs.github.com/en/enterprise-cloud@latest/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/about-rulesets)) | Central policy that doesn't trust repo admins | **One rules engine**, where the most restrictive layer wins. It covers branch and tag rules, push rules (paths, size, secrets), required checks and workflows, review tiers, merge queue and agent operation rules. **Don't ship Forgejo-style protected branches.** |
| 5 | **Custom properties and compliance frameworks** | GitLab compliance frameworks. GH custom properties drive ruleset targeting ([GL](https://docs.gitlab.com/ee/user/compliance/compliance_frameworks.html)) | "Every PCI repo gets X" | Typed repo properties, set by policy, that rulesets and policies select on. |
| 6 | **Required workflows / pipeline execution policies** | GitLab scan-execution, MR-approval and pipeline-execution policies (compliance pipelines deprecated in 17.3). GH ruleset-required workflows ([GL](https://docs.gitlab.com/user/application_security/policies)) | Security jobs that repo owners can't remove | Actions must support **centrally injected jobs** that the repo can't edit. This fits the trusted-workflow policy. |
| 7 | **Retention, legal hold, soft delete** | GHES legal hold; 90-day soft delete ([GH](https://docs.github.com/en/enterprise-server@3.19/admin/managing-accounts-and-repositories/managing-users-in-your-enterprise/placing-a-legal-hold-on-a-user-or-organization)) | eDiscovery, litigation, SEC/FINRA | **Every entity has tombstones and a `hold` that blocks purge.** One hierarchical retention policy. **Legal hold overrides crypto-shred**, which is refused while a hold is active. |
| 8 | **Read and clone auditing** | GH streams clone, fetch and push events (7-day retention, too much volume for the UI) ([GH](https://docs.github.com/en/enterprise-cloud@latest/admin/monitoring-activity-in-your-enterprise/reviewing-audit-logs-for-your-enterprise/streaming-the-audit-log-for-your-enterprise)) | Exfiltration investigations | A **separate high-volume audit class** (git reads and API reads) with its own retention and storage tier. It is batch-anchored into the hash chain, not chained row by row. The gitdb router emits it. |
| 9 | **Residency cells and dedicated single-tenant** | GHE.com per-region tenants with per-tenant subdomains and OIDC issuers ([GH](https://docs.github.com/en/enterprise-cloud@latest/admin/data-residency/feature-overview-for-github-enterprise-cloud-with-data-residency)). GitLab Dedicated | Sovereignty, GDPR, regulators | A **cell architecture**: each tenant is pinned to a region, with **per-tenant hostnames and OIDC issuers** and no cross-cell joins. The same code runs as multi-tenant SaaS, Dedicated or self-hosted. |
| 10 | **Policy evaluation on every request** (IdP conditional access) | GH EMU+OIDC applies Entra conditional-access IP rules to UI **and tokens**. Azure DevOps uses continuous access evaluation on PAT calls ([GH](https://docs.github.com/en/enterprise-cloud@latest/admin/managing-iam/configuring-authentication-for-enterprise-managed-users/about-support-for-your-idps-conditional-access-policy), [ADO](https://learn.microsoft.com/en-us/azure/devops/organizations/accounts/change-application-access-policies)) | Zero trust. Stolen PATs are the top breach vector | Request-time policy: IP, session, IdP signals. Revoking a session kills its tokens. SCIM deprovisioning cascades instantly. **Tokens are bound to a user session or policy, not standalone.** |
| 11 | **AI and agent governance** | GH Enterprise AI Controls (GA Feb 2026): availability per agent type, MCP allowlists, session views, audit. Sep 2026: block, require-approval or allow per agent operation. Content exclusion at repo, org and enterprise level ([GH](https://github.blog/changelog/2026-02-26-enterprise-ai-controls-agent-control-plane-now-generally-available/), [ops](https://github.blog/changelog/2026-09-09-enterprise-managed-permissions-for-github-copilot-agent-operations), [exclusion](https://docs.github.com/en/copilot/concepts/security-governance-and-network-settings/content-exclusion)) | CISOs block AI without it | **Agent policy is part of the hierarchy.** Every agent-callable operation has an **approval mode** (`x-agent: allow / approve / deny` default). **Content exclusion** is enforced server-side for agent principals, including Codeboard and MCP. Model and provider allowlists. Agent sessions are an audit entity. |
| 12 | **Key hierarchy: BYOK, HSM, KMS** | Customer-managed keys in GitLab Dedicated and GH residency. FIPS-validated encryption for government ([GL](https://docs.gitlab.com/ee/subscriptions/gitlab_dedicated_for_government/)) | Banks and government | **Envelope encryption:** a KEK in the customer's KMS (AWS, Azure, GCP) or a PKCS#11 HSM, with DEKs per org and per repo. Revoking the KEK locks the tenant cleanly. This covers gitdb, Hagane's DB fields, S3 and the registry. |
| 13 | **FIPS 140-3** | GitLab FIPS builds. Dedicated for Gov is FedRAMP Moderate ([FedRAMP](https://www.fedramp.gov/marketplace/products/FR2411959145/)) | US federal and many banks | Go's native FIPS 140-3 module (Go 1.24+) in every Go service. Configurable algorithm allowlists (SSH key types, signature algorithms, TLS). Check the git binary's crypto on gitdb nodes. |
| 14 | **Licensing, seats, usage metering** | Universal. Bots and agents usually don't take seats but are metered | Procurement, true-ups, chargeback | Define the **billable principal** (humans yes; bots and agents metered, not seated). **Usage events from day one:** CI minutes, storage, agent runs, LLM tokens through the gateway, registry egress. Offline licence files for self-hosted. |
| 15 | **Consistent backup and DR** | GHES backup service ("a replica is not a backup"), GitLab Geo, Bitbucket smart mirrors ([GH](https://docs.github.com/en/enterprise-server/admin/backing-up-and-restoring-your-instance/about-the-backup-service-for-github-enterprise-server)) | Contractual RPO/RTO; DORA requires tested recovery | **Point-in-time restore that is consistent across Hagane's Postgres, gitdb (Postgres plus nodes), Codeboard and S3.** gitdb already has backup and restore; design the cross-service consistency point now. Publish RPO/RTO per tier. |
| 16 | **"Internal" visibility** | GH public, internal (enterprise-wide) and private. Enterprises can disable public repos and forking | Innersource without public exposure | **Conflicts with our decision of no `internal`** (architecture §4.4). See note below. |

**Decided (2026-12-20):** the Tier 1 list is accepted. The enterprise is the tenant, `internal` visibility is in, and legal hold beats crypto-shred.

**Note on #16.** The earlier concern was that `internal` would blur RLS. If the **enterprise is the RLS tenant key** (#1), then `internal` becomes a clean predicate: "readable by any member of this tenant", which needs no cross-tenant reads. The RLS problem arises only if the tenant is the org. **Worth revisiting once #1 is decided.**

## Tier 2: v1 (needed at launch; builds on Tier 1)

| Feature | Leaders | Notes |
|---|---|---|
| Repo creation, visibility, fork and outside-collaborator policies | GH enterprise policies; EMU blocks outside collaboration | Policies in the #1 hierarchy |
| Admin impersonation | Reason, user notified, time-boxed, audited as actor ≠ subject | Reuses the on-behalf-of and emergency-override models |
| Per-principal rate limits with exemptions | Bitbucket DC token buckets and a rate-limited-users log ([Atlassian](https://confluence.atlassian.com/bitbucketserver101/improving-instance-stability-with-rate-limiting-1721011866.html)) | Separate budgets for agents |
| Audit streaming per instance and per group | GitLab streams at instance and group level ([GL](https://docs.gitlab.com/administration/audit_event_streaming)) | Streams per enterprise, per org and per instance ; **plus pull: Iceberg tables on S3** with KMS and OIDC federation ([siem-export.md](siem-export.md)) |
| SARIF ingest, dependency graph, SBOM export, vulnerability alerts | GH code scanning, Dependabot, SBOM. GitLab security dashboards | Ingest and export in v1; native scanners later. Codeboard's dependency graphs help here. |
| Protected environments and deployment approvals | GitLab protected environments; GH environment rules | SOX change management. Part of the rules engine. |
| Importers (GitHub, GitLab, Bitbucket) and full export | GH Enterprise Importer | Sales enabler; DORA requires an exit strategy. Moves from S5 to v1. |
| Support bundles with redaction | GHES, GitLab | Self-hosted |
| Air-gapped install | GHES, GitLab | No phone-home. Offline licence and advisory database. Mirrored images (the registry helps). |
| WCAG 2.2 AA and a VPAT | RFP gate | **Build it into the Vue rewrite from day one** |
| Session policy (idle, max lifetime, revoke all) | All vendors | |
| SOC 2 Type II, ISO 27001/27017/27018 | All vendors | Probo / SOC 2 work is already under way |

## Tier 3: later

| Feature | Notes |
|---|---|
| Private connectivity (PrivateLink, private runner networking) | SaaS. Publish egress IPs in v1. |
| FedRAMP Moderate, HIPAA BAA, CMMC | Needs #9, #12 and #13 first |
| Enterprise code search | The index must enforce RLS and visibility (Codeboard first) |
| DORA metrics and insights | **Collect deployment and incident events in v1** so history exists |
| Geo read replicas and smart mirrors | Follows from the gitdb design |
| Artifact attestations (SLSA) and keyless agent signing (Sigstore) | With the OCI registry |

## EU regulatory implications
- **Cyber Resilience Act applies to us.**
  - The self-hosted product is a product with digital elements.
  - Vulnerability and incident reporting reportedly applies from **11 Sep 2026**, and full obligations (SBOM, security updates for the support period) from **Dec 2027**.
  - We need a **PSIRT process**, a published support period and an SBOM for our own releases.
- **DORA** (EU financial customers):
  - They must register us as an ICT third party, with a tested exit strategy and audit and subcontractor rights.
  - So export, DR evidence and a subprocessor list are sales requirements.
- **NIS2:** customers have 24h and 72h reporting duties. We need an incident-notification SLA and audit evidence to support it.
- **EU AI Act:**
  - Transparency: label agent-authored commits, PRs and comments as AI-generated. We already have attribution; it needs exposing in the UI and API.
  - Keep agent session logs.
  - Let tenants disable AI per region or tenant.

## Top five to design in now
1. **The enterprise is the tenant**, and every policy carries enforced, default or delegated inheritance.
2. **A permission catalogue plus custom roles**, declared in the OpenAPI spec.
3. **One layered rules engine** across enterprise, org and repo: rulesets, push rules, required workflows, review tiers and agent operation policies.
4. **Soft delete, retention and legal hold everywhere**, with legal hold overriding crypto-shred.
5. **Region-pinned cells** with per-tenant hostnames and OIDC issuers, plus a **KMS-backed key hierarchy** and FIPS 140-3 builds.
