# S5: the code graph in Hagane

*Design, 2026-12-22. Built so far: the import (Codeboard's history merged in, its packages under `internal/codeboard`), G4, G5 (incremental builds, purges and the reference tier for Go included) and G6's backend.*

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
- **The builder is G5** (§3.2): every pushed branch's graph is built in `hagane serve`.

### 1.3 Hagane decides; the graph database enforces

Hagane is the single authorization model (architecture §4.4). There is no copy of its grants in the graph database, and nothing syncs.

- **Each graph transaction carries its grants.** Hagane authorizes the request as for any other API call, then opens the graph transaction with the caller's repo ids by strength (`app.read_repos`, `app.write_repos`, `app.admin_repos`) and org ids (`app.read_orgs`, `app.admin_orgs`). A wider grant implies the narrower one. Without `app.principal_id` every set is empty, whatever the others say.
- **Row-level security stays forced on every graph table,** keyed by repo id against those settings. It checks the same thing Hagane did, so a query bug in the graph code can't reach another repo's rows. Codeboard's `app.principal_id` was a setting the app chose too, so this is the same threat model: a guard against bugs, not against a compromised process.
- **Hagane's repo id is the graph's tenant key.** `code_repos.id` is the Hagane repo id, and every table's `scope_id` becomes a `repo_id`. The org id is kept beside it for the org's private-module rules and the reference tier.
- **A row's org is its repo's.** `(repo_id, org_id)` references `code_repos (id, org_id)` on every graph table. The keys that did this went with `scopes`; without them a writer could label its own rows with the reference tier's org, which every principal reads and every graph resolves into. A repo is created only in an org its caller reads, never in the tier's. One table is written before the repo's row exists and is left out: the style setting (no policy reads its org). Ingest uploads were the other, until they went (codeboard 00066).
- **The web-facing role can't write graphs.** Writes need `app.write_repos`, which only the builder's role is granted. API calls read.
- **The reference tier** (public dependency graphs) is readable by every principal. It is no longer a special root scope: it is an org id with no Hagane org behind it, and its repos are `ReferenceRepoID(org, name)`, named by what they are, never by the caller.

### 1.4 Forward migrations, not a new baseline

The graph schema has 62 migrations: pgGraph's registration, partitions, projections, and 102 `SECURITY DEFINER` reader functions that repeat the access check. Writing a fresh baseline by hand risks losing pgGraph state that a schema dump does not carry.

- **The change is new forward migrations** on the same chain. They drop the dropped features' tables, re-key the rest to repo ids, and re-create the policies and reader functions against the new settings.
- **The access check gets one definition.** `cb_read_repos()`, `cb_write_repos()` and `cb_admin_repos()` (and their org pair) replace the `scope_access` subqueries, so a later change touches a few functions. Policies compare `repo_id = ANY ((SELECT cb_read_repos())::uuid[])`, which the planner runs once per query.
- **No data is migrated.** Graphs are rebuilt from git, so migration 00061 truncates what it re-keys: graphs, uploads, findings and the reference worker's state. The tier's marking, advisories, embedding models and the projections' rows stay. On a database with graph rows, pgGraph logs the truncate and the graph worker folds it; on an empty one the truncate goes unlogged. Codeboard's own deployments are not upgraded in place.
- A squashed baseline can come later, from the migrated schema, once it's stable.

### 1.5 One database cluster, two databases

As decided in §8: the graph keeps its own database, because pgGraph is an untrusted extension, takes locks during builds and can use 2 GB per backend. A small deployment puts both databases on one PostgreSQL cluster (`deploy/graph-postgres` builds it, with pgvector and pgGraph). pgGraph needs a superuser only to install. Every role that runs queries is `NOSUPERUSER NOBYPASSRLS`.

## 2. The seam

Codeboard's graph code took a `memory.Principal` and resolved a scope path. It now takes an `access.Caller`:

```go
type Caller struct {
	ID          uuid.UUID // Hagane's principal (attribution only)
	Kind        string
	DisplayName string
	Attribution Attribution
	Grants      Grants
}

type Grants struct {
	ReadRepos, WriteRepos, AdminRepos []uuid.UUID // a wider grant implies the narrower
	ReadOrgs, AdminOrgs               []uuid.UUID
}
```

- A graph is named by repo id and ref, not by scope path and repo name. Hagane resolves `owner/repo` itself.
- The domain errors (`ErrNotFound`, `ErrForbidden`, validation) and the client attribution moved from `memory` to `access` in G1; `memory` went in G3.
- A repo the caller can't read is `ErrNotFound`, never `ErrForbidden`, as in Hagane's API (404, not 403).

### 2.1 What G3 decided

- **Source is always shown.** Codeboard's source settings (none, snippets, full) are gone: Hagane holds the source, and a caller who reads the repo reads its files there.
- **No audit log in the graph database.** Writes are audited by the API operation that makes them (`x-audit`, G4).
- **Admin, not write, for repo settings.** Dropping graphs, fetching dependencies and storing style findings need admin on the repo. An org's private-module patterns need admin on the org.
- **Findings are keyed by repo and ref.** The repo name column is gone. Style findings are stored only for repos whose admins turn them on (`code_finding_style`).
- **Private modules are an org setting** (open question 2): `org_private_modules` is keyed by Hagane org id.
- **The decision-record graph goes** with memories, and so do the ingest and upload hooks that fed todos.
- **The client keeps its scope until G4.** It still names a scope on the wire; the server it talks to is gone until G4 redoes it on Hagane.

## 3. API and MCP

- **Graph operations join Hagane's OpenAPI spec**, under `/repos/{owner}/{repo}/graph/...`, with `x-permission` (`contents:read` for reads), `x-agent` and `x-audit` like every other operation. MCP tools are generated from them (architecture §4.3), replacing Codeboard's hand-written MCP server.
- **The client and the daemon use a Hagane token** (`HAGANE_TOKEN`, a fine-grained personal access token or an agent's credential) and Hagane's URL. The daemon's local MCP server forwards to Hagane's MCP gateway.
- Codeboard's Connect services (Ingest, StageIngest, PutBlobs, MissingBlobs, Signal, Agent) go. The builder writes in-process.

### 3.1 What G4 decided

- **G4a, G4b: done.** `hagane serve` opens `HAGANE_GRAPH_DATABASE_URL` as the web-facing role, checked and migrated. The graph's reads are operations under `/repos/{owner}/{repo}/graph/...`, all `repo.contents.read`, `x-agent: allow`: report, node, impact, branches, find, neighbours, traverse, path, dependents, hubs, communities, cycles, query, source, lookup, compare, branch impact and rules. Their MCP tools are generated. Source is read from gitdb at the commit a graph reflects, not from uploaded blobs.
- **Findings go through the API** (open question 1). `uploadGraphFindings` takes SARIF 2.1.0 per branch and commit, and `listGraphFindings` lists it. Both use `repo.findings.read` and `repo.findings.write`, held by the repo's writers and the `repo:findings` scope, because findings can name weaknesses not yet fixed. An Actions job gets them with `security-events`, and an untrusted run never does. Agents can't upload. Each build also runs Codeboard's own analysers on the tree it extracted (Go vet, the security rules, the source and graph rules: tools `codeboard-go`, `codeboard-source` and `codeboard-graph`) and stores their findings for the branch as an upload would, replacing each tool's last run, so a fixed finding goes. The analysis reads nothing but the commit and the standard library's types, runs no external binary, and is bounded to five minutes; if it fails, the graph stands and the branch keeps its earlier findings. `HAGANE_GRAPH_ANALYSIS=off` turns it off.
- **Findings show in the node and report reads** for a caller holding `repo.findings.read`, as Codeboard's `graph_node` and `graph_report` showed them to writers: a node's `findings` are those inside it, and the report's a summary, in its Markdown too. Others see neither, and a dependency's graph has none.
- **Drawing the whole graph:** `getGraphLayout` is the analytics' stored layout, the most connected nodes at their positions with the edges between them. It is for the SPA, so agents are refused it (`x-agent: deny`) and it isn't an MCP tool. `getGraphCommunityLinks` is the largest communities and the edges joining each pair, which agents read too. A link names its two communities by their index in the list. The Graph tab's Map draws the layout on a canvas, the largest three communities in colour (more hues don't stay apart for every reader when any node can sit beside any other), with the community links as its table. Export is a download there, and repo admins change the graph settings under Settings › General.
- **Export:** `exportGraph` streams a branch's graph as GraphML, Cypher, JSON, an Obsidian vault, wiki pages, SVG or a canvas, as Codeboard's portal download did, at most 500,000 nodes (a trailer says when it stopped). It is always `application/octet-stream` with the sandbox headers of a raw file, so an SVG of the repo's names never renders on the forge's origin. Agents are refused it.
- **Source in listings:** `findGraphNodes`, `searchGraphSemantic` and `getGraphNode` take `include_source` (and `source_chars`, one budget for the whole listing), as Codeboard's tools did, so an agent needn't call `getGraphSource` per result. The text is read from gitdb at the graph's commit. The client's local index forwards such a call, since it doesn't know the argument.
- **Code search** (`searchGraphCode`, `searchGraphSemantic`) is behind its own `GraphSearch` interface, so forge-wide search can put it behind a shared one later.
  - Grep is gitdb's `TreeService.Grep` at the graph's commit: POSIX extended expressions, not Codeboard's RE2. Each line is placed in its declaration.
  - Semantic search embeds queries with `HAGANE_OLLAMA_URL` (503 `semantic_unavailable` without it). It ranks the symbols the graph worker has embedded (G5, §3.2).
- **G4c, the client: done.**
  - **Transport:** `codeboard client run` and the shim forward to Hagane's `/mcp` as `HAGANE_TOKEN`, filling in owner, repo and ref. Owner and repo come from the git remote on `HAGANE_URL`'s host, and `HAGANE_REPO=owner/repo` overrides that.
  - **Local answers:** while Hagane's graph of the branch is at another commit, `find_graph_nodes` and `get_graph_source` answer from a local index of the checked-out commit, in the API's shapes. They carry degree but no hub score or community. Everything else is forwarded.
  - **Gone:** uploads (graphs, source, decisions, analysis), agent identity, signals and the inbox, and the GitHub PR tools.
  - **Moved to the REST API:** `report` reads `getGraphReport` with `markdown`, `check` composes the branch comparison with findings against a baseline (no hotspot check), and `findings upload` uses `uploadGraphFindings`.
- **The dependency graphs' reads: done.**
  - The navigation reads (find, node, neighbours, traverse, dependents, source, path, lookup) take `dependency`, `ecosystem:name@version`, to read a dependency version's graph instead of the branch's. Every caller who can read the repo reads them: they hold public packages only.
  - `getGraphUpgradeImpact` is `graph_upgrade_impact`, Go only as in Codeboard: the symbols a branch uses that the new version removes or changes, and where.
  - `listGraphAdvisories` is `graph_advisories`, every ecosystem. It needs `repo.findings.read`, as findings do: a reachable match names a weakness that may not be fixed yet.
  - Both can ask the reference worker for a version or packages Hagane lacks. They don't when the repo doesn't fetch dependencies, or when the caller is anonymous, and say so; in Codeboard any caller's request was fetched, whatever the repo's setting. Asking is audited, `graph.dependency.requested` with the versions asked for, because the names leave for a public registry. These two GETs are the only ones with `x-audit`: the record is written only when a request is filed, and their transaction is read-write for it.
  - The worker drops a request once it has tried it, fetched or not. Codeboard kept failed ones, so fifty of them would have held up every request after them; a failure is in `reference_fetches`, and asking again files it again.
- **Prompts:** Hagane's MCP server serves Codeboard's six prompts (`before-change`, `review-branch`, `orient`, `check-rules`, `upgrade`, `why-linked`), renamed to Hagane's graph tools. `review-branch` reads the branch's pull request and its review tier where Codeboard read GitHub's. Each also takes `owner`, `repo` and `ref`, which the local client fills in from the checkout as it does for tools. A prompt is text only: it reads nothing, and the tools it names are called as the agent.
- **Not ported:** `graph_stats`, which the report covers.

### 3.2 What G5 decided

- **One graph per branch head,** as in Codeboard (open question 3). Review tiers on an old pull request read the graph of its head branch as it is now; per-commit graphs can come with G6 if that isn't enough.
- **The queue follows the outbox.** `hagane serve` reads the push events the ref stream writes (00044) from a cursor per enterprise into `graph_builds` (00074): one row per branch, holding its newest commit, or nothing for a deleted branch. A run of pushes builds once. The first run starts at each enterprise's first event, so branches pushed before the builder existed are built too.
- **Builds run in `hagane serve`,** `HAGANE_GRAPH_BUILDERS` at a time (default 1; 0 for a process that shouldn't build). Each build:
  - reads the commit's tree as one tar stream from gitdb's archive (at most 512 MiB; files over 4 MiB are left out);
  - runs the extractors the client runs;
  - writes the ingest with a write grant on that repo alone. The builder is the graph's only writer, so a head it didn't expect is replaced.
  
  It also reads the branch's history from gitdb, as the client read a checkout's: the last 1000 commits but merges, for the files that change together (`changes_with`), and 1000 first-parent commits, for the documents that describe files. Each commit's changed paths are one `FileList` call (paths only), cached in the process by commit id, so after a repo's first build a push costs a call per new commit. Without history, the graph is built without them.

  A failure is retried with backoff (30 s, doubling, at most an hour). After six failures it waits for the next push. A deleted branch's graph is dropped.
- **Builds are incremental** (codeboard 00065), as the client's syncs were.
  - Every build still extracts the whole tree. References resolve across files, so a file's extraction can change when the file didn't. Extracting is the small part: 4 to 6.5 s of a 35 s build of this repo.
  - The builder keeps a hash of each file's extraction beside the graph, with the commit and extractor. The next build ingests only the files whose hash changed, and the paths that went.
  - It's full when nothing is stored, when what's stored isn't the graph's head (a dropped graph, or one another writer moved), when the extractor changed, or when over half the files changed.
  - On this repo (2,990 files, 64,600 nodes), five commits from main took 7 to 21 s each, against 33 to 47 s in full. The incremental and full graphs of a commit matched row for row.
- **A purged repo's graphs go with it** (codeboard 00064, 00100).
  - The purge worker removes everything the graph database holds for the repo before it purges it in Hagane: graphs, the ingest history, uploads, findings, source, settings and queued embedding jobs. If the graph database fails, the repo waits for the next round, as for gitdb.
  - The history's append-only guards let only the purge function through.
  - A soft-deleted repo keeps its graphs until its purge. The API already hides them, because it hides the repo.
  - Each round also sweeps the graph database for repos Hagane no longer has, such as ones purged while it was down.
  - An org's purge removes its private modules.
- **A moved repo's graphs are rebuilt.** A graph's rows are its repo's org's (§1.3), so a transferred repo's next build failed. The builder now purges a repo it finds in another org, and queues every branch it had.
- **Dependencies: the reference tier.** Codeboard's reference worker came over whole, with its fetchers for Go, Cargo, npm, PyPI, Maven and NuGet and its OSV advisory import. Hagane runs it and gives it settings.
  - `HAGANE_GRAPH_REFERENCE_DATABASE_URL`, as `codeboard_reference`, runs it in `hagane serve`. Migrating the graph database creates the tier.
  - Fetching is a repo setting, off until an admin turns it on (`updateGraphSettings`, `repo.graph.settings.write`). The package names leave Hagane, for the public registries.
  - An org's owners list its private packages in GOPRIVATE's syntax (`updateOrgGraphSettings`), matched against every ecosystem's names (`@acme/*` for an npm scope). No repo fetches them. Go modules under `HAGANE_BASE_URL`'s host are Hagane's own repos, and are never fetched either.
  - Every fetch goes through the egress client: no redirects, and no private addresses unless `HAGANE_GRAPH_REFERENCE_ALLOW_PRIVATE=1`, for a mirror on the LAN. Every default registry answers without redirects: the Go proxy and its checksum database, crates.io, npm, PyPI (with files.pythonhosted.org), Maven Central, NuGet (whose sources come from codeload.github.com) and OSV's downloads.
  - Every ecosystem is on by default, from its public registry. `HAGANE_GRAPH_REFERENCE_REGISTRIES` narrows the list or points one at a mirror. Codeboard turned on only Go and Cargo by default; Hagane turns on all six, because nothing is fetched until a repo's admin asks.
  - OSV's advisories for all six are imported daily (`HAGANE_GRAPH_ADVISORIES`, off or a list; `HAGANE_GRAPH_ADVISORIES_URL` for a mirror).
  - **Unused versions are pruned** (codeboard 00067), hourly in the worker's pass. A version's graph stays while a tenant's use names it, a tenant's manifest declares or locks it, a use from a tenant (or from a dependency graph that stays) resolves into it, or a request for it is queued. Otherwise it goes once its last fetch is `HAGANE_GRAPH_REFERENCE_PRUNE_AFTER` old (default `720h`; `0` keeps everything), so a version fetched only for an upgrade comparison waits that long. Its graph, history, embedding jobs and fetch state go, so a later use fetches it again. A package's last version takes its source with it. When the extractor changes, only the graphs that would stay are extracted again (codeboard 00068), since a rebuild restarts the clock; one nothing uses keeps its old extraction until it goes or is asked for again.
  - A node's `external_uses` (`getGraphNode`) names each dependency symbol it uses, and the node in the dependency's graph it resolved to.
- **Analytics and embeddings run beside it,** as Codeboard's worker processes did, each when its role's DSN is set:
  - `HAGANE_GRAPH_ANALYTICS_DATABASE_URL`, as `codeboard_graph`, computes hub scores, communities and the stored report;
  - `HAGANE_GRAPH_WORKER_DATABASE_URL`, as `codeboard_worker`, embeds symbols with `HAGANE_OLLAMA_URL`'s model. That model must be registered in the graph database first (`hagane graph add-model`, or codeboard's `embeddings add-model`), and each ingest then queues its embedding job. When the worker starts, it queues jobs for graphs built before that. Instead of an Ollama, `HAGANE_ONNX_MODEL_DIR` embeds in process with an ONNX model there (bge-small-en-v1.5 by default), in a binary from `make build-onnx` with onnxruntime 1.31's shared library; one provider then serves queries and the worker.
- **Not yet:** extracting only what changed. Extractors resolve over the whole tree; caching each file's parse by blob would need every extractor split into a parse and a resolve step. It waits until builds of large repos are slow: extracting is the small part of a build today (above).

### 3.3 What G6 decided: review tiers

*Backend done; the UI is the UI session's, on its own branch.*

A pull request's **review tier** is `low`, `medium` or `high` (architecture §5, row 11). Path rules set the floor, and the graph can only raise it.

- **Path rules are a ruleset rule,** `review_tier`, on the base branch:
  - `tier_paths`: globs per tier, as `agent_approval_paths` has them (`*` within a segment, `**` across). The floor is the highest tier whose globs match a changed path; with none, it's `low`.
  - `tier_approvals`: the approvals a `medium` or `high` pull request needs to merge. Approval counts combine by max: a tier's count raises a `pull_request` rule's count and never lowers it, and a `low` pull request needs only the `pull_request` rule's.
  - `tier_thresholds`: the graph's thresholds, below. Each is optional, and an unset one is the default's.
- **The graph raises,** from the pull request's impact on the base branch's graph. A tier applies once any of its thresholds is met. The defaults are:
  - `medium` at 1 dependent (a declaration in another file that depends on what it changes), 1 dependent file, or 2 communities;
  - `high` at 25 dependents, 10 dependent files, or 4 communities.

  Deleting a test file is always `high`. Thresholds are whole numbers from 1, and each of `medium`'s is at most `high`'s, the defaults filled in; otherwise the ruleset is refused with a 400. The graph counts at most 20 dependent files, so a threshold for them is at most 20.

  Nodes don't record what's exported, so "an exported symbol changed" is counted as a dependent in another file.
- **Thresholds combine stricter-wins,** like approvals and workflow policies. Each applicable rule's unset thresholds count as the defaults, and the lowest of each figure wins. So one ruleset can lower a threshold, but raising one needs every applicable ruleset to raise it. Two `review_tier` rules in one ruleset combine the same way. Evaluate-mode rulesets count, as they do for the floor.
- **Reading it:** `getPullReviewTier` (`repo.pulls.read`; agents may call it, and it's an MCP tool). It returns:
  - the tier and the floor;
  - `rulesets`, naming the rules that apply. It's always computed, and is advisory when `rulesets` is empty;
  - the reasons, highest first, with at most 20 paths each and a `paths_count`;
  - the graph's figures and the `thresholds` that applied, with `thresholds_from` naming the ruleset each came from (none: the default). A graph reason names the ruleset whose threshold it met. It also gives a `state`: `used`, `not_built`, `building` (a build of the base or head is still to come, so the tier may change) or `failed`, with the build's error;
  - `required_approvals`, and `approvals`, counted by the same code as the merge check.
- **Using it:**
  - Merging enforces `tier_approvals`, as a `review_tier` merge blocker.
  - `workflow_policy` gains `agent_approval: tier`: an agent's runs wait unless its pull request is `low`, and an agent's push with no pull request waits. When policies combine, the stricter wins: never, paths, tier, always.
- **Build status:** `listGraphBranches` gains `builds`: the branches queued, building or failed, each with its attempts, last error, and when it was queued, started and failed (00075).

## 4. Milestones

| # | What | Done when |
|---|---|---|
| G1 | **The seam.** `access.Caller`, its attribution and the domain errors move out of `memory`; the graph packages use them. Behaviour unchanged. | Only the scope calls G3 replaces tie the graph to `memory`; every test passes as before. |
| G2 | **Codeboard's server goes.** Its HTTP server, the portal, the OAuth server and personal access tokens, the MCP server, the server side of the Connect protocol, search, agents, signals, todos and the source store, with their tests and commands. The graph's tests that call the graph service directly stay. | `go list` shows none of them; the graph suite passes. |
| G3 | **The schema.** Forward migrations: repo-keyed tables, `cb_can_read`/`cb_can_write`, the reader functions re-created; memories, scopes, principals and the dropped features' tables go, and `memory` with them. The test harness grants repos instead of scopes. | The graph security suite passes against repo grants, including reads across repos refused. |
| G4 | **Hagane serves the graph.** The graph database pool in `hagane serve`, the spec operations and generated MCP tools (porting the wording and formatting of Codeboard's graph tools, in its history). **The client is redone on Hagane:** Hagane tokens, no uploads, no agent identity or signal inbox, and its local index for unpushed work. Until then the client's server features have no server. | An agent asks Hagane's MCP for a repo's dependents with its own token, and is refused another org's repo. |
| G4s | **Code search.** Grep and semantic search over a branch's graph, as operations and MCP tools (§3.1). | Grep finds a line at the graph's commit in its declaration; semantic search ranks embedded symbols once G5 writes their embeddings. |
| G5 | **The builder.** On push events from the outbox: read the tree from gitdb, extract, write the graph, and embed its symbols for semantic search (§3.2). | A push to Hagane shows up in the graph within a minute, with no client. |
| G6 | **Review tiers and the UI.** The classifier on `graph_impact`; the graph pages in the SPA (§3.3). | Architecture §5, row 11. |

## 5. Open questions

1. ~~**Findings (SARIF).**~~ Through the API, with `repo.findings.write` (G4, §3.1).
2. ~~**The enterprise's private modules.**~~ An org setting (G3, §2.1). An enterprise-wide list can come later, on top.
3. ~~**Graph history.**~~ One graph per branch head, as in Codeboard (G5, §3.2).
