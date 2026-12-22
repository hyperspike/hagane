# Decision: package manifests and dependency nodes

Status: accepted, 2026-11-27. Code: `internal/extract/dependencies.go`
(nodes, linking), `internal/extract/manifest` (go.mod, go.work, go.sum,
Cargo.toml, Cargo.lock, NuGet `packages.lock.json`, and Gradle builds and
version catalogs in `gradle.go`),
`internal/extract/xmldoc/maven.go` and `msbuild.go` (pom.xml, MSBuild
projects and `.props`), the Go and Rust extractors (code to dependency),
and `internal/codegraph` (analytics leave dependency nodes out).

## Context

Before this, no dependency had a node. Imports of packages outside the
corpus were dropped, so `graph_affected` could not answer "what does
upgrading X touch" or "what pulls in X", and nothing recorded which
versions a repository pins. Reference graphs (`reference-graphs.md`,
section "Accepted: fetch what lockfiles pin, and map through it") build
on these nodes: the reference worker fetches the versions they pin, by
their checksum and registry attrs.

## Decisions

### Dependency nodes

- **One shared node per ecosystem and name,** kind `dependency`, in the
  synthetic file `.codeboard/dependencies` (`extract.DependencyPath`),
  like metrics and environment variables. Keys:
  `dep:go:github.com/spf13/cobra`, `dep:cargo:serde`,
  `dep:maven:org.slf4j:slf4j-api`, `dep:nuget:Newtonsoft.Json`
  (`extract.DependencyKey`). The name is the registry's identity: the Go
  module path, the crate's package name (after a `package =` rename),
  Maven `groupId:artifactId`, the NuGet package id. These are the
  reference-graph keys ("import path within module path", "crate name,
  with renames from `Cargo.toml`").
  - NuGet ids are case-insensitive: spellings that differ only in case
    share one node, keyed by the spelling `packages.lock.json` resolved
    (the registry's), else a manifest's; the first by sort within each.
- **Not one node per version.** Two locked versions of one crate (`syn`
  1 and 2) are one node with both versions in its attrs. Reasons:
  - Code edges live in code files. A version key would change with every
    bump, so every file that uses the crate would change too, and an
    upgrade would read in `graph_diff` as a removed and an added
    dependency.
  - Code cannot say which version it uses; only the lockfile can, per
    crate. Name keys keep `use serde::...` exact.
  - "What pulls in X" and "what does upgrading X touch" still work by
    name. The cost is precision: with syn 1 and 2 both locked,
    `graph_affected` on `dep:cargo:syn` lists the dependents of both.
    `attrs.locked` shows the versions, so a reader can tell.
- **Created only for what a manifest or lockfile names.** An import of
  a package nothing declares (the standard library, a missing require)
  gets no node and no edge.
- **Attrs** (edges carry none, so scope lives here):
  - `ecosystem` and `name`;
  - `declared`: manifest path to the requirement as written (after
    Maven property interpolation, `""` when the manifest gives none);
  - `scope`: manifest path to the scope, when not a normal dependency:
    `dev`, `build`, `indirect` (go.mod `// indirect`), `managed` (Maven
    `<dependencyManagement>`, NuGet central `PackageVersion`), `workspace`
    (`[workspace.dependencies]`), Maven `test`, `provided`, `runtime`,
    `system` and `import`, `parent` (a `<parent>` outside the corpus,
    "BOMs and parents" below), NuGet `private` (`PrivateAssets="all"`);
  - `direct`: some manifest declares it as a normal, dev or build
    dependency. Go `indirect` requires, managed and workspace entries and
    lock-only packages are `direct: false`;
  - `locked`: the versions the lockfiles pin, sorted. Maven has no
    lockfile, so a POM's own `<dependencies>` entry with one exact
    version (not a range, `LATEST`, `RELEASE` or an uninterpolated
    property) locks it, including a version taken from a parent's
    `<dependencyManagement>`: Maven's nearest-wins mediation resolves a
    module's direct dependencies to the versions it declares. Managed
    entries and BOMs lock nothing. A Gradle `"g:a:v"` string does not
    lock, since Gradle resolves conflicts to the highest version; only
    its lockfiles do;
  - `checksums`: version to checksum, where the lockfile has one: go.sum's
    `h1:` line for the module zip (not the `/go.mod` line), Cargo.lock's
    `checksum`, NuGet's `contentHash`;
  - `registry`: `public` or `private`, from the lockfile alone, where it
    says: Cargo `public` when every locked version's `source` is the
    crates.io index, else `private`. Go, Maven and NuGet leave it unset:
    the client classifies Go with `GOPRIVATE`, `GONOPROXY` and
    `GONOSUMDB` later, and the extractor reads no environment.
  - At most 64 manifests are listed in `declared` and `scope`, and 64
    versions in `locked` (`declared_more` counts the manifests left out);
    the lists halve until the attrs fit 12 KiB, under the 16 KiB attrs
    limit that would otherwise reject the ingest.
  - The signature is the name and locked versions (`syn 1.0.109,
    2.0.60`), so `graph_diff` shows an upgrade as a changed dependency. No URL is stored: git sources and registries can carry
    credentials.

### Manifest nodes and their edges

- **Each manifest gets a node for what it declares,** in its own file,
  keyed `<manifest>::<name>`:
  - go.mod: `module` (`go.mod::vouchersecurity.com/codeboard`);
  - Cargo.toml `[package]`: `package` (`crates/cli/Cargo.toml::grep-cli`).
    A virtual workspace manifest has only its file node;
  - pom.xml: `project`, named `groupId:artifactId` (the parent's groupId
    when the POM has none);
  - MSBuild `.csproj`, `.fsproj`, `.vbproj`: `project`, named by
    `AssemblyName` or the file name.
- **Declared dependencies are `imports`** from that node (from the file
  node for `.props` files, go.work and virtual workspaces) to the
  dependency node, extracted, at the declaring line:
  - go.mod `require`, direct and indirect;
  - Cargo `[dependencies]`, `[dev-dependencies]`, `[build-dependencies]`,
    the same under `[target.'cfg(...)'.*]`, in table, inline-table and
    dotted forms. `workspace = true` takes the version and `package`
    rename from the workspace root's `[workspace.dependencies]`, whose
    entries are `imports` (scope `workspace`) from the root manifest;
  - Maven `<dependencies>` and `<dependencyManagement>` (scope
    `managed`, or `import` for a BOM). `${...}` in versions and group ids
    interpolate from `<properties>`, `project.version`,
    `project.groupId` and `project.parent.version`, through the parent
    chain inside the corpus. A missing version comes from the nearest
    `<dependencyManagement>` in that chain. What does not interpolate
    stays as written;
  - MSBuild `PackageReference` (`Include` or `Update`), with `Version`
    or `VersionOverride` as an attribute or element, else the
    `PackageVersion` of the nearest `Directory.Packages.props`.
    `GlobalPackageReference` is an import from that props file.
    `$(Name)` versions interpolate from the file's own properties.
- **Internal links instead of dependency nodes:**
  - go.mod: a `require` of a module the corpus declares, or one
    `replace`d by a local path, `imports` that module's node; go.work
    `use` directories are `imports` from the go.work file.
  - Cargo: workspace `members` (globs, minus `exclude`) are `imports`
    from the workspace manifest; `path =` dependencies `imports` the
    member's package node. A path dependency has no dependency node.
  - Maven: a dependency on a `groupId:artifactId` the corpus builds
    `imports` that project node. `<parent>` with a `relativePath`
    (default `../pom.xml`, none when empty) is `inherits` from the
    child's project to the parent's: `imports` would make every
    multi-module build an import cycle with the existing `<modules>`
    edges.
  - MSBuild: `ProjectReference` stays a file `imports`. A project also
    `imports` its nearest `Directory.Build.props` and
    `Directory.Packages.props`, which MSBuild imports implicitly.

### Gradle

Added 2026-11-29 (`internal/extract/manifest/gradle.go`), with Kotlin
(`extraction-coverage.md`). Settings and build scripts in both DSLs
(`settings.gradle.kts`, `build.gradle.kts`, `settings.gradle`,
`build.gradle`) are read by one set of rules over the text, with comments
blanked, so neither Kotlin nor Groovy is parsed. The Kotlin extractor also
parses `.kts` scripts as code; both give the file language `kotlin`, so
the two outputs merge.

- **Projects:** `include(":app", ":core:util")` (or `include ':app'`)
  in a settings file declares projects, in directories that follow their
  paths unless `project(":x").projectDir = file("dir")` moves them.
  `rootProject.name` names the root project. Each project is a `project`
  node keyed `<build script>::<path>` (`app/build.gradle.kts:::app`), in
  its build script, or in the settings file when it has none, and the
  settings file `imports` each one. A build script no settings file
  declares is a project `:` of its own.
- **Project dependencies:** a configuration (`implementation`, `api`,
  `compileOnly`, `testImplementation`, `kapt`, `classpath`, ...) of
  `project(":core")`, or of a type-safe accessor (`projects.coreUtil`),
  `imports` that project's node, extracted. Builds often declare projects
  in code (a helper that calls `include`), which no rule reads; then
  `project(":x")` links to the only undeclared build script under the
  settings root in a directory named `x`, inferred (confidence 60).
- **External dependencies** are Maven dependencies: `"group:name:version"`
  strings (a `${...}` version is left out), version catalog accessors
  (`libs.okio`, `libs.bundles.ktor`) and `kotlin("stdlib")`
  (`org.jetbrains.kotlin:kotlin-stdlib`). `platform(...)` is a BOM (scope
  `import`). Scopes: `test` for test and androidTest configurations,
  `provided` for `compileOnly` and annotation processors, `runtime` for
  `runtimeOnly`, `build` for `classpath`.
- **Version catalogs** (`gradle/*.versions.toml`): `[libraries]` entries,
  as `"g:a:v"` strings or tables with `module` or `group` and `name`, and
  a version inline or by `version.ref`, are managed dependencies of the
  catalog file. `[bundles]` expand to their libraries. Only
  `libs.versions.toml` is bound to the `libs` accessor.
- **Lockfiles** (`gradle.lockfile`, `buildscript-gradle.lockfile`,
  `settings-gradle.lockfile`, and the per-configuration
  `gradle/dependency-locks/*.lockfile` from before Gradle 6.4): each
  `group:name:version` line locks that version. Lock-only artifacts get
  nodes with `direct: false`. Gradle writes no checksums or edges there
  (`gradle/verification-metadata.xml` has the binary jars' hashes, which
  do not verify a sources jar), so there are none.
- **Not read:** plugins (`plugins { }` and `apply plugin`), dependencies
  added through variables or helper functions, and `includeBuild`
  composite builds.
- **Measured:** OkHttp 37 projects, 71 project links, 191 Maven
  dependencies from projects; kotest 81, 196 and 155; kotlinx.coroutines
  27, 12 (11 inferred through its `module()` helper) and 84.

### BOMs and parents

Added 2026-11-29 (`internal/reference/mavenbom.go`, `bomworker.go`,
migration 00041). Many Maven and Gradle builds declare artifacts without
a version and take it from an imported BOM (`<scope>import</scope>`,
Gradle `platform()`) or from a parent POM outside the corpus
(`spring-boot-starter-parent`). Those are published POMs, which the
extractor cannot read offline, so the reference worker reads them:

- **Extraction:** a `<parent>` that is not a corpus POM is a dependency
  with scope `parent` and an `inherits` edge from the project. Like
  `import`, it is not direct and provides no code to link to.
- **Reading:** for each BOM or parent version some tenant names
  (`cb_reference_wanted_boms`, which says what, never who), the worker
  fetches its `.pom` from the Maven repository, verified like a sources
  jar, and builds its `<dependencyManagement>` as Maven does: through the
  parent chain, with properties interpolated after inheritance (a child's
  property applies to its parents' entries), its own entries over the
  BOMs it imports, and those in declaration order. At most 128 POMs per
  BOM and 10 levels; POMs are cached between BOMs. Results go to
  `reference_maven_boms` (public data, written by the reference role, read
  by authenticated principals), and the fetch state to `reference_fetches`
  under ecosystem `mavenbom`, with the usual back-off.
- **Filling:** `cb_reference_bom_fill` gives each Maven use without a
  version the version managed by the BOM that the nearest manifest
  containing its file names. It runs before the uses are looked up, so
  one pass reads the BOM, versions the uses and fetches the jar. A
  re-ingest clears the version and the next pass fills it again.
- **Dependency nodes keep `locked` as the build says:** a BOM's version is
  managed, not locked, and the node's attrs are tenant data. Vulnerability
  matching joins `reference_maven_boms` the same way.
- **Measured** (live, Central): junit-bom 5.10.2, 18 managed in 1 POM, 0.1
  s; jackson-bom 2.17.1, 66 in 3 POMs; spring-boot-starter-parent 3.3.0,
  1,465 managed in 57 POMs (spring-web 6.1.8), 15 s uncached.
- **Also:** a Gradle `"g:a:v"` without a lockfile gives its uses that
  version to fetch, though it does not lock it.

### Full trees from lockfiles

- **Transitive edges:** a dependency node `imports` the dependency nodes
  it depends on, from the resolution the repository commits. These edges
  live in `.codeboard/dependencies` with line 0.
  - **Cargo.lock:** each registry or git `[[package]]`'s `dependencies`
    (any version). Workspace members and path packages have no
    `source`; they are skipped, since the manifests give their edges.
  - **NuGet `packages.lock.json`:** each package's `dependencies`, per
    target framework, merged. `Project` entries are skipped.
  - **Go:** go.sum has no edges, and `go mod graph` needs the network.
    go.mod lists every module in the build since Go 1.17, so the
    module `imports` all of them, and `// indirect` ones carry scope
    `indirect`, `direct: false`. The tree below a module is not
    available offline.
  - **Maven:** there is no lockfile. Transitive dependencies come from
    each artifact's published POM, which needs the network: only declared
    dependencies have edges, and only direct ones are locked (above).
  - **Gradle lockfiles** list the resolved tree flat, without edges.
  - **npm:** `package-lock.json` (`reference-graphs.md`, npm), and, added
    2026-11-29 (`internal/extract/manifest/npmlocks.go`):
    - **`pnpm-lock.yaml`,** lockfileVersion 5 (`/name/version_peers`), 6
      (`/name@version(peers)`) and 9 (`name@version`, dependencies under
      `snapshots`), every YAML document of it: pnpm 10 and later write
      pnpm's own lockfile as a first document. Each package's integrity
      is its checksum. pnpm records no registry for registry packages, so
      `registry` stays unset unless a tarball URL says.
    - **`yarn.lock`,** Yarn 1's format (integrity and `resolved`, public
      for registry.yarnpkg.com and registry.npmjs.org) and Yarn 2+'s
      YAML (`resolution: name@npm:version`). Yarn 2's `checksum` hashes
      its cache zip, not the registry tarball, so it is not kept.
      Aliases (`alias@npm:real@^1`) lock the real package.
    - Workspace, `file:`, `link:`, `portal:`, git, tarball and `patch:`
      packages are not registry versions and are left out.
    - **Measured:** sveltekit (pnpm 9, two documents) 577 npm nodes, 575
      locked, 1,008 lock edges, and 3,402 of 3,610 external references
      with a version (none before); memos' `web/` 325 nodes, all locked,
      481 edges, every one of 14,489 references versioned.
- **Lock-only packages** get nodes with `direct: false`, so "direct
  dependencies of this module" is the module's `imports` edges, or the
  dependency nodes with `direct: true`.

### Code to dependency

- **Go:** an import outside the corpus resolves to the dependency whose
  module path is the longest prefix of the import path, on a `/`
  boundary (`extract.Ref.Dependency`). `imports`, extracted, from the
  file, as in-corpus imports are.
- **Rust:** a `use` path, or a qualified path in code, whose first
  segment is a crate the enclosing package declares, by the name it is
  declared under with `-` as `_` (so `json = { package = "serde_json" }`
  is `json::`), reaches that crate's node: `imports` from the file for
  `use`, `references` from the innermost declaration for a path in
  code. `workspace = true` renames come from
  the workspace root.
- **Java and Kotlin** (added 2026-11-29, `internal/extract/jvmdeps.go`,
  `internal/extract/java/external.go`): a package does not name its
  artifact (`org.slf4j` is in slf4j-api and slf4j-simple), so the link is
  `inferred`. An import from a package no corpus file declares is a ref
  `jvm:<package>`, and the linker picks the Maven artifact among those
  on the file's compile classpath:
  - **Candidates:** artifacts declared by a manifest whose directory
    contains the file (a Maven parent, a Gradle root), and lock-only
    artifacts from Gradle lockfiles. Managed entries, BOMs, `runtime` and
    `build` (buildscript) declarations are not on the compile classpath,
    and `test` ones only for test sources (a directory under `src/` with
    "test" in its name).
  - **Match:** an artifact provides the packages under its groupId, and
    under a table of roots for the well-known artifacts whose packages
    differ (`com.google.guava:guava` is `com.google.common`, OkHttp is
    `okhttp3`, kotlinx is `kotlinx`, `commons-io` is
    `org.apache.commons.io`). The longest root wins; among artifacts tied
    on it, the one with more of its artifactId's words in the package's
    remaining segments (log4j-core for `org.apache.logging.log4j.core`),
    then, for the root package itself, the only `-api` artifact (log4j-api
    for `org.apache.logging.log4j`).
  - **Edges:** one winner gets an `imports` edge from the file, `inferred`
    (confidence 60); a tie gets an `ambiguous` edge to each (at most 3).
  - **External references,** against the winner, or against each tied
    artifact: each imported
    class or member by qualified name (`org.slf4j.Logger`, a static
    import's `org.junit.jupiter.api.Assertions.assertEquals`), and each
    use of the bound name in code with the members after it, up to the
    first call result (`org.slf4j.LoggerFactory.getLogger`; Kotlin
    `import a.B as C` binds `C`). Java's and Kotlin's keys are
    package-qualified, so these are the keys the artifact's own graph
    would have. The version is the nearest manifest's, when it is locked.
  - **Not linked:** star imports' classes (the edge alone), fully
    qualified names in code, calls on values of dependency types,
    Kotlin's default imports (`kotlin.*`), and artifacts reached only
    transitively in a build without a lockfile (Spring Boot starters:
    `org.springframework.web` is in spring-web, which no POM names).
  - **Correction** (`internal/reference/repoint.go`, migration 00042):
    the reference worker fetches each artifact with uses, and a fetched
    graph lists the artifact's Java packages. A use its artifact's graph
    lacks is tried against the other artifacts the same graphs use: when
    one has the use's package and the declaration, the use moves to it
    (package and version), resolved, provenance `inferred`. So a wrong
    guess, or a tie's wrong half, ends at the right artifact; a tie's use
    already recorded against the right one stays unresolved on the wrong
    one. The file's `imports` edge is the tenant's and keeps the guess.
  - **Measured** on apache/maven-resolver (54aa1d6): 517 imports edges
    from 381 files, 488 inferred and 29 ambiguous (Bouncy Castle's
    `bcprov` and `bcpg` share `org.bouncycastle`), and 5,478 external
    references to 40 artifacts. 1,333 have a version; the rest are
    BOM-managed (junit-bom, jetty-bom), whose versions need the BOM.
- **C#** (added 2026-11-29, `internal/extract/nugetdeps.go`,
  `internal/extract/csharp/external.go`): a using directive names a
  namespace, not its package, but NuGet ids mostly are the namespace root
  (`Newtonsoft.Json`, `Microsoft.Extensions.Logging`, `xunit` for `Xunit`),
  so each using is a ref `dotnet:<namespace>` and the linker picks the
  package whose id, ignoring case, is the longest prefix of it, or a root
  from a small table (`AWSSDK.S3` is `Amazon.S3`, `Castle.Core` is
  `Castle`, `protobuf-net` is `ProtoBuf`):
  - **Candidates:** the packages that reach the file's project
    (`internal/extract/csharp/msbuild.go`). The project is the nearest
    `.csproj`, `.fsproj` or `.vbproj` above the file, evaluated just
    enough: the nearest `Directory.Build.props`, the project, and the
    nearest `Directory.Build.targets`, each with its `<Import>`s in
    document order. Properties are those set along the way, expanded once
    where they are set (an unset one is empty), plus
    `MSBuildThisFileDirectory`, `MSBuildProjectDirectory` and
    `MSBuildProjectName`. So Polly's `eng/$(ProjectType).targets` resolves
    by the `ProjectType` each project sets. Conditions are not evaluated.
    A ProjectReference passes on the files the referenced project reads.
    Central versions (`PackageVersion`) alone reference nothing; lock-only
    packages reach every file. When none of those matches, any package the
    repository references may, at confidence 40.
  - **Implicit usings:** the `<Using Include="X" />` items the project reads
    (`Static="true"`, `Alias="A"`, and `Remove`) are usings of each of its
    files, at line 0.
  - **The corpus's own namespaces** link to no package, even where one of
    that name exists (a repository of the package).
  - **Edges:** one winner gets an `inferred` `imports` edge (60, or 40
    repository-wide), ties `ambiguous` edges.
  - **External references** from type-naming usings only: `using static
    Serilog.Log;` and `using J = Newtonsoft.Json.JsonConvert;` give
    `Serilog.Log` and `Newtonsoft.Json.JsonConvert`, and uses of an alias
    (`J.SerializeObject`) the members after it. A namespace using says
    nothing about which of its types code uses. The version is the
    project's, plain NuGet versions being the one restore picks, unless a
    lockfile says otherwise. The reference worker resolves them in the
    package's source, fetched through its SourceLink repository
    (`reference-graphs.md`, "NuGet").
  - **Not linked:** fully qualified names in code, the SDK's own implicit
    usings (`System.*`, which no package provides), and imports through
    properties set outside the repository.
  - **Measured** on App-vNext/Polly (b00fab7): 908 edges from 385 of 803
    C# files, 892 through the files' own projects, 14 repository-wide and
    2 ambiguous; extraction 1.1 s. Before implicit usings and project
    evaluation: 112 edges from 74 files, 78 of them repository-wide.

### Analytics

- **graph_affected** on a dependency follows `imports` in: lock
  dependents, manifests, and the code importing it. For a dependency the
  default depth is the maximum (6) rather than 3, since lock chains are
  deep. `graph_path` (depth 12) from a module to a deep transitive
  dependency gives the chain.
- **Left out:**
  - `graph_hubs` and the report's hubs leave `dependency` nodes out, as
    they leave group nodes out: a crate everything uses is not a place in
    the repository.
  - Hub scores and communities ignore edges into and out of dependency
    nodes. Otherwise PageRank flows into the dependency tree, and one
    crate every package uses glues unrelated communities together.
    Dependency nodes get no community, so surprising connections leave
    them out too.
  - Manifest nodes carry `attrs.manifest`; `graph_hubs` lists them only
    with `include_files`, and the report never. Measured on axum before
    this: three of the top five hubs were Cargo packages (`axum`,
    `axum-extra`, `axum-macros`), which forty example crates depend on.
  - `graph_cycles` ignores edges out of dependency nodes and out of
    Cargo manifests (Cargo rejects dependency cycles, as it does for
    crates; dev-dependency cycles are allowed and are not import
    cycles). Maven `<parent>` is `inherits`, so it makes no cycle with
    `<modules>`.
  - Code spans in documents do not resolve to dependency nodes: a
    `Polly.Core` in prose names the project, not the published package.

## Security

- Names, versions and checksums enter the graph; URLs, git sources and
  registry tokens do not. Attrs are scanned for secrets like other node
  text. Keys are bounded by the validation every ingest passes
  (printable, at most 2,048 bytes); the extractor skips names with
  control characters or over 1,024 bytes.
- `.codeboard/dependencies` sits under a hidden directory that `SkipDir`
  prunes, so no corpus file can collide with it. Ingest validation needs
  no change: kinds, keys and paths already pass the general rules.

## Gaps

- Swift Package Manager is not read yet.
- Maven's transitive versions, and Gradle's without a lockfile, are not
  known, so vulnerability matching (`dependency-advisories.md`) sees only
  what is locked.
- Maven `<profiles>` and plugin dependencies, MSBuild conditions,
  `packages.config` and `PackageReference Update` are not read.
- Rust: a name imported with `use` and then used bare links only through
  the file's `imports` edge, not from each declaration using it.
  `extern crate` is not read.
- Go: a `replace` by another module path (a fork) keeps the original
  path's node, with no locked version.
- `graph_affected` stops at depth 6, and lock chains can be longer: the
  manifests and code beyond are reached through `graph_path` (depth 12)
  or a second query from a dependency at the edge.

## Measured

2026-11-27, on this machine, against the local PostgreSQL, extraction
with every extractor and a full ingest plus one maintenance pass
(`codegraph.NewMaintainer(...).RunOnce`):

| Repository | Manifests | Dependency nodes (direct) | Lock edges | Edges into dependencies | Graph nodes / edges | Extract | Ingest | Maintain |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| this repository (Go) | 1 go.mod | 98 (33) | 0 | 424 | 17,855 / 81,131 | 1.7 s | 9.1 s | 6.9 s |
| BurntSushi/ripgrep (Cargo workspace) | 11 packages | 56 (28) | 72 | 392 | 4,915 / 21,835 | 0.47 s | 2.0 s | 1.8 s |
| tokio-rs/axum (Cargo workspace, 449 locked) | 59 packages | 449 (84) | 1,292 | 1,443 | 5,001 / 17,991 | 0.43 s | 1.6 s | 1.3 s |
| apache/maven-resolver (Maven, 32 modules) | 32 projects | 76 (69) | 0 | 211 | 12,406 / 71,084 | 0.99 s | 7.7 s | 8.8 s |
| App-vNext/Polly (.NET, central versions) | 23 projects | 45 (40) | 0 | 102 | 9,052 / 36,522 | 0.82 s | 4.3 s | 4.1 s |

- Every ingest resolved all edges and redacted nothing (checksums do
  not trip the secret scanner).
- Dependency nodes add 9% of axum's nodes and 15% of its edges; on the
  others under 1% of nodes.
- **Chains:** on axum, `graph_path` from `axum/Cargo.toml::axum` to
  `dep:cargo:unicode-ident` is `axum -> quickcheck_macros -> syn ->
  unicode-ident`. `graph_affected` on `dep:cargo:proc-macro2` reaches 119
  dependents in 81 files on ripgrep, and the 200-dependent limit on axum
  (58 files), through `syn` and the derive crates to the manifests and
  the code using them.
- **Hubs after the change:** axum's top five are `Response`, `Request`,
  `Route`, `Router.new` and `BoxError`; this repository's are unchanged
  in kind (`treesitter::Tree`, `treesitter::Node`, `codegraph::Node`).
- **Rust code links:** ripgrep 58 `use` imports and 277 references from
  declarations; axum 488 and 576.
- **Not measured:** NuGet `packages.lock.json` on a real repository
  (Polly does not commit one; the fixture covers it).
