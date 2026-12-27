# Decision: vulnerability advisories on dependency nodes, and reachability

Status: accepted and built, 2026-11-29, with one change from the proposal:
matches are computed when asked, not stored (see "Built" at the end).
Extended the same day to paths through other dependencies ("Through other
dependencies"). It
builds on `package-manifests.md` (dependency nodes and their `locked`
versions), `reference-graphs.md` (dependency graphs, external references,
through edges) and `pr-impact.md` (`graph_affected`).

## Context

Codeboard already holds the two halves of "does this CVE reach our code":

- **What we pin.** One `dependency` node per ecosystem and name, with the
  versions the lockfiles pin in `attrs.locked` (`package-manifests.md`).
- **How our code reaches into it.** External references in
  `code_external_refs` record each call and type use of a dependency's
  package, with the target key and version, resolved by the worker into the
  dependency's own graph. Through edges carry callbacks we hand to a
  dependency back to where it runs them (`reference-graphs.md`).

What is missing is the advisories. Without them, a CVE question has to be
answered by hand: find the package, read the advisory, then run
`graph_affected` from the symbol it names. `gopls`' `go_vulncheck` answers
it for one Go checkout on one machine. It does not cover Rust, Maven or
NuGet, and it does not cover every repository a team has. Nor does it
reach the portal or `graph_affected`.

The design goal is the same as for search (`code-search-fusion.md`): no
LLM. An advisory names packages, version ranges and often symbols, and the
graph names the same things, so the match can be exact.

## Proposal

### Source: OSV, fetched by the server

- **OSV** (osv.dev) is the format and the feed. It merges the GitHub
  Advisory Database, the Go vulnerability database, RustSec and others,
  under one schema with per-ecosystem names that match our dependency keys:
  Go module paths, crates.io names, Maven `groupId:artifactId`, NuGet ids.
- **Bulk download, not per-query lookups.** Each ecosystem has a zip of all
  its records (`https://osv-vulnerabilities.storage.googleapis.com/<ecosystem>/all.zip`).
  A daily job fetches the zip for each ecosystem we extract, and only when
  it has changed (ETag). Lookups per package would send our dependency
  list to a third party, and that list says what a tenant runs.
  A bulk download only says that we use OSV.
- **Public data only, so the server fetches it.** This is the same rule
  that decides who fetches public dependencies (`reference-graphs.md`).
  Air-gapped installs import the same zips with
  `codeboard advisories import <zip>`.
- **Untrusted input.** The zip is an archive from the network, so the
  rules from `reference-graphs.md` "Untrusted archives" apply: size and
  entry limits, no paths taken from it. Each record must validate against
  the OSV schema or it is skipped and counted. Summaries and details are
  third-party text and get the same notice as dependency doc comments.

### Storage: advisories are global, matches are per graph

- **`advisories`**: one row per OSV id and modified time, with aliases (CVE
  and GHSA ids), summary, severity (CVSS vector as given, no score
  recomputed), published and withdrawn times, and the raw JSON. It holds no
  tenant data, so it is global like `embedding_models`, readable by every
  runtime role, and written only by the import job.
- **`advisory_affected`**: one row per affected package and range:
  ecosystem, name, introduced/fixed/last-affected versions (OSV `ranges`)
  or the explicit `versions` list, plus the affected symbols when the
  record names them. Go records name them in
  `ecosystem_specific.imports[].symbols`, RustSec ones in
  `affects.functions`. Most GHSA records name none.
- **`code_advisory_matches`** (tenant table, forced RLS like every
  `code_*` table): graph, dependency node, advisory id, the matched locked
  version, and the level reached (below). It is derived, so it is
  recomputed rather than migrated. A new graph version or a new advisory
  import enqueues a match job through the outbox, the same way
  `embed_code` jobs are enqueued.

### Matching: three levels, each exact

1. **Pinned.** A dependency node's `locked` version falls in an affected
   range. Version comparison is per ecosystem: Go semver with
   `+incompatible` and pseudo-versions, Cargo semver, Maven's
   `ComparableVersion` ordering, NuGet's normalized versions. A version we
   cannot parse is reported as `unparsed`, never guessed. This level needs
   no code graph, only the manifests.
   Maven artifacts whose version a BOM or an external parent manages are
   matched at the version `reference_maven_boms` gives
   (`package-manifests.md`, "BOMs and parents"), labelled as managed.
2. **Imported.** Some tenant file has an external reference into an
   affected package (`code_external_refs`, by ecosystem and package), not
   just a lockfile entry for it. This separates "in `go.sum` because of a
   transitive requirement" from "our code imports it".
   For Java and Kotlin the import names a package, not the artifact, so
   this level is `inferred` there, and an `ambiguous` import edge (two
   artifacts sharing a package root) counts for each artifact, labelled
   as such (`package-manifests.md`, "Code to dependency").
3. **Reachable.** The advisory names symbols, and a resolved external
   reference targets one of them, or targets a node in the dependency's
   graph from which one of them is reachable over `calls` edges within
   that graph. The answer comes with the shortest path, from the tenant
   function through the dependency to the vulnerable symbol
   (`code-graph-paths.md`). Through edges count, so a callback we hand to
   a vulnerable router counts as a path.

A match states the level it reached, and why it went no further, for
example "the advisory names no symbols" or "no reference graph for this
version". It is never upgraded to "reachable" by name similarity or by
embeddings. Level 3 is a static over-approximation of calls, the same
precision `graph_affected` has: interface dispatch and reflection are
followed only as the extractor's edges are, so `inferred` edges in a path
are labelled as such.

### Tools

- **`graph_advisories`** (MCP, portal page): the scope's matches, worst
  level and severity first. Filters: advisory or CVE id, dependency,
  minimum level. Each row has the dependency and version, the fixed
  version, and for level 3 the tenant functions that reach the symbol, as
  `graph_affected` keys.
- **`graph_node`** on a dependency node lists its advisories, and
  `graph_affected` on a vulnerable symbol in a dependency graph lists the
  tenant code that reaches it, which `reference-graphs.md` already plans as
  "traversal across the link from tenant code into the dependency".
- **Upgrade assessment** (commit 2cb08d3) can then say whether an upgrade
  fixes an advisory the scope matches at level 2 or 3.

### Licences (smaller, separate)

The same pipeline can carry licences. The registry's declared SPDX
expression would be stored per locked version, from the crates.io, Maven
Central or NuGet metadata the reference worker already fetches, and from
the module's LICENSE file in the Go module zip, using the licence classification
the reference tier's two tiers need (`reference-graphs.md`). Policy ("no
AGPL in this scope") would be a query over dependency nodes with
`direct` and `scope` attrs, with no traversal needed. It is listed here so the
two share their storage decisions, but it can ship on its own.

## Open questions

- **Which version a use reached** when a node locks two (`syn` 1 and 2).
  External references carry the version from the dependency node. With
  two versions locked, level 3 is reported for each version the reference
  could mean, and the match says it is ambiguous.
- **Withdrawn and modified advisories** replace their rows by modified
  time. Should a match that disappears raise a signal (`codeboard-architecture.md`, Signals)
  or only change the page?
- **Severity.** OSV gives CVSS vectors and, for some ecosystems, a
  database-specific severity. We could compute a CVSS score or show the
  vector as given. Leaning: show the vector and sort by the database's own
  severity label where present.
- **Private registries** have no OSV data. A tenant-supplied advisory feed
  in OSV format would use the same tables with a scope column, but that is
  not planned.

## Alternatives considered

- **Running govulncheck (or `cargo audit`) on the client.** That is exact
  for one ecosystem in one checkout, but it needs the toolchain on every
  client and puts the answer on one machine, and it covers one ecosystem
  per tool. The graph already has the edges these tools compute.
- **Per-package OSV API queries.** They avoid the bulk download, but
  disclose each tenant's dependency list to a third party. Rejected.
- **Matching advisory text to code by embeddings.** It is not exact, and an
  advisory that names no symbols is better reported as level 2 than given
  a guessed level 3.

## Built

2026-11-29. Code: `internal/advisory` (OSV parsing, ranges, version order),
`internal/reference/advisories.go` (download and import),
`internal/codegraph/advisories.go` (matching), the `graph_advisories` MCP
tool, migration 00043.

- **Import.** The reference worker checks one ecosystem per pass, once a
  day each, with the stored ETag (`If-None-Match`), streams the zip to a
  temporary file of at most 2 GiB, and reads it entry by entry: only
  `.json` entries of at most 4 MB, at most 2,000,000. A record replaces the
  stored one only when its `modified` is newer, with its affected packages.
  Records that do not validate are skipped and counted. Affected packages
  of other ecosystems (Debian, ...) and Go's `stdlib` and `toolchain` are
  dropped. `CODEBOARD_ADVISORIES` (`off`, or a list of `go,cargo,npm,pypi,maven,nuget`;
  default all) and `CODEBOARD_ADVISORIES_URL` (a mirror of the bucket)
  configure it. `codeboard reference advisories import -ecosystem eco file.zip`
  imports downloaded zips for air-gapped installs, and `... fetch eco` runs
  the download now.
- **Storage.** `advisories` (id, modified, published, withdrawn, aliases,
  summary, details, the severity entries as given, the database's own
  severity label, the raw record) and `advisory_affected` (ecosystem,
  package as dependency nodes name it, ranges, listed versions, symbols)
  are public, like `reference_fetches`: the reference role writes them, and
  every authenticated principal reads them (`integration/security/advisories_test.go`).
  `advisory_sources` keeps each download's ETag and last import.
- **Versions** compare per ecosystem (`advisory.Compare`): Go, Cargo and npm
  by semver (`golang.org/x/mod/semver`, pseudo-versions included), PyPI by
  PEP 440 (epochs, pre, post, dev and local releases), Maven by a port of
  `ComparableVersion` (qualifier order alpha < beta < milestone < rc <
  snapshot < release < sp, trailing nulls dropped, `1.0 == 1.0.0`), NuGet
  by four-part versions with SemVer 2 pre-releases. A version that does
  not parse makes the match `unparsed`, reported, never guessed.
- **Which versions.** Go: the version `go.mod` requires (go.sum also keeps
  versions no longer used); others: the locked versions, else the versions
  the graph's uses carry (a BOM's managed version, a Gradle declaration),
  else an exact declared one. Each match says which (`version_from`).
