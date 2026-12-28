# Summary

[Architecture](README.md)
[Gaps and roadmap](roadmap.md)

# Guides

- [Actions: OIDC federation](guides/actions-oidc.md)
- [Maintenance mode](guides/maintenance.md)
- [Upgrading](guides/upgrades.md)
- [Actions: artifacts](guides/actions-artifacts.md)
- [Actions: the cache](guides/actions-cache.md)
- [Actions: autoscaling runners](guides/runner-autoscaling.md)
- [Actions: checking a workflow](guides/actions-lint.md)
- [Git LFS storage](guides/lfs.md)
- [The OCI registry](guides/registry.md)
- [Backups and restore](guides/backup-restore.md)
- [The command line: hags](guides/hags.md)
- [Approval rules](guides/approval-rules.md)
- [The demo stack](guides/demo.md)

# Design

- [S4: Actions](design/s4-actions.md)
- [Runner autoscaling](design/runner-autoscaling.md)
- [S5: The code graph](design/s5-graph.md)
- [Search](design/search.md)
- [Activity feed](design/activity.md)
- [Collaboration](design/collaboration.md)
- [Stacked pull requests](design/stacks.md)
- [Importers](design/importers.md)
- [Confidential issues](design/confidential-issues.md)
- [Security advisories](design/security-advisories.md)
- [Tools made for Gitea](design/tool-compat.md)
- [Token policy and rate limits](design/token-policy.md)
- [Agent tasks](design/agent-tasks.md)
- [The reviewer agent](design/reviewer-agent.md)
- [Chat](design/chat.md)
- [Live documents](design/live-documents.md)
- [Caching, and state shared by replicas](design/caching.md)
- [SBOM export](design/sbom.md)
- [Security signals, findings and freezes](design/security-signals.md)
- [Workload authorization grants (WAG)](design/wag.md)
- [Check runs, annotations, test and coverage reports](design/check-runs.md)
- [Emergency override](design/emergency-override.md)
- [Admin impersonation, and abuse reports](design/impersonation-and-abuse.md)
- [Named approval rules](design/approval-rules.md)
- [Backup and restore](design/backup-restore.md)
- [Maintenance mode and upgrade pre-flight](design/maintenance-and-upgrades.md)
- [The rest of SAML, and SSH certificates](design/saml-and-ssh-certificates.md)

# Research

- [gitdb](research/gitdb.md)
- [Codeboard](research/codeboard.md)
- [Forge ecosystem](research/forge-ecosystem.md)
- [A new forge, Forgejo as template](research/forge-rewrite.md)
- [Forgejo internals (superseded)](research/forgejo.md)
- [Gitea, Forgejo, GitLab and GitHub: feature gaps](research/forge-gaps.md)
- [Software factory](research/software-factory.md)
- [UI security: CSRF and the SPA](research/ui-security.md)
- [Enterprise gap analysis](research/enterprise.md)
  - [Pull-based SIEM: Iceberg on S3](research/siem-export.md)
- [Behaviour analytics for security](research/behaviour-analytics.md)

# Forgejo feature inventory

- [Domain map](research/inventory/README.md)
  - [Pull requests](research/inventory/pull-requests.md)
  - [Actions](research/inventory/actions.md)
  - [Identity and permissions](research/inventory/identity-permissions.md)
  - [Repositories and code](research/inventory/repos-code.md)
  - [Issues](research/inventory/issues.md)
  - [Events and webhooks](research/inventory/events.md)

# Spikes

- [Spec toolchain](spikes/spec-toolchain/README.md)
- [Page-shaped gitdb RPCs](spikes/page-views/README.md)
- [Speculative merge](spikes/merge-queue/README.md)
- [The look: recon](spikes/ui-look/README.md)
