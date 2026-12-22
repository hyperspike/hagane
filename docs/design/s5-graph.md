# S5: the code graph in Hagane

*Design, 2026-12-22. Built so far: the import (Codeboard's history merged in, its packages under `internal/codeboard`).*

Codeboard's graph engine moved into Hagane (architecture §8, 2026-12-22). This page settles how its tenancy is replaced: who may read a graph, who may write one, and what of Codeboard goes. The graph's behaviour (extractors, analytics, queries) is unchanged and is recorded in Codeboard's own design records, now [`docs/codeboard/decisions`](../codeboard/decisions/).

## 1. Decisions up front

### 1.1 What stays and what goes

Decided 2026-12-22.

- **Stays:**
  - the code graph: extractors, the graph store, the graph worker's analytics, queries and exports;
  - the reference tier (dependency graphs), advisories and findings;
  - code embeddings;
  - the client's local side: the shim, the per-user daemon, the local index, the local MCP server, and the hooks that steer agents to the graph.
- **Goes:**
  - memories, memory search, document-record imports and memory embeddings;
  - Codeboard's agents, sessions, presence, signals and todos. Hagane's agent principals, and S5's agent tasks, replace them. The daemon loses its inbox;
  - scopes, scope members, principals, personal access tokens, IdP group mappings and the OAuth server;
  - the portal (its Vue UI did not come over);
  - client uploads of graphs and of source text, and `code_blobs`. Source is read from gitdb.
- The dropped code stays in Codeboard's history (`git log 9dc2a51^2`).

### 1.2 Graphs are built by the server only

A graph that review tiers read (architecture §5, row 11) can't come from a client. Anyone who can push could upload a graph that doesn't match the code.

- **Hagane builds the graph of every pushed ref** from gitdb. The extractors already read an `fs.FS`, and gitdb's tree reads give one.
- **The client stops uploading.** It keeps its local index for work that isn't pushed, and asks the server about what is.
- **Until the builder lands, server graphs are empty.** That's accepted: the builder is G5.

### 1.3 Hagane decides; the graph database enforces

Hagane is the single authorization model (architecture §4.4). There is no copy of its grants in the graph database, and nothing syncs.

- **Each graph transaction carries its grants.** Hagane authorizes the request as for any other API call, then opens the graph transaction with the repo ids the caller may read (`app.read_repos`) and, for the builder only, write (`app.write_repos`).
- **Row-level security stays forced on every graph table,** keyed by repo id against those settings. It checks the same thing Hagane did, so a query bug in the graph code can't reach another repo's rows. Codeboard's `app.principal_id` was a setting the app chose too, so this is the same threat model: a guard against bugs, not against a compromised process.
- **Hagane's repo id is the graph's tenant key.** `code_repos.id` is the Hagane repo id, and every table's `scope_id` becomes a `repo_id`. The enterprise and org ids are kept beside it for retention, quotas and the enterprise's private-module rules.
- **The web-facing role can't write graphs.** Writes need `app.write_repos`, which only the builder's role is granted. API calls read.
- **The reference tier** (public dependency graphs) is readable by everyone. It is no longer a special root scope: its rows are marked, as its partitions already are.

### 1.4 Forward migrations, not a new baseline

The graph schema has 62 migrations: pgGraph's registration, partitions, projections, and 102 `SECURITY DEFINER` reader functions that repeat the access check. Writing a fresh baseline by hand risks losing pgGraph state that a schema dump does not carry.

- **The change is new forward migrations** on the same chain. They drop the dropped features' tables, re-key the rest to repo ids, and re-create the policies and reader functions against the new settings.
- **The access check gets one definition.** `cb_can_read(repo_id)` and `cb_can_write(repo_id)` replace the `scope_access` subqueries, so a later change touches two functions.
- **No data is migrated.** Graphs are rebuilt from git, so the new migrations may truncate what they re-key. Codeboard's own deployments are not upgraded in place.
- A squashed baseline can come later, from the migrated schema, once it's stable.

### 1.5 One database cluster, two databases

As decided in §8: the graph keeps its own database, because pgGraph is an untrusted extension, takes locks during builds and can use 2 GB per backend. A small deployment puts both databases on one PostgreSQL cluster (`deploy/graph-postgres` builds it, with pgvector and pgGraph). pgGraph needs a superuser only to install. Every role that runs queries is `NOSUPERUSER NOBYPASSRLS`.

## 2. The seam

Codeboard's graph code took a `memory.Principal` and resolved a scope path. It now takes an `access.Caller`, which until G3 is Codeboard's principal under a new name. After G3 it is:

```go
type Caller struct {
	Principal  uuid.UUID   // Hagane's principal (audit and attribution only)
	ReadRepos  []uuid.UUID // repos the caller may read in this call
	WriteRepos []uuid.UUID // the builder only
}
```

- A graph is named by repo id and ref, not by scope path and repo name. Hagane resolves `owner/repo` itself.
- The domain errors (`ErrNotFound`, `ErrForbidden`, validation) and the client attribution move from `memory` to `access`. The scope calls that remain (`ResolveScopeTx`, `RequireRoleTx`, `AuditTx`) go in G3, after which `codegraph`, `findings` and `reference` no longer import `memory`.
- A repo the caller can't read is `ErrNotFound`, never `ErrForbidden`, as in Hagane's API (404, not 403).

## 3. API and MCP

- **Graph operations join Hagane's OpenAPI spec**, under `/repos/{owner}/{repo}/graph/...`, with `x-permission` (`contents:read` for reads), `x-agent` and `x-audit` like every other operation. MCP tools are generated from them (architecture §4.3), replacing Codeboard's hand-written MCP server.
- **The client and the daemon use a Hagane token** (`HAGANE_TOKEN`, a fine-grained personal access token or an agent's credential) and Hagane's URL. The daemon's local MCP server forwards to Hagane's MCP gateway.
- Codeboard's Connect services (Ingest, StageIngest, PutBlobs, MissingBlobs, Signal, Agent) go. The builder writes in-process.

## 4. Milestones

| # | What | Done when |
|---|---|---|
| G1 | **The seam.** `access.Caller`, its attribution and the domain errors move out of `memory`; the graph packages use them. Behaviour unchanged. | Only the scope calls G3 replaces tie the graph to `memory`; every test passes as before. |
| G2 | **Codeboard's server goes.** Its HTTP server, the portal, the OAuth server and personal access tokens, the MCP server, the server side of the Connect protocol, search, agents, signals, todos and the source store, with their tests and commands. The graph's tests that call the graph service directly stay. | `go list` shows none of them; the graph suite passes. |
| G3 | **The schema.** Forward migrations: repo-keyed tables, `cb_can_read`/`cb_can_write`, the reader functions re-created; memories, scopes, principals and the dropped features' tables go, and `memory` with them. The test harness grants repos instead of scopes. | The graph security suite passes against repo grants, including reads across repos refused. |
| G4 | **Hagane serves the graph.** The graph database pool in `hagane serve`, the spec operations and generated MCP tools (porting the wording and formatting of Codeboard's graph tools, in its history). **The client is redone on Hagane:** Hagane tokens, no uploads, no agent identity or signal inbox, and its local index for unpushed work. Until then the client's server features have no server. | An agent asks Hagane's MCP for a repo's dependents with its own token, and is refused another org's repo. |
| G5 | **The builder.** On push events from the outbox: read the tree from gitdb, extract, write the graph. | A push to Hagane shows up in the graph within a minute, with no client. |
| G6 | **Review tiers and the UI.** The classifier on `graph_impact`; the graph pages in the SPA. | Architecture §5, row 11. |

## 5. Open questions

1. **Findings (SARIF).** Uploaded by CI today through the client. With the client no longer uploading, Actions could upload them through the API (write on the repo). Decide in G4.
2. **The enterprise's private modules.** `org_private_modules` decides which dependency paths are fetched as private. It becomes an enterprise or org setting in Hagane; which one is decided in G3.
3. **Graph history.** One graph per branch head, as in Codeboard, or per commit for review tiers on old pull requests. Decide in G5.