- **Matching is computed when read,** not stored in `code_advisory_matches`
  as proposed: a graph has at most a few hundred dependency nodes, so the
  match is one indexed query for their advisories, an aggregate of the
  graph's external references, and an aggregate of the imports into the
  dependency nodes. That needs no tenant table, no recompute job after each
  ingest or import, and is never stale. Measured on this repository: 497
  dependency nodes checked against the 9,869 Go records in 63 ms.
- **Levels.** Pinned: a version is in an affected range. Imported: code
  (a file of a code language, not a manifest) imports the dependency node,
  or the graph has external references to it. Reachable: the advisory names
  symbols, the dependency's graph for that version has some, and a use
  resolves to one or to a node that reaches one over `calls` and
  `references` within the dependency's graph, at most 8 steps (a recursive
  query, at most 50,000 nodes). The reaching uses come back as graph keys,
  each with the dependency node it resolves to and whether that is the
  vulnerable symbol itself. Each match below reachable says why.
- **Symbols** come from Go records (`ecosystem_specific.imports`, as
  `dir::Symbol`, the dependency graph's keys) and RustSec ones
  (`affects.functions`, matched against qualified names). Go reference
  graphs hold only the packages uses name, so when the vulnerable package
  is not among them the match asks the reference worker for it (a
  `reference_requests` row, as upgrade impact does) and says `pending`;
  the next pass extracts it.
- **Measured** (live, 2026-11-29). OSV's Go zip (13 MB, 9,869 records, 1,061
  affected packages naming symbols), Maven (7,268), PyPI (27,087) and
  crates.io (3,244, 350 naming symbols) parse with nothing skipped; the Go
  zip imports in 2.9 s. On this repository at 4e89a4c: three GHSAs on
  go-jose v4.1.4 (imported; they name no symbols), one on chi v5.3.2, and
  GO-2026-5932 (x/crypto v0.58.0), GO-2026-6860 and GO-2026-6866 (x/net
  v0.61.0), pinned: no code here imports those modules. `govulncheck`
  (gopls) reports the same three GO records; the GHSAs are OSV's GitHub
  records for Go, which vuln.go.dev does not carry.
