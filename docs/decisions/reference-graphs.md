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

## Initial catalog

| Dataset | Tier | Why |
| --- | --- | --- |
| `sigs.k8s.io/controller-runtime`, `k8s.io/apimachinery`, `k8s.io/client-go`, `k8s.io/api` | public | What every operator calls |
| `sigs.k8s.io/controller-tools` | public | Markers and CRD generation; ties into the CRD plan in `extraction-coverage.md` |
| `sigs.k8s.io/kubebuilder` | public, later | Mostly scaffolding; less linked than the libraries it generates code for |
| Linux (latest mainline, current LTS releases) | public | Kernel modules and drivers; pairs with the C extractor and the planned Kconfig and Kbuild links |
| glibc | public | libc calls from C |
| gcc | not planned | Large, macro-heavy and generated, and useful mainly to gcc's own developers |

Later, the catalog can be ranked from tenants' own manifests (`go.mod`
first): the modules most depended on come first.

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
- **Out-of-date reference graphs** when a tenant pins a version the
  catalog never published: request a backfill, or resolve to the nearest
  version, `inferred`.
