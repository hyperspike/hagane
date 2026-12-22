# Decision: reference graphs for dependencies

Status: accepted in part, 2026-11-27. Built so far: dependency nodes
(`package-manifests.md`), Go external references in `code_external_refs`,
the public tier's policies and `codeboard_reference` role, and the
reference worker for Go: fetching and verifying Go modules (`internal/reference`, `codeboard
reference fetch`); see "Build order".

- **Accepted** (first section below): the server fetches the public
  dependencies that tenants' lockfiles pin, extracts them, and stores
  their source. Clients fetch private ones. Tenant code links into
  dependency graphs, and tests are mapped through dependency code.
- **Still proposed:** the curated catalog, its signed OCI bundles, and
  C datasets (Linux, glibc). The sections after the first one describe
  them. The first section overrides them where they differ.

## Accepted: fetch what lockfiles pin, and map through it

Decided with the user on 2026-11-27: fetching is allowed, and dependency
source is stored on the server (`source-on-server.md`).

### What triggers a fetch

- **Only for repositories that ask** (decided with the user on
  2026-11-30; migration `00047`). Fetching is a repository setting,
  `code_repos.fetch_dependencies`, off for every repository until a
  maintainer of its scope turns it on: the switch on the portal's Code
  graphs page, or `POST /graphs/fetch-dependencies`. The worker's wanted
  lists (`cb_reference_wanted*`) read only those repositories' graphs, and
  without any it does not re-extract the tier's graphs for a new
  extractor either. Before, every repository's dependencies were fetched,
  and those dependencies' own dependencies, and each graph was embedded:
  on the LAN stack one install queued 250 dependency graphs, over 480,000
  nodes, ahead of its own repositories. Turning it off stops new fetches
  only. The graphs already fetched stay, and any repository's uses still
  resolve into them, whichever repository's turn fetched them: the worker
  lists those through `cb_reference_resolvable*` (migration `00050`) and
  resolves them without fetching or re-extracting. Until `00050` the
  wanted lists were the only route to resolution, so a use ingested after
  its version was fetched never resolved, and a full re-ingest (forced by
  every extractor change) left a repository with no resolved uses and no
  through edges.
- **Tenants' lockfiles, not a catalog.** Client ingests carry dependency
  nodes with their pinned versions (`package-manifests.md`). A dependency
  version is fetched the first time a graph that fetches dependencies pins it. A version no graph
  pins any more is pruned after a grace period, like unreferenced blobs.
- **Only packages that code imports.** A Go module is extracted package by
  package, only the packages tenant code or an extracted package imports,
  so the import closure grows on demand. A crate, an npm package and a
  Maven artifact are extracted whole, since they are one unit. This
  repository has about 100 Go requires. Extracting whole modules would
  add more graph than the repository itself.

### Public dependencies: the server fetches them

- **Public means fetched from a public registry with a public checksum.**
  The client decides, because only it knows its configuration and
  credentials, and marks each dependency node `registry: public` or
  `private`:
  - **Go:** a module not matched by `GOPRIVATE`, `GONOPROXY` or
    `GONOSUMDB`, whose `go.sum` line the client has.
  - **Rust:** `source = "registry+https://github.com/rust-lang/crates.io-index"`
    in `Cargo.lock`.
  - **npm:** a `resolved` URL on `registry.npmjs.org`, with its
    `integrity` hash.
  - **Maven:** Central. **NuGet:** nuget.org.

  A private module's path is never sent to a public proxy, because its
  name is information too.
- **A reference worker fetches them.** This is a new runtime role,
  `codeboard_reference`, in its own deployment so that egress can be
  limited to it. It fetches from:
  - the Go module proxy, verified against `sum.golang.org`;
  - crates.io's static crate archives, verified against the index
    checksum;
  - npm tarballs, verified against the registry's integrity hash;
  - Maven Central `-sources.jar` files, verified against the published
    SHA-1 or SHA-256;
  - nuget.org packages, plus the source repository at the SourceLink
    commit for C#.

  It verifies against the registry's own checksum, not the tenant's, so
  one tenant cannot plant content that another tenant then reads.
- **Graphs and source live in the public tier,** once per deployment
  (see "Two tiers" below). There is one graph per dependency version:
  repository = `<ecosystem>:<name>`, ref = the version. The source is
  stored in that tier's `code_blobs`, deduplicated by hash. Every
  principal can read them, and only `codeboard_reference` writes them.
- **Configuration:** fetching from the Go module proxy and crates.io is
  on by default. npm, Maven Central and nuget.org are off until listed.
  - `CODEBOARD_REFERENCE_FETCH`: `on` (the default) or `off`. `off` stops
    all public fetching. Graphs already fetched stay, and tenant code
    links to them, but no new version is fetched. Helm:
    `reference.fetch`.
  - `CODEBOARD_REFERENCE_REGISTRIES`: the registries the worker may use,
    by ecosystem. The default is
    `go=https://proxy.golang.org,cargo=https://static.crates.io`, with
    `sum.golang.org` and the crates.io index as the checksum sources. An
    entry can name an internal mirror instead (Athens, Artifactory, a
    crates.io mirror), or add `npm=`, `maven=` or `nuget=`. Leaving an
    ecosystem out turns it off. An empty list is the same as `off`.
  - Go's checksum database: `CODEBOARD_REFERENCE_GOSUMDB` (default
    `sum.golang.org`). It can be set to a mirror's checksum database, or
    to `off` behind a trusted mirror. With `off`, a module is checked
    only against the mirror, and is marked so on its graph.
  - The worker runs only where `codeboard_reference` is deployed. A
    deployment that never runs it fetches nothing, whatever the settings.

### Private dependencies: the client fetches them

- **The client uses its own configuration and credentials.** That means
  `GOPROXY` and `GOPRIVATE`, `go mod download` semantics read through
  go-git or HTTP (no `go` binary needed), Cargo registry tokens, `.npmrc`
  and `settings.xml`. The local caches come first: `GOMODCACHE`,
  `~/.cargo/registry/src`, `node_modules`, `~/.m2`.
- **It extracts them where they are, and ingests into the tenant tier:**
  one graph per dependency version in the organization's dependency
  scope, deduplicated across the organization's repositories. Source is
  uploaded under the scope's source mode, like any repository.
- **Reading follows the scope's rules.** A private dependency's source
  does not inherit (`source-on-server.md`). Readers need a role on the
  dependency scope, which an organization can grant to all its members.

### Untrusted archives

- **Fetched archives are untrusted input,** even after their checksum
  matches. A checksum shows the bytes are what the registry serves, not
  that they are safe. The worker therefore:
  - limits each archive (100 MiB) and each file (1 MiB stored);
  - rejects absolute paths, `..`, symlinks and duplicate entries;
  - extracts in memory with the client's extractors and ingest limits;
  - never runs anything: no `build.rs`, npm install scripts, Maven
    plugins or `go generate`.
- **Third-party text is marked,** as below: doc comments from dependency
  code are a prompt-injection channel, so MCP results label them as
  third-party data.
- **Secrets:** dependency source goes through the same secret scanner and
  redaction as tenant uploads. Published packages do ship keys.

### Links from tenant code into dependencies

- **External references,** as in "Links from tenant code into reference
  graphs" below, in `code_external_refs`. Extractors record calls and
  type uses of packages outside the corpus instead of dropping them:
  ecosystem, package, version (from the dependency node) and target key.
  The worker resolves them once the dependency graph exists. Go and Rust
  resolve `extracted`, and Java and C# `inferred` through a package index.