- **Portal:** the Advisories page (`web-ui.md`, "Graph outputs"), over
  `GET /graph/advisories`.
- **Through other dependencies:** see the next section.
- **Not built:** advisories on `graph_node` of a dependency node, signals for new matches, licence policy, and private advisory feeds. Licences themselves are read and stored (Hagane's docs/design/sbom.md, decision 7).
  Rust symbols match qualified names only, not the re-exported paths
  RustSec often gives.

## Through other dependencies

2026-11-29. As first built, level 3 needed a use by the graph's own code
of the vulnerable dependency, so a module only another dependency calls
stopped at pinned with "a lockfile or manifest entry only". On
voucher-operator, all five x/net HTTP/2 advisories (GO-2026-6603, -6610,
-6611, -6612, -6617, x/net below v0.60.0) were pinned that way. With
x/net held at v0.59.0, `govulncheck` (`make vulncheck`) reports all five
as called, along

```
main (cmd/main.go:201) → controller-runtime manager.New → client-go rest.HTTPClientFor
  → client-go transport.New → apimachinery util/net.SetTransportDefaults
  → configureHTTP2Transport → x/net/http2.ConfigureTransports
```

while it finds the gRPC, OpenTelemetry, cel-go, x/mod, x/text and
x/net/html matches not called. Three changes close the gap.

- **Dependency graphs keep their own uses.** The reference worker
  extracted a Go module with the Go extractor alone, so go.mod gave no
  dependency nodes and the linker dropped every use of another module. It
  now reads go.mod with the manifest extractor too, and a dependency graph
  records its external references as a tenant's does, each at the version
  its go.mod requires. A module is also extracted with the packages of
  the module that the requested ones import, directly or not (at most
  400), so a walk can follow `rest` into `transport` within client-go.
  Extractor `codeboard/102`, so existing graphs are extracted again.
- **Fetched at the tenant's versions.** A dependency's go.mod asks for the
  minimum version; the build that uses it selects its own (MVS), and the
  advisory is about that one. `cb_reference_wanted_go_via()` (migration
  00045) starts from the reference graphs tenants' uses resolve into and
  adds, for each graph reached, the packages its uses name at the reaching
  tenant graph's required version, until nothing new is reached; it lists
  the package directories not yet in that version's graph. Each worker
  pass goes one dependency further. `cb_reference_wanted_go()` stops
  wanting the tier's own uses at their go.mod versions, which no build
  need use.
- **The walk.** When the graph's own uses do not reach the vulnerable
  symbols (or it has none, as for a `// indirect` requirement), the match
  walks back from the nodes of the vulnerable version's graph that reach
  them: to the uses, in the graphs of the versions the graph's other
  dependencies are at, whose target keys are those nodes; then to the nodes
  of those graphs that reach the uses; and so on, at most 6 dependencies,
  each visited once, at the fewest hops. When a use by the graph's code
  resolves to one, the match is reachable, with those uses and `via`: the
  dependencies the path goes through, from the one the code uses towards
  the vulnerable one. A hop is `extracted` when the dependency's uses were
  extracted against the version the graph is at and `inferred` when
  against another version (its go.mod's minimum), matched by key at the
  graph's version: an API that moved between the two would be missed or,
  rarely, matched to a namesake. Matches with no path say how many
  dependency graphs the walk searched.

### Every ecosystem

The same day, for Rust, npm (JavaScript and TypeScript), PyPI, Maven
(Java and Kotlin) and NuGet (C#). Their fetchers had the same gap as Go's:
each ran its language's extractor alone, so no dependency graph kept a use
of another package.

- **Manifests read with the code.** Cargo: the crate's `Cargo.toml`, with
  the manifest extractor. npm: `package.json`, with jsondoc; the entry
  points' re-exports go on its file node. PyPI: a wheel or sdist states
  its requirements only in `*.dist-info/METADATA` or `PKG-INFO`, so its
  `Requires-Dist` headers become a `requirements.txt`, without extras'
  and with markers dropped. Maven: a sources jar has no POM, so the `.pom`
  published beside it is fetched, checked by the strongest checksum file
  as the jar is, and read with xmldoc. NuGet: the nuspec's dependencies,
  in any target framework's group, become a root `<id>.nuspec.csproj` of
  PackageReferences, which covers every file kept.
- **C# names imported by namespace.** C# external references were only
  `using static` and alias directives, so `using Tiny.Text;` then
  `Escaper.Escape()` gave an import of the package and no use, for
  tenants as for dependencies. A capitalized name the corpus does not
  declare is now a use in each namespace the file imports whole
  (`Tiny.Text.Escaper.Escape`). Only the one the package declares
  resolves, and C# rejects a name two imported namespaces both declare.
- **Fetched at tenants' versions.** `cb_reference_wanted_via(eco)`
  (migration 00045) is the path ecosystems' counterpart of the Go one:
  from the graphs tenants' uses resolve into, the package versions their
  uses name, at the versions the reaching tenant graph is at (its
  lockfiles' locked versions, else an exact declared one), not yet in the
  tier. `cb_reference_wanted(eco)` stops wanting the tier's own uses.
- **Matched by path.** A dependency's use of the next package resolves
  through that package's graph index (`PathEcosystems`, moved from the
  reference worker to `codegraph/pathindex.go`), as the worker resolves
  tenants' uses: Rust paths and re-exports, npm entry points, Python
  dotted names and `__init__` re-exports, Java and C# qualified names.
- **Without symbols.** Only Go and RustSec records name vulnerable
  symbols. For the others, and when the vulnerable version's graph lacks
  the symbols, the walk asks only whether the graph's code uses the
  dependency through others, starting from every use of the package. A
  path makes a pinned match `imported`, with `via` and the reaching uses,
  and why it is not reachable ("the advisory names no vulnerable
  symbols"). So of two packages only a dependency requires, the one whose
  used code calls it is imported and the other stays pinned.

Tests: `integration/advisories_test.go` (Go) and `advisories_via_test.go`
(a crate, an npm package, a PyPI distribution, a Maven artifact and a
NuGet package, each through a middle one).

Limits: method calls on values of dependency types are not external
references in Go, Java or C# (`reference-graphs.md`), so a path that
enters a dependency only through a method on a returned value is not
found. Interface dispatch inside a dependency is followed only where the
extractor made `calls` or `references` edges. A Maven build without a
Gradle lockfile has dependency nodes only for the artifacts its POMs
declare, so a transitive artifact it never declares is not matched at
all. Kotlin is fetched and resolved as Java is and has no test of its own.
