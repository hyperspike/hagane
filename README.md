# Hagane

Hagane (鋼, Japanese for "steel") is the Hyperspike forge: a software delivery platform for teams whose code is written increasingly by agents. It is the system of record and the policy enforcement point for issues, pull requests, reviews, Actions, identity, permissions, the merge queue, review tiers and audit.

Status: **just started.** Nothing is built yet.

## What it is

- **New code.** Forgejo v17 and v19 are the reference for behaviour, scope and look. They are not a codebase to fork, and nothing is copied from them: no code, CSS, templates or locale files.
- **API-first.** An OpenAPI 3.0 spec generates the Go server (oapi-codegen strict, `net/http`), the Go client, the SPA's types (openapi-typescript) and the MCP tools.
  - Every operation carries `x-permission`, `x-agent` and, on writes, `x-audit`.
- **Storage on gitdb.** Hagane has no local repos and no `git` binary. Git transport, reads, diffs, blame, merges, edits and conflicts all go through gitdb's public gRPC API (`gitdb.git.v1`, gitdb milestone M5).
- **Postgres only**, with sqlc and goose. A transactional event outbox, S3 for blobs, and stateless pods.
- **UI:** a Vue 3 + Vite SPA served by Hagane on `/api/ui`. It recreates Forgejo's look and copies none of it.
- **Compatibility:**
  - the Actions runner protocol (forgejo-runner and gitea-runner);
  - GitHub Actions workflow syntax;
  - Gitea- and GitHub-shaped webhook payloads.

## Where the design lives

- Architecture: [docs/README.md](docs/README.md) (§4.2–§4.7 for Hagane). The research and the Forgejo feature inventory are in [docs/research/](docs/research/).
- Spikes: [docs/spikes/](docs/spikes/), starting with the spec toolchain.
- Docs site: `make -C docs docs` (needs mdbook).
- gitdb public API: `gitdb/docs/milestones/m5-public-api.md`.

## Still open

- **Licence:** a free choice, since nothing is copied from Forgejo. No licence file yet.
- **Token issuer:** Hagane issues the tokens that gitdb, the registry and Codeboard verify (recommended), or they all trust the IdP.
- **Name clearance:** a trademark search in software classes 9 and 42.
