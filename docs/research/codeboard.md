# Codeboard: research notes (2026-12-20)

Source: `/Users/dan/code/hyperspike/codeboard` (moved from `voucher/codeboard`). Its graph engine is moving into Hagane (architecture §8, 2026-12-22). Go module `vouchersecurity.com/codeboard`. Apache-2.0. Copyright Voucher Security; it is a fork of Team Memory. Dan wholly owns Voucher Security, so ownership is not a constraint.

## Components
It is one binary with these roles:
- `serve`: MCP at `/mcp`, Connect/gRPC at `/rpc`, the OAuth AS at `/oauth`, and the Vue portal at `/portal`.
- `worker`: embeddings (Ollama or ONNX).
- `graph worker`: pgGraph builds, Leiden communities, layout, similarity and co-change.
- `mirror worker`: one-way export of memories to git.
- `reference worker`: public dependency graphs.

Storage is Postgres 18 with pgvector and pgGraph, a custom image built with pgrx. pgGraph needs superuser, uses up to 2 GB per backend, takes locks during builds, and leaks keys across tenants through `_sync_log`, which is why keys are opaque UUIDs. Helm templates exist for each role.

There are about 36 MCP tools (`memory_*`, `graph_*`, `signal_*`, `agent_list`, `doc_section`, `source_*`). The RPC services are Graph (Ingest, StageIngest, PutBlobs, MissingBlobs), Signal (Subscribe) and Agent (Register, Heartbeat).

## Graph ingestion
It happens **client-side only.** The client reads the commit tree with go-git, diffs per-file extraction hashes, and sends `Ingest{scope, repo, ref, commit, base_commit, files}` (up to 64 MiB, 2/s). There is one graph per (repo, branch) at the branch head, with no history.

There is no server-side ingestion: no webhooks, and `code_repos` stores only a name. Extractors are pure Go (WASM tree-sitter under wazero) over an `fs.FS`, and exec is banned by a test. That makes a server-side ingester feasible.

What a server-side ingester needs:
- Lift `client.Repo` and `Syncer` into a reusable package.
- Add an ingest worker fed by events.
- Add forge and gitdb ids to `code_repos`.
- Add a service principal.
- Rethink ancestry-based conflict resolution.
- Decide on per-commit history.
- Plan capacity for extraction.

## Identity and tenancy
- **Scopes:** an org → team → project tree, closure table, max depth 5.
- **Roles:** reader, writer and maintainer in `scope_members`, precomputed into `scope_access`.
- **RLS:** forced on every tenant table, keyed by `app.principal_id`. There is a separate DB role per worker, and serve refuses BYPASSRLS.
- **OAuth:** its own OAuth 2.1 AS (zitadel/oidc, CIMD, DCR) in front of an upstream OIDC provider. IdP groups only gate sign-in; group → role mapping is planned. **One org per deployment.**
- **Forge mapping:** org → org scope, team → team scope, repo → project scope. It needs a sync job writing `scope_members` with `source='forge'`.

## SDLC features
- **PR tools:** `pr_list`, `pr_impact` and `pr_triage` are client-only and GitHub-only. Server-side `graph_impact` is forge-agnostic and returns dependents, tests to run and communities touched.
- **Agents:** agent credentials for CI pipelines. The model is principal → agent → session. Signals (direct or broadcast) are delivered through Claude Code hooks.
- **Not built:** agent status and todos (designed only).

## Refactors to make it a platform component
1. A server-side ingest worker.
2. A forge adapter for Forgejo.
3. Repo ids linked to forge and gitdb, plus scope sync.
4. Multi-org support.
5. A shared IdP upstream.
6. A UI split or embed.
7. Dropping or limiting `code_blobs` in favour of gitdb reads.

The UI is weak. Its portal is to be retired and its features rebuilt inside the forge (see the architecture §4.5).