- **Tools follow them.** `graph_node`, `graph_neighbors`, `graph_path`,
  `graph_source` and `graph_query` step into the dependency graph and
  label each result with the dependency and version. So "what does
  `Builder.Complete` do" returns its source.
  - **Built, 2026-11-28: `graph_node` and `graph_source`.** `graph_node`
    on a tenant node lists `external_uses`: each use's dependency (as
    `ecosystem:name@version`), target key, line and, once the worker
    resolved it, the dependency graph's node and provenance. Passing that
    dependency and key back as `dependency` and `node` opens the node in
    its own graph, for any caller; its `used_by` lists the code that uses
    it in the scopes the caller reads (RLS: another organization sees
    none). `graph_source` with `dependency` returns the stored,
    redacted text. A version the tier lacks is `not_found`, naming the
    versions it has.
  - **Third-party text is marked.** Graphs report `dependency` and
    `third_party`, and results that include a dependency's nodes add a
    notice that their doc comments and source come from upstream authors,
    a prompt-injection channel.
  - **Every graph tool** that takes scope, repo and ref also takes
    `dependency` (`graph_find`, `graph_search`, `graph_neighbors`,
    `graph_traverse`, `graph_path`, `graph_query` with snippets,
    `graph_affected`, `graph_hubs`, `graph_community`, `graph_report`,
    `graph_cycles`, `graph_stats`), within that dependency's graph, with
    the third-party notice.
  - **Not yet:** `graph_grep` (refused: its search checks a role on the
    graph's scope, which the tier's members-less scopes cannot give), the
    client's local `doc_section` (it reads the working tree; dependency
    graphs hold no Markdown anyway), and traversal across the link from
    tenant code into the dependency.

### Mapping functions and tests through dependencies

Many tests reach tenant code only through a dependency:

- `rootCmd.Execute()` runs the `RunE` of a cobra command;
- `httptest.NewServer(h)` and `ServeHTTP` reach a handler;
- a gRPC server reaches its service implementation;
- `t.Run` reaches its closure;
- controller-runtime reaches a `Reconcile`.

Today those tests look disconnected from the code they exercise.
Traversal can't follow them across graphs, because edges never cross
graphs. Summaries bridge that:

- **Callback summaries.** For each exported function of a dependency
  graph, the reference worker computes which caller-supplied code it may
  end up invoking, within the dependency's own call graph:
  - a function-typed parameter;
  - a method of an interface-typed parameter or receiver field;
  - a function-typed field of a struct the caller fills
    (`cobra.Command.RunE`, `http.Server.Handler`).

  A summary is stored with the dependency version's graph and computed
  once per version.
- **Through edges in the tenant graph.** When a tenant graph and the
  dependency graphs it references are both current, the graph worker
  applies the summaries to the tenant's external references. A call to
  `Execute` on a command tree whose commands set `RunE: runServe` gets a
  `calls` edge from the caller to `runServe`, marked:
  - `inferred`;
  - origin `.codeboard/through`;
  - `attrs.via` naming the dependency function, on a node, since edges
    have no attributes.

  The edges are recomputed on each ingest of either side, like other
  derived edges. Because they are ordinary edges inside the tenant graph,
  `graph_affected`, the test search, `graph_impact`, hub scores and
  communities use them with no change. Results show "through
  `cobra.Command.Execute`".
- **Writing derived edges is a new grant.** The graph worker currently
  writes analytics columns only. It gets `INSERT` and `DELETE` on
  `code_edges` for origin `.codeboard/through` only, with adversarial tests
  that it cannot touch other origins or cross graphs.

### Build order

1. Dependency nodes with pinned versions, checksums and `registry` from
   manifests and lockfiles (`package-manifests.md`).
2. ~~External references recorded by the Go extractor, and
   `code_external_refs` with forced RLS.~~ Done:
   - **Extraction** (`internal/extract/golang/external.go`): a
     qualified identifier of a third-party package (`cobra.CheckErr`, a
     call when it is the callee, else a reference) and each keyed field
     of a composite literal of a third-party type (`cobra.Command{RunE:
     run}` gives `.::Command.RunE`), from the enclosing declaration. The
     linker resolves the import path to the dependency node with the
     longest module prefix, takes the version the nearest `go.mod`
     declaring it requires, and keys the target as the dependency's own
     graph will: the package's directory in the module (`.` for its root),
     `::`, the symbol. Undeclared modules and the standard library give
     nothing.
   - **Wire and storage:** `File.external_refs` (`ExternalRef` in
     `graph.proto`; extractor `codeboard/85`). Migration 00028 adds
     `code_external_refs`: the source node, kind, ecosystem, package,
     version, target key, origin path and line, and the resolved node,
     its provenance and time, null until the reference worker writes
     them. Ingest replaces a file's rows with its edges, and rows go with
     their source node. They count toward the edge limits.
   - **Access** is the graph's, as for `code_edges`: readers including
     inherited ones see them, writers on the owning scope insert and
     delete them. The app inserts only the extracted columns and cannot
     update, so no tenant can point a use at another graph's node; a
     trigger keeps the source in the row's graph. Other runtime roles
     have no access (`integration/security/externalrefs_test.go`).
   - **Measured** on this repository: 4,422 references to 35 modules
     (`google/uuid` 1,453, the MCP SDK 502, protobuf 487), against 101,940
     edges; every one has a version.
   - **Not yet:** methods called on values of dependency types (the
     stand-in packages have no types to select them from), the standard
     library, Rust, and any read path: no tool shows them until they
     resolve.
3. ~~The public tier's RLS change and the `codeboard_reference` role, with
   adversarial tests.~~ Done (migration 00030,
   `integration/security/referencetier_test.go`):
   - **The tier** is one organization, marked in the singleton
     `reference_tier` with the service principal the worker writes as.
     `codeboard reference init [-slug public-deps]` creates both on the
     operator connection; an existing organization cannot be marked
     unless it has no members, group mappings, memories or repositories,
     so marking never publishes a tenant's data. Marking is append-only,
     and from then on `scope_members` and `idp_group_mappings` refuse
     rows in its scopes.
   - **Reads:** `app_select_reference` on `code_repos`, `code_graphs`,
     `code_graph_commits`, `code_nodes`, `code_edges`, `code_blobs`,
     `code_external_refs`, `code_node_embeddings` and
     `code_graph_layouts`: any set principal reads the tier's rows; an
     unset one still reads nothing.
   - **Writes:** only `codeboard_reference`, and only rows of the tier
     (`reference_own`). A dependency version's graph is the repository
     `<ecosystem>:<name>` at ref = version; `code_repos.name` accepts that
     form, and the app's insert policy still requires the tenant pattern.
   - **Resolution:** the reference role reads tenants' external references
     by dependency and target only (no source node, graph or file: column
     grants), and updates only the resolution columns. A trigger refuses a
     resolved node outside the tier and a resolution without provenance;
     deleting the resolved node makes the use unresolved again.
   - **Not shared:** tenants' rows stay invisible to other organizations
     whether resolved or not, and edges still never leave their graph.
   - **What a public graph tells another tenant:** that some graph on the
     deployment pins that version, since a version is fetched when one
     does. The tier records no tenant, so it says nothing about which.
     A deployment that finds even that too much leaves the worker off.
   - **Tools:** `graph_node` and `graph_source` take `dependency`
     (`go:github.com/spf13/cobra@v1.8.1`) in place of scope, repository
     and ref, and read that version's graph in the tier
     (`codegraph.GraphRef.Dependency`). Tier graphs need no source mode:
     the tier stores every graph's source for every reader. See "Links
     from tenant code into dependencies".
