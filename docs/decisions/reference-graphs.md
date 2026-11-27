# Decision: reference graphs for dependencies, as signed OCI bundles

Status: proposed, 2026-11-27. Nothing is built.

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
