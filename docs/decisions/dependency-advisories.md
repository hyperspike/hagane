# Decision: vulnerability advisories on dependency nodes, and reachability

Status: proposed, 2026-11-28. Nothing is built. It builds on
`package-manifests.md` (dependency nodes and their `locked` versions),
`reference-graphs.md` (dependency graphs, external references, through
edges) and `pr-impact.md` (`graph_affected`).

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