4. The reference worker for Go: proxy fetch, `sum.golang.org` check,
   per-package extraction, source storage, and resolving external
   references.
   - **Fetching is built** (`internal/reference`). It covers:
     - the GOPROXY protocol and `CODEBOARD_REFERENCE_*` configuration;
     - checks against the checksum database, with its signed tree
       verified through `golang.org/x/mod/sumdb`;
     - module zip checks: entries under `path@version/`,
       `module.CheckFilePath`, no case duplicates, regular files only,
       at most 100 MiB and 50,000 files;
     - extraction of the packages named, in memory, without tests,
       testdata or vendor.

     `codeboard reference fetch module@version [package...]` runs it
     locally and writes nothing to a server. Results:
     - cobra v1.8.1 verified against sum.golang.org: 442 nodes and
       1,884 edges in 230 ms;
     - controller-runtime v0.19.0's `builder` and `reconcile` packages:
       134 nodes in 671 ms.
   - **Tests:** a tampered zip from a proxy fails against x/mod's test
     checksum database. A test against the real proxy runs with
     `CODEBOARD_REFERENCE_NETWORK_TEST=1`.
   - **The worker is built** (`internal/reference/worker.go`, `codeboard
     reference worker`, migration 00032, Helm `reference`, off by default).
     Each pass:
     - lists the Go versions whose uses are not yet looked up, with the
       package directories they name (`cb_reference_wanted_go`), across
       organizations but without who uses them;
     - skips a module any organization lists as private. **Decided with
       the user on 2026-11-28:** the patterns are an organization setting
       (`org_private_modules`, GOPRIVATE syntax), set by maintainers of
       its root (`codeboard scope private-modules`, audited), not the
       clients' environment, so every client, CI and web ingest gets the
       same answer. Unset, every module is fetched, as the go command
       does without GOPRIVATE;
     - fetches only the packages the uses name that the version's graph
       lacks, plus those it has, and replaces the graph in the tier with a
       full ingest (`codegraph.Service.IngestReference`), the files'
       source stored redacted as clients store theirs; a file that still
       scans after redaction is not stored;
     - resolves the uses to the graph's nodes by key (`extracted`), and
       marks the rest looked up (`resolve_attempted_at`), cleared when the
       graph grows.
   - **State:** the checksum database's signed tree is kept in
     `reference_sumdb_state` (compare and swap), so a restart cannot roll
     it back; `reference_fetches` records each version's archive hash, the
     packages it lacks, and failures, retried after an hour, doubling to a
     week.
   - **Tenant rows only through functions.** 00030 gave the role column
     grants on every organization's `code_external_refs`; ingest into the
     tier needs every column of its own rows, which column grants cannot
     separate, so 00032 replaced them: the role reads and writes tier rows
     like other tier tables, and reaches tenants' rows only through
     `cb_reference_wanted_go`, `cb_reference_resolve` (into a tier graph)
     and `cb_reference_mark`.
   - **Tests:** `integration/referenceworker_test.go` (a fake fetcher over
     local modules: only the named packages fetched, the private module
     never asked for, redacted source readable from another organization,
     back-off, growth) and `integration/security/privatemodules_test.go`.
   - **Not built:** the nearest version in the same minor (`inferred`),
     pruning versions no graph pins, more than one replica (passes are not
     locked; run one), and any tool reading the tier.
