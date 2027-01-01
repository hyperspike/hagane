# Hagane documentation

Hagane is a software forge built for teams whose code is written more and more by agents:
repositories, issues, pull requests and reviews, Actions, packages and an OCI registry, a code
graph, and the identity, audit and policy controls an enterprise needs. It is API-first, with
one OpenAPI spec behind its Go handlers, its clients, its web UI's types and its MCP tools, and
it keeps its git in [gitdb](https://docs.hyperspike.io/gitdb/), a replicated git store whose
refs live in PostgreSQL.

## Start here

- [The demo stack](guides/demo.md): Hagane and everything it works with, on your machine with
  Docker Compose, signed in through Keycloak, in one `make demo`.
- [Installation](installation.md): installing Hagane on Kubernetes with Helm, and upgrading it.
- [Verifying releases](signing.md): checking the images' and the chart's signatures.
- [The command line, hags](guides/hags.md): working with Hagane from a terminal.
- [OAuth apps](guides/oauth-apps.md): signing in to Argo CD and other tools with Hagane.

## Operating

- [Dogfooding](dogfood.md): the plan for building Hagane on Hagane

- [Upgrading](guides/upgrades.md), and [maintenance mode](guides/maintenance.md)
- [Backups and restore](guides/backup-restore.md)
- [Recovering a Hagane that hosts its own source](guides/self-hosting-recovery.md)
- [Installing without internet access](guides/air-gapped.md)
- [Support bundles](guides/support-bundle.md)
- [The licence](guides/licence.md)

## Actions

- [OIDC federation](guides/actions-oidc.md)
- [Artifacts](guides/actions-artifacts.md) and [the cache](guides/actions-cache.md)
- [Autoscaling runners](guides/runner-autoscaling.md)
- [Runners for Hagane's own CI](guides/ci-runners.md): Docker-capable, standard class
- [Checking a workflow](guides/actions-lint.md) and [workflow lockfiles](guides/actions-lockfiles.md)
- [Deployments](guides/deployments.md)

## Repositories and packages

- [Git LFS storage](guides/lfs.md)
- [The OCI registry](guides/registry.md)
- [Approval rules](guides/approval-rules.md)
- [Protecting a repository](guides/protecting-a-repo.md): hyperspike/hagane's rulesets, roles and
  sessions, with [a script](scripts/dogfood-settings.sh)
- [Pushing a mirror to GitHub](guides/push-mirror.md)
- [The org export format](reference/export-format.md)

## Design

How Hagane is built, and why, is in the repository rather than here: the
[architecture](https://github.com/hyperspike/hagane/blob/main/docs/design/architecture.md),
the [design documents](https://github.com/hyperspike/hagane/tree/main/docs/design), the
[roadmap](https://github.com/hyperspike/hagane/blob/main/docs/roadmap.md) and the
[research](https://github.com/hyperspike/hagane/tree/main/docs/research).