5. Go callback summaries and through edges. Measure tests newly reaching
   tenant code on this repository (cobra, `net/http`, Connect).
   **Decided with the user on 2026-11-28:** third-party modules first;
   the standard library (`net/http`, `httptest`, `t.Run`) later, since it
   needs its own fetch path and several times the external references.
   - **Extraction (built, extractor `codeboard/86`, migration 00034):**
     - a call through a function-typed struct field is an `invokes` edge
       to the field (cobra's `c.RunE(c, args)`: `Command.execute
       -invokes-> Command.RunE`), and a dependency kind;
     - a function that calls its own parameter, closures included, lists
       it in `attrs.invokes_params` (Connect's `NewUnaryHandler` calls
       `unary`: `[1]`);
     - handing a corpus function, method value or closure to a dependency
       is a `binds` external reference with the function bound
       (`bound_node`): a field of a dependency type's literal
       (`cobra.Command{RunE: run}`: `.::Command.RunE`) or an argument of
       a dependency function (`connect.NewUnaryHandler("/x", s.Ingest)`:
       `.::NewUnaryHandler#1`, which resolves to the function). A closure
       binds its enclosing declaration, whose node its calls belong to.
   - **Storage and grants (migration 00034):** `bound_node` stays in the
     row's graph (trigger); `code_callback_summaries` per tier graph,
     written by the reference role; the graph role reads external
     references and writes `calls` edges with provenance `inferred` and
     origin `.codeboard/through`, and nothing else, plus
     `code_edge_vias` naming the tier function each goes through; clients
     can no longer write edges under that origin. Resolving a use marks
     its graph due for analytics when it can change the graph's through
     edges: a binds use with its bound function, or a call of a function
     with a callback summary in a graph with such a binds use (migration
     00046; before, every resolution did, and while the reference worker
     caught up, repositories' graphs were refreshed every pass with
     nothing to change). Adversarial tests:
     `TestCodeCallbackBoundaries`.
   - **Summaries and through edges (built):** after each ingest into the
     tier, the reference worker writes, per exported function or method,
     the callback fields it or its transitive calls within the graph
     invoke (`code_callback_summaries`), and marks the tenant graphs
     using that graph due (`cb_reference_touch`, migration 00035); tier
     graphs an older extractor built are extracted again. The graph
     worker, first in each graph's analytics, replaces its through
     edges: a caller of dependency function F to each function the graph
     binds to a field in F's summary, and a function binding a callback
     to an argument F calls (`attrs.invokes_params`) to that callback;
     `calls`, `inferred`, confidence 50, origin `.codeboard/through`, F
     in `code_edge_vias` (`internal/codegraph/through.go`).
   - **Measured on this repository, 2026-11-28** (35 modules from the
     local module cache, `TestMeasureThroughEdges`): the worker fetched
     them in 22 s (36,736 tier nodes, 3,493 summaries, 4,641 uses
     resolved, 52 not found); 14 through edges, all `internal/rpc::Handler`
     (which calls `connecthttp.Mount`) to the generated Connect adapter
     methods (`graphServiceHandler.stageIngest`, ...); **no declaration
     gained a test** in `graph_affected`.
   - **Why none:** the premise above ("those tests look disconnected")
     does not hold for Go as extracted. The code that binds a callback
     references it (`RunE: run`, `connect.Method{Handler:
     adapter.register}` are in-corpus `references` edges), and
     `graph_affected` follows references backwards, so a test reaching
     the binding site already reaches the callback. That covers cobra's
     usual `var rootCmd = &cobra.Command{RunE: run}` too. What through
     edges add is a `calls` path from the dependency's caller into the
     callback, for `graph_path` and `graph_traverse` restricted to calls,
     and call-graph views; `TestThroughEdges` checks that path exists
     only with them.
   - **Not built, and not worth building for test mapping alone:** calls
     on values of dependency types (`rootCmd.Execute()`; the stand-in
     packages have no types), interface-typed callbacks
     (`http.Server{Handler: h}`), and the standard library. A case they
     would fix is a callback whose binding site no test reaches, which
     this repository does not have.
6. The client's private fetch for Go.
7. Rust, then npm, then Java and C#. **Asked for by the user on
   2026-11-28: Rust, npm and Python.**
   - **Rust, built** (migration 00037, extractor `codeboard/87`):
     - **Uses:** paths into a declared crate, `use` declarations
       (`imports`, from the file), qualified paths in code
       (`serde_json::to_string`) and paths starting with a name a `use`
       binds to a crate (`use serde_json::Value; ... Value::from`), each
       an external reference whose target is the path after the crate
       name (`Value::from`). Calls are `calls`. Method calls on values of
       crate types are not seen, as for Go.
     - **Version:** the one `Cargo.lock` pins that the nearest
       `Cargo.toml` requirement admits (by its leading numbers, as
       Cargo's caret reads them), or the only locked one.
     - **Fetching:** `static.crates.io/crates/{name}/{name}-{version}.crate`,
       verified against the sparse index's `cksum`
       (`index.crates.io`, or `CODEBOARD_REFERENCE_CARGO_INDEX` for a
       mirror; `verified` is `index`). The archive is read in memory
       (regular files under `name-version/` only, clean paths, no
       case-folded duplicates, the same size limits), and only `src/` and
       `Cargo.toml` are extracted, with the Rust extractor; nothing is
       built or run. A crate is one graph, `cargo:{name}` at the version.
     - **Resolution by path, not key:** a crate's declarations' qualified
       names carry its module path (`serde_json::value::Value`), and its
       module files list their `pub use` re-exports in `attrs.reexports`
       (`serde_json::Value` for `serde_json::value::Value`, globs as
       `serde_json::*`). The worker builds that index and resolves each
       use's target through it, following re-exports a few deep, then
       writes the matches through `cb_reference_resolve_map`; it reads
       the targets with `cb_reference_targets` and the versions with
       `cb_reference_wanted`, which, like the Go functions, say what is
       used, never by whom.
     - **Tests:** `TestRustExternalRefs`, `TestCargoFetcher` (checksum
       mismatch, unknown version, `..` and symlink entries refused),
       `TestPathIndex`, and `TestRustDependencies` end to end against a
       local crates.io stand-in.
     - **Not yet:** re-exports of another crate (`pub use serde::Deserialize`
       in a crate that re-exports its dependency), `extern crate`
       renames, and macros' expansions.
   - **npm, built** (extractor `codeboard/88`; off until
     `CODEBOARD_REFERENCE_REGISTRIES` lists `npm=`, as decided above):
     - **Manifests:** `package.json` gets a package node importing its
       `dependencies`, `devDependencies` (scope `dev`), `peerDependencies`
       and `optionalDependencies` (`file:`, `link:` and `workspace:`
       versions are local packages, left out); `package-lock.json`
       (lockfileVersion 1 to 3) pins versions with their integrity hashes
       and the edges between packages, `registry` public for
       `registry.npmjs.org`. Measured on this repository: 444 uses across
       12 packages, every one with a locked version.
     - **Uses:** an import of a bare specifier the nearest `package.json`
       declares imports its dependency node from the file; each name it
       binds is an external reference `<subpath>::<name>` (`.::debounce`,
       `fp/map::default`, `.::default` for a default import), and uses of
       the bound names in code are references or calls from the
       declaration with the members after (`.::Router.use`). ESM imports,
       `import x = require()` and `require()` declarations; `node:` and
       relative specifiers are not packages.
     - **Fetching:** the registry's version document (`/{name}/{version}`)
       gives the tarball, which must be on the registry's own host, and
       the integrity hash it must match (SHA-512; `verified` is
       `integrity`). The tarball is read like a crate, under its one top
       directory. When the package ships type declarations only those are
       extracted, since they describe its API; otherwise its JS and TS
       sources, at most 32 MB. Nothing is installed or run.
     - **Resolution:** declarations answer to `file:<key>`
       (`file:button.d.ts::Button`); each file's `export ... from` and
       re-exported imports are listed in `attrs.reexports`; and the
       package's entry points, from `exports` (types, import, module,
       default, require conditions; wildcard subpaths are not followed),
       else `types`, `module`, `main` or `index.js`, plus every file by
       its path for packages without `exports`, are re-exports on a
       `package.json` node: `.::*` is `file:index.d.ts::*`.
     - **Not yet:** CommonJS exports (`module.exports = {...}`), wildcard
       export subpaths, `@types/*` packages for untyped ones, and
       workspaces' own packages (they are the corpus). pnpm and Yarn
       lockfiles are read since extractor `codeboard/97`
       (`package-manifests.md`).
   - **Python, built** (extractor `codeboard/89`; off until
     `CODEBOARD_REFERENCE_REGISTRIES` lists `pypi=https://pypi.org`, like
     npm):
     - **Manifests:** `requirements*.txt` (and `constraints*.txt`): each
       requirement imports its distribution from the file, an exact `==`
       pin also locks it with its first `--hash`; `pyproject.toml`: a
       package node for `[project]` (or Poetry's) name importing
       `[project].dependencies`, `optional-dependencies` (scope
       `optional`), PEP 735 `[dependency-groups]` and Poetry's dependency
       tables (dev groups as `dev`); `uv.lock` and `poetry.lock` lock
       versions and the edges between distributions, `registry` public
       for `pypi.org`. Distribution names are in PEP 503 normal form
       (`pypi:pyyaml`).
     - **Uses:** imports of modules outside the corpus import the
       providing distribution's node; each bound name, and each use of
       it, is an external reference by its full dotted path
       (`requests.Session`, `requests.adapters.HTTPAdapter`; `np.array`
       is `numpy.array`). The import does not say which distribution
       provides a module, so the top-level name is normalized as a
       distribution name, with a table of the well-known exceptions
       (`yaml` is PyYAML, `bs4` beautifulsoup4, `PIL` Pillow, `cv2`
       opencv-python, `sklearn` scikit-learn, ...). Undeclared modules,
       the standard library among them, give nothing.
     - **Fetching:** PyPI's JSON API (`/pypi/{name}/{version}/json`)
       lists the version's files with their SHA-256 digests; the worker
       takes a pure wheel, else the sdist, else any wheel, from the
       registry's host (or `files.pythonhosted.org` for pypi.org),
       checks the digest (`verified` is `digest`), reads the archive in
       memory under the same rules, and extracts its `.py` and `.pyi`
       files but tests, docs, examples, build scripts and metadata.
       Nothing is built or installed.
     - **Resolution:** declarations' qualified names are their dotted
       paths (`requests.sessions.Session.mount`), and a package's
       `__init__.py` lists what it makes public (`from .sessions import
       Session` as `requests.Session`, `from .api import *` as
       `requests.*`).
     - **Not measured** on a real repository: this one declares no
       Python dependencies.
     - **Not yet:** namespace packages spread over distributions
       (`google.*`), distributions whose import names the table lacks
       (the wheel's `top_level.txt` names them, but tenants' code is
       extracted before any wheel is seen), `Pipfile.lock`, re-exports
       outside `__init__.py`, and `__all__`.
   - **Java and Kotlin, built** (extractor `codeboard/96`, migration
     00040; off until `CODEBOARD_REFERENCE_REGISTRIES` lists
     `maven=https://repo1.maven.org/maven2`, like npm and PyPI):
     - **Uses:** imports from packages outside the corpus link to the
       Maven artifact that most likely provides them, `inferred`, with
       external references by qualified name (`package-manifests.md`,
       "Code to dependency"). The version is the one the nearest POM or
       Gradle lockfile locks.
     - **Fetching:** the artifact's `-sources.jar` from the repository
       layout (`{group as path}/{artifact}/{version}/`), checked against
       the checksum file beside it: `.sha512`, else `.sha256`, else
       `.sha1` (`verified` is `checksum`, `checked_by` the algorithm).
       Central has no checksum database or index, so this guards the
       transfer, not the publisher; PGP signatures (`.asc`) are not
       checked, since nothing ties a signing key to a groupId's owner. The
       jar is read in memory under the archive rules, and its `.java` and
       `.kt` files but `META-INF` and test or sample directories are
       extracted with the Java extractor. Nothing is compiled or run. The
       graph's packages are the Java packages it declares, which is the
       artifact's package index.
     - **Resolution:** by node key, which for Java and Kotlin is the
       package-qualified name (`org.slf4j.LoggerFactory.getLogger`), the
       name tenants' uses give.
     - **Measured** (live, 2026-11-29): slf4j-api 2.0.13 (SHA-1, 46
       files, 0.6 s), Guava 33.2.1-jre (SHA-1, 626 files, 15,652 nodes,
       1.4 s), kotlinx-coroutines-core-jvm 1.8.1 (SHA-512, 168 files,
       0.4 s), OkHttp 4.12.0 (SHA-512, 123 files, 0.3 s).
     - **Not yet:** correcting an inferred artifact from the fetched
       package index (a use of a package the jar lacks stays unresolved),
       Kotlin multiplatform artifacts whose root jar holds only common
       sources (the `-jvm` variant a Gradle lockfile names is fetched
       as itself), and overloads, which share a key.
   - **NuGet, built** (migration 00044; off until
     `CODEBOARD_REFERENCE_REGISTRIES` lists
     `nuget=https://api.nuget.org/v3/index.json`):
     - **Uses:** C# usings link to packages (`package-manifests.md`, "Code
       to dependency"); type-naming usings and their uses are external
       references by qualified name.
     - **Fetching:** packages hold assemblies, so the source comes through
       SourceLink. The service index gives the package content and
       registration bases; the registration leaf, the catalog entry, whose
       `packageHash` (SHA-512) the `.nupkg` must match. The package's
       `.nuspec` `<repository>` names the repository and the full commit
       hash; only github.com repositories are fetched, as the codeload
       tarball of that commit. That tarball has no published checksum, so
       it is trusted as GitHub's tree at the commit, not checked against
       the commit's hash: `verified` is `sourcelink`, and `checked_by`
       names `github.com/owner/repo@commit`. The tarball (at most 200 MB
       compressed) is read in memory; symlinks and other entries that are
       not regular files are skipped, as are tests, samples, benchmarks
       and build output. In a repository of many packages, the directory
       of `<id>.csproj` (not a `ref/` reference assembly) is what is kept,
       at most 48 MB of C#.
     - **Resolution** by qualified name (`Newtonsoft.Json.JsonConvert`),
       since C# keys are file-based. The graph's packages are its
       namespaces.
     - **Measured** (live, 2026-11-29): Newtonsoft.Json 13.0.3, 233 files
       and 3,204 nodes in 1.3 s; Polly.Core 8.4.0, 174 files, 0.4 s;
       Microsoft.Extensions.Logging 8.0.0, its 17 files of dotnet/runtime
       in 3.6 s; Serilog and Dapper under 0.5 s.
     - **Not fetched:** packages without SourceLink metadata or off
       GitHub, and source generators' output.
8. Upgrade impact (`graph_upgrade_impact`): the API diff between two
   versions joined against external references. **Built, 2026-11-28, Go
   only** (`internal/codegraph/upgrade.go`, migration 00036):
   - **Input:** a repository graph, the dependency as `ecosystem:name`,
     `to`, and optionally `from` (default: the versions the graph's
     manifests require, per use).
   - **Result:** each used symbol is `removed` (in the old version's
     graph, not the new one's), `changed` (signature or kind differs),
     `unchanged`, or `unknown` (in neither graph: reached through a type
     alias, such as protobuf's `protoimpl.DescBuilder` for
     `filedesc.Builder`, or in a package the tier did not extract; nothing
     is claimed), broken first, each with its use sites; counts of uses
     and files affected; and up to 50 other changes to the exported API
     of the packages used (added, removed, changed).
   - **Versions the tier lacks** are requested (`reference_requests`:
     dependency, version and the package directories wanted, never who
     asked), the result is `pending`, and the worker serves the request
     like a use, deleting it once served; a failed fetch's error is
     reported. A module the caller's organization lists as private is
     refused. Signatures are third-party text and the notice says so.
   - **Measured on this repository** (module cache, `TestMeasureUpgradeImpact`):
     `golang.org/x/mod` v0.42.0 to v0.43.0: 22 symbols used in 27 places,
     none changed; to v0.20.0: none of those changed, 7 other exported
     declarations of the packages used removed; `google.golang.org/protobuf`
     v1.36.12 to v1.37.0-rc.1: 15 unchanged and 10 unknown (the alias
     above; before `unknown` existed they were wrongly reported removed).
     Each comparison took under 10 ms once both versions were in the
     tier, and fetching a version from the cache under 0.6 s.
   - **Not yet:** methods called on values of dependency types are not
     uses the extractor records (as for step 5), so a removed method
     goes unseen; type aliases are not followed; tests to run are left to
     `graph_affected` on the use sites.

### Open questions for this part

- **Interfaces satisfied implicitly in Go.** A summary that invokes
  `Handler.ServeHTTP` needs to know which tenant types reach the call as
  a `Handler`. The extractor's type information is per repository, so
  the worker matches method sets against the dependency's interface. It
  may be `inferred` where a value flows through `any`.
- **Reflection and registration:** `flag`, `encoding/json`, `database/sql`
  drivers and `init()` registries. Summaries cannot see these, and they
  stay unmapped.
- **Size of the public tier:** shared by every tenant, so it grows with
  the union of their imports. The importers' retention and the
  per-package extraction keep it bounded, and it needs measuring.

## Context

A repository's graph stops at its own edge. A reconciler's calls into
controller-runtime, a driver's calls into kernel APIs, and libc calls are
dropped or left unresolved as external. Agents working on an operator or a
kernel module need exactly those links: "what does `Builder.Complete` do",
"which exported kernel symbols does this driver use, and did they change in
6.18".

The goal is to make dependency graphs available ahead of time and link
tenant code into them. Kubernetes and controller-runtime matter for
operators, and Linux and glibc for C.

## Decisions

### Two tiers, decided by licence and where the source lives

- **Public tier:** open-source projects, meaning an OSI-approved licence
  in the dataset's SPDX expression and source fetchable without
  credentials.
  - Their graphs live once per deployment in a system org, and every
    principal can read them.
  - Only a dedicated runtime role writes them.
- **Tenant tier:** everything else. That covers private libraries, forks
  with patches, internal mirrors, and versions the public catalog does not
  carry.
  - These graphs are ordinary graphs in a tenant scope, written through
    the normal ingest path with the tenant's credentials and RLS.
  - **They are extracted where the source already is,** never on the
    server. A tenant backfill is the client running headless (a CI job or
    a CronJob in the tenant's cluster), so "the server never receives
    source code" still holds for private code.
- **One pipeline for both tiers:** extract, bundle, sign, push, then
  verify, import and ingest. The project runs the producer for the public
  catalog, and a tenant runs it for its own repositories.

### Bundles are signed OCI artifacts

Still proposed: for a curated catalog and air-gapped deployments. The
accepted path fetches from registries directly.

- **Content:** a bundle is the extraction output that `Ingest` already
  accepts (the staged-ingest parts), plus a manifest. Media types:
  - `application/vnd.codeboard.graph.manifest.v1+json` for the manifest;
  - `application/vnd.codeboard.graph.part.v1+proto+zstd` for each part.
- **Manifest fields:**
  - dataset name, upstream URL, ref (tag) and commit;
  - SPDX licence;
  - `extract.Version` and the Codeboard version that produced it;
  - file, node and edge counts;
  - each part's digest.
- **Optional embedding layers.** Embeddings are the expensive part on CPU.
  A bundle may carry one layer per embedding model, named by model and
  dimensions. An importer loads only the layer matching a model it has
  registered, and otherwise lets the embedding worker compute vectors.
- **Tags:** `<upstream ref>_cb<extractor version>`, for example
  `ghcr.io/<owner>/codeboard-datasets/linux:v6.18_cb9`. OCI tags allow
  `[A-Za-z0-9_.-]`. A new extractor version republishes under a new tag,
  and importers prefer the newest extractor for a ref.
- **Signing:**
  - The public catalog is signed keylessly with Sigstore from the release
    workflow's GitHub OIDC identity. Importers pin that certificate
    identity and issuer.
  - Air-gapped deployments can pin a cosign public key instead.
  - Tenants sign their own bundles the same way and configure the
    identities their importer trusts.
- **Libraries:** `oras-go` to push and pull, and `sigstore-go` to verify.
  Both are pure Go and Apache-2.0, so the static binary is kept. The size
  they add needs measuring.
- **Reproducible by design.** Extraction is deterministic for a given
  extractor version and tree. Anyone can re-extract a tag and compare part
  digests, and the producer's CI does this for a sample of bundles.

### Producing: a daily job that publishes only on new releases

Still proposed, with the catalog. Lockfiles trigger fetches instead.

- **The producer runs daily in the project's CI** and checks each catalog
  entry for new upstream releases:
  - Go modules: the module proxy's version list.
  - Linux: tags on the kernel.org repository.
  - Others: their release tags.
- **Daily means checking daily, not re-extracting daily.** It extracts and
  publishes only when a new release appears or the extractor version
  changes. Linux mainline releases come about every nine to ten weeks, and
  stable point releases most weeks.
- **Fetching:** a shallow go-git clone of the tag, extracted with the same
  extractors as the client.

### Importing: `codeboard reference sync`

Still proposed, with the catalog. The reference worker fetches and ingests
public dependencies directly.

- **How it runs:** a CronJob, daily by default, as a new runtime role
  (`codeboard_reference`) for the public tier, or as a tenant principal
  for the tenant tier.
- **Configuration:** a catalog with OCI repositories, trusted signer
  identities, and a retention policy per dataset (for example the latest
  mainline and each LTS for Linux, and the last three minors for
  controller-runtime).
- **Each run:**
  1. List the tags in each repository.
  2. Verify the signature and the manifest digest before reading any part.
  3. Ingest through the same `codegraph.Validate` and limits as client
     ingests.
  4. Prune the versions that retention no longer keeps.
- **One graph per release**, using the existing model: repository = the
  dataset, ref = the upstream tag. `graph_diff` between two tags then shows
  how a dependency's API changed between versions.
- **Egress:** the importer needs the registry only, not GitHub or
  kernel.org.

### Links from tenant code into reference graphs

- **Edges still never cross graphs.** The `cb_code_edges_same_graph`
  trigger stays.
- **External references get their own table,** `code_external_refs`, with
  forced RLS, owned by the tenant graph. Each row holds:
  - the source node;
  - the ecosystem and package or module;
  - the version;
  - the target key;
  - the resolved reference graph and node, or null.
- **Go comes first,** because it is exact. Go extractors currently drop
  calls to packages outside the corpus. They would record them instead,
  with the module path and version from `go.mod`, the package path
  relative to the module, and the symbol. That maps directly onto a
  reference graph's keys (`pkg/builder::Builder.Complete`).
  - **Exact version:** `extracted`.
  - **Nearest version in the same minor:** `inferred`.
  - **Otherwise:** unresolved, and kept so that a later import can
    resolve it.
- **C is weaker:**
  - A header is not tied to a version, so the kernel version for an
    out-of-tree module comes from configuration, a `KERNELRELEASE` in the
    build, or the newest reference graph.
  - `EXPORT_SYMBOL` symbols are the targets, and other names resolve
    `inferred`.
  - glibc calls resolve against its public headers' declarations.
- **Tools:** `graph_node`, `graph_neighbors`, `graph_path` and
  `graph_query` follow external references explicitly. Results label
  them with the dataset and version, and say which tier they came from.

### Compatibility: interfaces and additive change

A dependency's interfaces are its contract with tenant code. Many
dependencies promise to change only by addition:

- Go 1 compatibility;
- semver minor and patch releases;
- protobuf wire compatibility;
- GA Kubernetes APIs;
- the versions a CRD serves.

Reference graphs can check both the contract and that promise.

- **API surface.** Each reference graph version marks its surface nodes
  with `attrs.api`:
  - exported Go identifiers in non-`internal` packages;
  - Rust `pub` items reachable from the crate root;
  - exports of the published `.d.ts` files;
  - Python names in `__all__`, or public module-level names without a
    leading underscore;
  - public Java and C# types and members, once those extractors exist;
  - proto services, messages and fields;
  - OpenAPI operations and schemas;
  - CRD schemas per served version;
  - `EXPORT_SYMBOL` kernel symbols and public libc headers.
- **Implementations, not only calls.** `code_external_refs` records a
  tenant type implementing a dependency's interface or trait, for
  example a type implementing controller-runtime's
  `reconcile.Reconciler`.
  - Go is checked exactly, from method sets against the reference
    graph's interface signature.
  - Rust `impl Trait for Type` and TypeScript `implements` are explicit.
  - An interface that gains a method breaks every implementer. Call-site
    links miss those breaks.
- **API diff between versions.** `graph_diff` over two reference graph
  versions, limited to surface nodes, classifies each change:
  - **added:** additive;
  - **removed:** breaking;
  - **signature changed:** breaking, unless the extractor can show it is
    compatible, such as a new optional field or a widened union;
  - **method added to an interface or trait:** breaking for implementers,
    additive for callers.
- **Upgrade impact.** The API diff joined against a tenant's external
  references answers questions like "what breaks if this repository moves
  controller-runtime from 0.22 to 0.23". The answer lists the call sites
  and implementations affected, by file and line. This is an MCP tool
  (`graph_upgrade_impact`, name to be settled), and `graph_report` notes
  when a newer version of a pinned dependency breaks something the
  repository uses.
- **Additivity is checked, not assumed.**
  - Each catalog entry declares its promise: `go1`, `semver`,
    `protobuf-wire`, `k8s-ga`, or `none`.
  - On import, the importer diffs the new version against the previous
    one on the same line. A breaking change in a minor or patch release
    of a `semver` dataset, a removal from a `go1` one, or a removed field
    in a served CRD version is recorded as a compatibility finding on
    the graph.
  - `graph_report` and `graph_diff` show these findings. They use the
    same store as lint and SAST findings (`code-graph-findings.md`) when
    that exists.
  - These findings report upstream's own promise breaks, so they are
    labelled as about the dependency, not the tenant.
- **Storage follows additivity.**
  - **Bundles:** a bundle's parts are split one per package (Go
    package, crate, npm subpath, kernel subdirectory). Extraction is
    deterministic, so unchanged packages produce byte-identical parts.
    OCI registries and the importer deduplicate them by digest, and the
    next release costs roughly its delta in transfer.
  - **In the database:** each version is still its own graph. Two
    alternatives are open questions: storing a version as a delta over
    its predecessor (the change log in `code_graph_changes` already
    records the delta), and nodes with version ranges.
    `code-graph-schema.md` rejected temporal validity because branches
    fork. Release lines are mostly linear, but LTS branches fork too.

## Catalog

### How entries are chosen

- **How often tenant code calls into the project.** Standard libraries
  and the main framework of each ecosystem come first.
- **Whether an extractor exists.** Go, Python, TypeScript/JavaScript,
  Rust, Swift, C and C++, SQL, Terraform, protobuf, ASN.1 and YAML exist
  today. Java and C# are planned (`extraction-coverage.md`), so their
  entries wait for those extractors.
- **Whether the licence passes the public-tier rule.**
  - **Public domain:** the rule also needs to accept public-domain
    dedications, for SQLite.
  - **Relicensed projects:** the licence is checked per version, because
    projects relicense. MediatR and AutoMapper moved to commercial
    licences in recent major versions, so only the versions before the
    change can be public.
  - **Licences in the tables** were written from memory on 2026-11-27.
    Check each against the release's own licence file.
- **Later:** the catalog can be ranked from tenants' own manifests and
  lockfiles, with the packages most depended on first.

### Where to start

1. **The Go standard library,** one graph per Go release. Every Go
   repository calls it, and Go links are exact.
2. **controller-runtime and the Kubernetes libraries.**
3. **googleapis,** because protobuf is already extracted and most
   `import "google/..."` lines point there.
4. **pgx, connect-go and OpenTelemetry Go.** This repository calls them,
   so linking can be tested on Codeboard itself.
5. **The standard libraries of Python, TypeScript and Rust,** whose
   extractors already exist.
6. **`terraform-provider-aws`,** for Terraform users.
7. **Linux and glibc,** once the licence and scale questions are settled.

### Standard libraries and runtimes

| Dataset | Tier | Licence | Why |
| --- | --- | --- | --- |
| Go standard library, per Go release | public | BSD-3-Clause | Every Go repository; exact links |
| CPython standard library | public | PSF-2.0 | Every Python repository |
| TypeScript `lib.*.d.ts`, `@types/node` | public | Apache-2.0, MIT | Every TypeScript and Node repository |
| Rust `std`, `core`, `alloc` | public | MIT OR Apache-2.0 | Every Rust repository |
| swift-foundation, swift-corelibs | public | Apache-2.0 | Swift on Linux. Apple's SDK frameworks are not open source |
| OpenJDK class library (`java.base` and friends) | public, after Java | GPL-2.0 WITH Classpath-exception-2.0 | Every Java repository. It raises the same distribution question as Linux |
| .NET base class library (`dotnet/runtime`) | public, after C# | MIT | Every C# repository |

### Go

| Dataset | Tier | Licence | Why |
| --- | --- | --- | --- |
| `sigs.k8s.io/controller-runtime`, `k8s.io/apimachinery`, `k8s.io/client-go`, `k8s.io/api` | public | Apache-2.0 | What every operator calls |
| `sigs.k8s.io/controller-tools` | public | Apache-2.0 | Markers and CRD generation; ties into the CRD plan |
| `sigs.k8s.io/kubebuilder` | public, later | Apache-2.0 | Mostly scaffolding; less linked than the libraries it generates code for |
| `grpc-go`, `connectrpc/connect-go`, `protobuf-go` | public | Apache-2.0, Apache-2.0, BSD-3-Clause | RPC on the Go side of protobuf graphs |
| `jackc/pgx` | public | MIT | PostgreSQL access; links into sqlc-generated code |
| OpenTelemetry Go, `prometheus/client_golang` | public | Apache-2.0 | Observability calls everywhere |
| `chi`, `echo`, `gin`, `cobra`, `viper` | public | MIT, MIT, MIT, Apache-2.0, MIT | HTTP routers and CLIs |
| `aws-sdk-go-v2` and the GCP and Azure Go SDKs | public | Apache-2.0, Apache-2.0, MIT | Very large; split into one dataset per service |
| Codeboard's own dependencies: go-git, wazero, goldmark, protocompile, `hashicorp/hcl` | public | Apache-2.0, Apache-2.0, MIT, Apache-2.0, MPL-2.0 | Dogfood: test linking on this repository |

### Python

The Python extractor exists. Packages are fetched as the sdist (or
wheel) a lockfile pins, from PyPI.

| Dataset | Tier | Licence | Why |
| --- | --- | --- | --- |
| `requests`, `httpx`, `urllib3` | public | Apache-2.0, BSD-3-Clause, MIT | HTTP clients |
| FastAPI, Starlette, Pydantic | public | MIT, BSD-3-Clause, MIT | The common API stack. pydantic-core is Rust, so it is a second dataset |
| Django, Flask (with Werkzeug and Jinja2) | public | BSD-3-Clause | Web frameworks |
| SQLAlchemy, `psycopg` | public | MIT, LGPL-3.0 | Database access; links to the SQL extractor's tables |
| `pytest`, `click`, `typer`, Celery | public | MIT, BSD-3-Clause, MIT, BSD-3-Clause | Tests, CLIs and task queues |
| NumPy, pandas, scikit-learn | public | BSD-3-Clause | Data work. Large, with C and Cython parts the Python extractor does not see |
| PyTorch, `transformers` | public, later | BSD-3-Clause, Apache-2.0 | Very large. PyTorch's Python API is mostly bindings to C++ |
| `boto3` / `botocore` | public, special | Apache-2.0 | Client methods are generated at run time from JSON service models, so static extraction finds almost nothing. It needs an extractor for the models (see Open questions) |
| `kubernetes` (Python client), `kopf` | public | Apache-2.0, MIT | Kubernetes clients and operators in Python |
| `anthropic`, `openai` SDKs | public | MIT | LLM application code |

### Rust

The Rust extractor exists. Crates are fetched from crates.io at the
version `Cargo.lock` pins.

| Dataset | Tier | Licence | Why |
| --- | --- | --- | --- |
| `tokio`, `futures`, `hyper`, `tower`, `axum`, `reqwest` | public | MIT (and MIT OR Apache-2.0) | The async and HTTP stack |
| `serde`, `serde_json` | public | MIT OR Apache-2.0 | Nearly every crate. Derived impls are macro output that the extractor does not expand |
| `clap`, `tracing`, `anyhow`, `thiserror` | public | MIT OR Apache-2.0 (tracing: MIT) | CLIs, logging and errors |
| `sqlx`, `diesel` | public | MIT OR Apache-2.0 | Database access |
| `tonic`, `prost` | public | MIT, Apache-2.0 | gRPC; pairs with protobuf graphs |
| `rustls` | public | Apache-2.0 OR ISC OR MIT | TLS |
| `kube` (kube-rs) | public | Apache-2.0 | Kubernetes operators in Rust; pairs with the CRD plan |
| `wasmtime` | public, later | Apache-2.0 WITH LLVM-exception | Large; for WebAssembly hosts |
| `aws-sdk-rust` | public, later | Apache-2.0 | Generated, very large; split by service |

### Java (after the Java extractor)

Artifacts are fetched from Maven Central as the `-sources.jar` that
matches the resolved version.

| Dataset | Tier | Licence | Why |
| --- | --- | --- | --- |
| Spring Framework, Spring Boot | public | Apache-2.0 | The most called Java framework |
| Jakarta EE APIs | public | EPL-2.0 (some GPL-2.0 WITH Classpath-exception-2.0) | Servlet, JPA, CDI and the other APIs |
| Guava, Jackson, Netty | public | Apache-2.0 | Core libraries |
| Hibernate ORM | public | Check per version: LGPL-2.1, Apache-2.0 in recent releases | JPA implementation |
| JUnit 5, Mockito | public | EPL-2.0, MIT | Tests |
| SLF4J, Logback | public | MIT, EPL-1.0 OR LGPL-2.1 | Logging |
| `grpc-java`, Kafka clients | public | Apache-2.0 | RPC and messaging |
| fabric8 `kubernetes-client`, Java Operator SDK | public | Apache-2.0 | Kubernetes operators in Java |
| Quarkus, Micronaut | public, later | Apache-2.0 | Alternative frameworks |
| AWS SDK for Java v2 | public, later | Apache-2.0 | Generated, very large; split by service |

### C# (after the C# extractor)

NuGet packages hold compiled assemblies, not source. So C# datasets are
extracted from the source repository at the tag that matches the package
version (SourceLink metadata names the commit).

| Dataset | Tier | Licence | Why |
| --- | --- | --- | --- |
| ASP.NET Core (`dotnet/aspnetcore`) | public | MIT | Web applications |
| Entity Framework Core | public | MIT | Data access; links to SQL tables |
| Newtonsoft.Json | public | MIT | Still very widely used beside `System.Text.Json` |
| Serilog, Polly, Dapper | public | Apache-2.0, BSD-3-Clause, Apache-2.0 | Logging, resilience and data access |
| xUnit, NUnit | public | Apache-2.0, MIT | Tests |
| `grpc-dotnet`, `KubernetesClient`, KubeOps | public | Apache-2.0 | RPC, Kubernetes clients and operators in C# |
| MediatR, AutoMapper | public up to their licence change only | Apache-2.0 for older versions | Later versions are commercial, so those go in the tenant tier |
| Orleans, Avalonia | public, later | MIT | Actor framework and UI |

### TypeScript and JavaScript

The TypeScript extractor exists. Most npm packages ship compiled
JavaScript with `.d.ts` declarations. The published `.d.ts` files at the
locked version are the API contract, so they are extracted from the
package tarball. The source repository at the matching tag is extracted
too, when calls need to resolve into the implementation. Packages
without their own types use DefinitelyTyped.

| Dataset | Tier | Licence | Why |
| --- | --- | --- | --- |
| React (with `@types/react`), Next.js | public | MIT | Front ends |
| Vue, Angular | public | MIT | Front ends. Vue pairs with the Vue extraction plan |
| Express, Fastify, NestJS | public | MIT | Servers |
| Prisma, Drizzle, TypeORM | public | Apache-2.0, Apache-2.0, MIT | Data access. Prisma's client is generated from the tenant's `schema.prisma`, so the link goes through that schema (see Open questions) |
| `zod`, `axios`, tRPC, RxJS, lodash | public | MIT, MIT, MIT, Apache-2.0, MIT | Very common libraries |
| AWS SDK for JavaScript v3 | public, later | Apache-2.0 | One package per service, so one dataset per client |
| `@kubernetes/client-node` | public | Apache-2.0 | Kubernetes clients in TypeScript |
| Playwright, Vitest, Jest | public | Apache-2.0, MIT, MIT | Tests. This repository uses Playwright |

### Operators and the cloud-native control plane

These pair with the CRD, Helm and Rego plans in `extraction-coverage.md`:
custom resources link to CRDs, CRDs link to their Go types, and Helm
releases link to charts.

| Dataset | Tier | Licence | Why |
| --- | --- | --- | --- |
| cert-manager, prometheus-operator, Gateway API, KEDA | public | Apache-2.0 | CRDs and Go types that tenant manifests use |
| Istio, Envoy Gateway | public | Apache-2.0 | Service mesh and gateway CRDs |
| Argo CD, Argo Rollouts, Flux | public | Apache-2.0 | GitOps CRDs; Argo and Flux path links |
| Crossplane, Cluster API (and providers) | public | Apache-2.0 | Infrastructure CRDs |
| Upstream Helm charts of the projects above | public | Apache-2.0 | `helm_release`, kustomize `helmCharts` and chart dependencies |
| OPA Gatekeeper library, Kyverno policies | public | Apache-2.0 | Policy libraries; pair with Rego |

### Schemas and specifications

| Dataset | Tier | Licence | Why |
| --- | --- | --- | --- |
| googleapis (`google/api`, `google/rpc`, well-known types) | public | Apache-2.0 | Most third-party `.proto` imports |
| Kubernetes OpenAPI | public | Apache-2.0 | API clients and CRDs |
| GitHub REST (`github/rest-api-description`), Stripe | public | MIT | Link API clients to operations |
| Terraform providers: `aws`, `google`, `azurerm`, `kubernetes`, `helm` | public | MPL-2.0 | Link tenant `.tf` resources to their schemas and docs. Terraform core is BSL and excluded; OpenTofu (MPL-2.0) is not |
| PKIX and CMS ASN.1 modules (RFC 5912 and related) | public | BSD-2-Clause code components under the IETF Trust's licence | Exercises the ASN.1 extractor. 3GPP specifications are restricted and go in the tenant tier |
| OpenTelemetry semantic conventions | public | Apache-2.0 | Link attribute names in code to definitions |

### C and systems

| Dataset | Tier | Licence | Why |
| --- | --- | --- | --- |
| Linux (latest mainline, current LTS releases) | public | GPL-2.0 WITH Linux-syscall-note | Kernel modules and drivers; pairs with the C extractor and the planned Kconfig and Kbuild links |
| glibc | public | LGPL-2.1-or-later | libc calls from C |
| musl | public | MIT | A smaller, cleaner libc |
| OpenSSL 3, BoringSSL | public | Apache-2.0; ISC and OpenSSL | TLS and crypto calls from C, and from Go through cgo |
| libcurl, zlib | public | curl, Zlib | Small and everywhere |
| SQLite | public, after the rule accepts public domain | public domain | Embedded databases |
| PostgreSQL | public | PostgreSQL | Extension APIs and SQL functions; links to SQL nodes |
| Zephyr, U-Boot | public | Apache-2.0, GPL-2.0-or-later | The other large Kconfig users |
| LLVM/Clang | public, later | Apache-2.0 WITH LLVM-exception | Large; for compiler work |
| gcc | not planned | GPL-3.0-or-later | Large, macro-heavy and generated, and useful mainly to gcc's own developers |
| Elastic, Redis 7.4 and later, MongoDB, Terraform core, Vault | tenant only | SSPL, BSL and other source-available licences | Fail the OSI rule; available through in-tenant backfill |

### Fetching and linking per ecosystem

| Ecosystem | Version source | Fetched from | Import to package |
| --- | --- | --- | --- |
| Go | `go.mod`, `go.sum` | Module proxy zip | Exact: import path within module path |
| Python | `uv.lock`, `poetry.lock`, `requirements*.txt` pins, `pyproject.toml` | PyPI sdist, or wheel for pure-Python packages | Import names to distributions through the wheel's `top_level.txt` and `RECORD`. Namespace packages may map to several |
| TypeScript/JavaScript | `package-lock.json`, `pnpm-lock.yaml`, `yarn.lock` | npm tarball (`.d.ts`), source repository at the tag | Exact: package name, then the `exports` subpath |
| Rust | `Cargo.lock` | crates.io crate archive | Exact: crate name, with renames from `Cargo.toml` |
| Java | `pom.xml`, Gradle lockfiles | Maven Central `-sources.jar` | Package to artifact by an index of the catalog's artifacts. Split packages are `ambiguous` |
| C# | `packages.lock.json`, `PackageReference` | Source repository at the SourceLink commit | Namespace to assembly by an index. Shared namespaces are `ambiguous` |
| C | Configuration, `KERNELRELEASE` | Upstream release tarball or tag | `EXPORT_SYMBOL` and public headers; `inferred` otherwise |

- **Exact ecosystems come first:** Go, Rust and TypeScript links are
  `extracted`. Python's are `extracted` when the import maps to exactly
  one distribution. Java and C# are `inferred` unless the index is
  unambiguous.
- **Registry archives over git tags.** Where a registry holds source,
  its archive is what the lockfile resolves to, so the reference graph
  matches the code that runs. A git tag can differ from what was
  published.

## Security

- **Public-tier reads are an RLS change.**
  - Reading graph rows today requires access to their scope. The public
    tier adds read-only visibility of the system org's scopes for every
    authenticated principal. An unset principal still sees nothing.
  - Only `codeboard_reference` writes there. Nothing in a tenant scope
    may reference a public row except through `code_external_refs`, and
    nothing public may reference a tenant row.
  - Adversarial tests in `integration/security/` cover writes, deletes,
    cross-tier edges, and whether public rows can be used to infer tenant
    data.
- **Bundles are untrusted input,** even when they are signed. A signature
  says who built a bundle, not that its contents are safe. Parts go
  through the same validation and limits as any ingest.
- **Third-party text.** Doc comments and summaries in public graphs come
  from upstream authors. MCP results mark them as third-party data, like
  memories, because a crafted doc comment is a prompt-injection channel.
- **Rollback.** The importer refuses a bundle whose extractor version is
  older than one already imported for the same ref, and records every
  imported digest.

## Open questions

- **Licences of published bundles.** Names, signatures and doc comments
  from GPL code (Linux, glibc) are derived data. A deployment extracting
  for itself is like a code-search site, but the project publishing
  bundles is distribution. This needs a proper legal check before the
  catalog publishes GPL datasets. Until then, the producer can run inside
  a deployment as an alternative to the published bundle.
- **Scale.**
  - Linux is likely millions of nodes and over ten million edges. It may
    exceed `codegraph.MaxFiles` and the staged-ingest limits (1 GiB, 1000
    parts), which the reference role may need raised.
  - It also enlarges the single pgGraph graph for every tenant.
    `code-graph-schema.md` names that as the point to reconsider one
    pgGraph graph per tenant; the public tier may warrant its own.
- **Embedding scope.** Embedding every kernel symbol is costly. Exported
  symbols only, or opt-in per dataset, may be the right default.
- **`k8s.io/kubernetes`** may need splitting per staging repository: the
  Go extractor type-checks a repository at once, and memory grows with it.
- **APIs defined outside code.**
  - botocore builds clients from JSON service models.
  - Prisma generates its client from each tenant's `schema.prisma`.
  - Rust derives and attribute macros (`serde`, `tokio::main`) produce
    code the extractor never sees.

  Each needs either a model extractor (botocore's JSON models, Prisma
  schemas) or links from the macro or schema to its runtime library,
  rather than to generated code.
- **Per-service datasets for cloud SDKs** (AWS, GCP and Azure, in every
  language). Split them per service and import on demand, from the
  services a tenant's lockfile actually uses.
- **Version storage in the database.** Choose between full graphs per
  version, deltas over the previous version, and version ranges on
  nodes. Measure on consecutive Linux and controller-runtime releases
  first: the part-level deduplication shows how additive each line
  really is.
- **Compatible signature changes.** Rules per language for changes that
  look breaking but are not, such as Go adding a variadic parameter to a
  function (source compatible for callers, breaking for function values),
  TypeScript optional members, and protobuf field additions. Start
  conservative: classify a change as breaking unless a rule says
  otherwise.
- **Out-of-date reference graphs** when a tenant pins a version the
  catalog never published: request a backfill, or resolve to the nearest
  version, `inferred`.
