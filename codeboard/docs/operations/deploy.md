# Deploy

Codeboard ships as one container image and one Helm chart (`deploy/helm/codeboard`, chart README there). Authentication setup, including the order in which Secrets are created, is in [authentication.md](authentication.md); this page covers the rest.

For a single host on a local network, `deploy/lan/` runs the same components with Docker Compose behind nginx, with HTTPS from a local CA that its `setup.sh` creates and in-process ONNX embeddings ([README](../../deploy/lan/README.md)).

## Topology

The public welcome page is served at `/` and `/welcome`, with assets under `/welcome/`. The ingress uses an `Exact` match for `/` and a `Prefix` match for `/welcome`; a root-mounted portal retains its existing prefix route. If the page works directly on the service but returns 404 through ingress, check that these routes are present. Upgrading only the container image does not update ingress routes; deploy the updated Helm chart too.

```
            ingress (Traefik or any class), one hostname, TLS
                 │  /mcp  /rpc/*  /oauth/*  /.well-known/*  /portal
                 ▼
   ┌──────── api (serve) ×2 ───────┐       ┌── worker ×1 ──┐   ┌── mirror ×1 (optional) ──┐
   │ MCP, client RPC, OAuth, portal│       │ embedding jobs │   │ git_mirror jobs          │
   │ app DB role (RLS)             │       │ worker DB role │   │ mirror DB role           │
   └───────┬──────────┬────────────┘       └──┬──────────┬──┘   └──┬───────────────┬───────┘
           │          └── IdPs (team mode)    │          │         │               └── git remote (SSH/HTTPS)
           │          └── Ollama (query)      │          └── Ollama (documents)
           ▼                                  ▼                    ▼
                    PostgreSQL 18 + pgvector (external by default)
                    └── pgBackRest: WAL archive + base backups → off-host repository
```

Every component also serves `/metrics`, `/healthz` and `/readyz` on port 9090 (never routed by the ingress). A pre-install/pre-upgrade Job runs `codeboard migrate` as the operator role.

## Sizing

Initial assumptions from the proposal, now checked against measurements ([load-test-report.md](load-test-report.md)):

| Component | Replicas | Requests | Limits | Notes |
| --- | --- | --- | --- | --- |
| api | 2 | 250m CPU, 256Mi | 256Mi memory, no CPU limit | PodDisruptionBudget `minAvailable: 1`; spread across nodes |
| worker | 1 | 250m, 256Mi | 256Mi | throughput is bound by the embedding model, not the worker |
| mirror | 1 | 100m, 128Mi | 512Mi | bare clones in an `emptyDir` (`mirror.cacheSizeLimit`) |
| PostgreSQL | 1 (+ standby if you need it) | 1–2 CPU, 2–4Gi | | dedicated storage; size for data + 2 days of WAL |

No CPU limits are set by default, to avoid CFS throttling on latency-sensitive requests; set them if your cluster requires.

**Embeddings**: CPU-only Ollama is the bottleneck for backfills. Measured in a Docker Desktop VM on an Apple M4: about 0.6 documents/s for `nomic-embed-text`, so a backfill of 16,000 memories takes hours. Run Ollama on a GPU (or natively on Apple silicon with Metal) for anything beyond a few thousand memories; new writes are embedded asynchronously and search falls back to full text meanwhile.

## PostgreSQL: external (default) or in-cluster

The chart never deploys PostgreSQL. Choose:

| | External (managed service or a VM) | In-cluster operator (e.g. CloudNativePG) |
| --- | --- | --- |
| Effort | Least: the provider or host handles storage, upgrades, backups | You operate the operator, its CRDs and upgrades |
| pgvector | Must be available (most managed PostgreSQL 18 offerings include it) | Use an image with pgvector (CloudNativePG publishes `postgresql` images with extensions, or build one) |
| pgGraph | Rarely offered by managed services; usually means self-hosting PostgreSQL | Build `deploy/postgres/Dockerfile` (or an equivalent image on your operator's base) |
| Backups | pgBackRest on the host ([backup-restore.md](backup-restore.md)) or the provider's PITR | Built in (Barman Cloud to object storage, WAL archiving, PITR) |
| Failure domain | Separate from the cluster: a cluster rebuild does not touch data | Same cluster: storage-class and node failures matter; back up off-cluster |
| MicroK8s single node | Recommended (a small VM or the host itself) | Workable, but a node loss takes the database with it until restore |
| NetworkPolicy | `networkPolicy.database.to: [{ipBlock: {cidr: <db-ip>/32}}]` | a `namespaceSelector`/`podSelector` for the cluster's pods |

Whichever you choose, the database needs: PostgreSQL 18, pgvector 0.8, [pgGraph](https://github.com/evokoa/pggraph) 1.2 (`graph` extension; `deploy/postgres/Dockerfile` builds PostgreSQL 18 with both and preloads it through `shared_preload_libraries=graph`), an owner role with `CREATEROLE` (or a DBA who pre-creates the group roles listed in `docs/decisions/rls.md`), TLS on the connection (`sslmode=require` or stronger), and `max_connections` of at least `(api replicas × pool_max_conns) + worker + mirror + operator + 10`. pgx defaults to `max(4, CPUs)` connections per pool; set `pool_max_conns` in the URL to control it.

pgGraph is an untrusted extension, so creating it needs a superuser. If the migration role is not a superuser, have a superuser run `CREATE EXTENSION graph;` in the Codeboard database before the first migration; migration `00009` then finds it already installed. The code graph worker (`codeboard graph worker`) connects through `CODEBOARD_GRAPH_DATABASE_URL` as a login in `codeboard_graph` (`codeboard db create-login --role graph --user NAME`). Run one replica (the Helm chart's `graph` component does, from the Secret's `graph-url`): it rebuilds pgGraph's traversal base after ingests, and without it every traversal after a large ingest takes seconds. It exports `codeboard_graph_last_pass_timestamp_seconds`, `codeboard_graph_analytics_due` and `codeboard_graph_oldest_due_age_seconds`; the example rules alert when it is absent (`CodeboardGraphWorkerAbsent`), has not completed a pass for 10 minutes (`CodeboardGraphWorkerStalled`), or leaves a graph waiting more than 15 minutes (`CodeboardGraphAnalyticsBacklog`). It also prunes the ingest change log (what `graph_diff` with `since` reads) past its retention, 180 days by default; change it with `UPDATE code_change_log_settings SET retention_days = 365;` as the operator. Hourly it also deletes stored source files no graph references after a day. After lowering `CODEBOARD_SOURCE_MAX` or `CODEBOARD_SOURCE_DEFAULT`, run `codeboard scope source --purge` as the operator: changing a scope's or organization's setting purges by itself, but a deployment setting is not data the database sees change. Give it the same embedding settings as `serve` (`CODEBOARD_OLLAMA_URL` or `CODEBOARD_EMBEDDING_PROVIDER`, and `CODEBOARD_EMBEDDING_MODEL`) and it also adds `semantically_similar_to` edges between declarations whose embeddings are close; it reads the stored vectors and never calls the provider. Migration `00012` also creates the `cb_guard_graph_schema_ddl` event trigger, which stops that role creating objects in schema `graph`. Event triggers need a superuser; if migrations run as a non-superuser, have a superuser run `CREATE EVENT TRIGGER cb_guard_graph_schema_ddl ON ddl_command_end EXECUTE FUNCTION cb_guard_graph_schema_ddl();` in the Codeboard database before granting any login `codeboard_graph`. Migration `00051` creates `codeboard_graph_reader`, a `NOLOGIN BYPASSRLS` role that owns the graph reader functions (`docs/decisions/graph-reader-functions.md`); only a superuser can create a `BYPASSRLS` role, so if migrations run as a non-superuser, have a superuser run `CREATE ROLE codeboard_graph_reader NOLOGIN BYPASSRLS; GRANT codeboard_graph_reader TO <operator role>;` first. No login is ever a member of it besides the operator, and the runtime role checks still refuse a `BYPASSRLS` login. From `00051`, graph traversal needs the server version that calls those functions: an older server's `graph_path`, `graph_traverse` and `graph_affected`, and the portal's subgraph and path views, fail until it is upgraded. Migrations `00054` to `00056` rebuild `code_nodes` and `code_edges` as partitioned tables and register two pgGraph graphs: about three minutes for 1.2 million nodes and 4.4 million edges, during which graph ingests and graph reads stop. Schedule them as a maintenance window and deploy the server with them.

The reference worker (`codeboard reference worker`, Helm `reference.enabled`, off by default) fetches the public Go modules tenants' code uses into a shared reference tier and links tenants' uses to them (`docs/decisions/reference-graphs.md`). Set it up once as the operator with `codeboard reference init`, which creates the tier's organization, and give the worker a login in `codeboard_reference` through `CODEBOARD_REFERENCE_DATABASE_URL` (`codeboard db create-login --role reference --user NAME`, the Secret's `reference-url`). It sends module paths to the Go proxy and checksum database (`CODEBOARD_REFERENCE_REGISTRIES`, `CODEBOARD_REFERENCE_GOSUMDB`), so before enabling it have each organization list the modules whose names must stay private: `codeboard scope private-modules --org ORG --set 'github.com/acme/*,*.corp.example'` (GOPRIVATE syntax; maintainers of the organization can set it too). Its pod is the only one with egress to the registries (`networkPolicy.registries`). Run one replica.

pgGraph loads a graph copy per backend (up to `graph.memory_limit_mb`, default 2048 MB), so size database memory for the number of connections that run graph queries.

## Image

- One image, `ghcr.io/vouchersecurity/codeboard:<version>`, built from `Dockerfile`: multi-stage, static binary, distroless `static-debian12:nonroot` (UID 65532), no shell, no package manager, no git. About 43 MB.
- Base images are **pinned by digest** in the Dockerfile. To update: `docker buildx imagetools inspect <image>:<tag> --format '{{json .Manifest.Digest}}'`, replace the digest and the tag comment, rebuild, run the test suite.
- Deploy by digest in production: `--set image.digest=sha256:...`.
- `HEALTHCHECK` uses `codeboard healthcheck` (probes the operations listener).

## Install

1. Prerequisites and Secrets: [authentication.md](authentication.md) sections 1–3.
2. Values: start from `deploy/helm/codeboard/values.yaml`; the minimum is `publicURL`, `database.existingSecret`, `ingress.host` and `networkPolicy.database.to`. Set `trustedProxies` to the ingress controller's pod network.
3. Optional components: `embeddings.ollamaURL` (hybrid search and the worker), `mirror.*` ([mirror.md](mirror.md)), `tracing.otlpEndpoint`, `metrics.serviceMonitor`/`prometheusRule` (Prometheus Operator).
4. `helm upgrade --install codeboard deploy/helm/codeboard -n codeboard -f values.yaml`
5. `helm test codeboard -n codeboard` (checks API readiness through its Service).
6. `codeboard init` once (authentication.md section 7).
7. Backups: [backup-restore.md](backup-restore.md). Do not put real data in before WAL archiving works.

### MicroK8s notes

- Enable `dns`, `ingress` (or the `traefik` addon), `hostpath-storage` or another storage class if PostgreSQL runs in-cluster, and `metrics-server`.
- MicroK8s' NGINX ingress runs in namespace `ingress`; Traefik installed by Helm usually in `traefik`. Set `networkPolicy.ingressFrom` to that namespace, and `ingress.className` accordingly.
- MicroK8s uses Calico, which enforces NetworkPolicy. Its default pod CIDR is `10.1.0.0/16` (`trustedProxies`).
- For a hostname reachable only on a private network, terminate TLS at the ingress with a certificate valid for that name (a private CA or DNS-01 ACME) and keep `publicURL` equal to it.

## NetworkPolicy behaviour to know

- Policies are default-deny per component; each dependency is allowed explicitly (`networkPolicy.*`). Hosted IdPs are allowed on 443 to non-private addresses; tighten if your IdP has fixed addresses.
- Some policy engines (k3s' kube-router was observed doing this) admit a **new** pod's traffic to a podSelector-protected peer one to three seconds after the pod starts. Long-lived components are unaffected; one-shot probes should retry (the chart's `helm test` uses `healthcheck --wait 60s`).
- Backups run next to PostgreSQL, so no Codeboard pod needs backup egress.

## Verified on

A disposable k3d cluster (k3s v1.36, Traefik, kube-router NetworkPolicy, PostgreSQL 18 + pgvector in-cluster, Keycloak 26, Ollama 0.13 CPU, Gitea 1.25 for the mirror, Jaeger and Prometheus): `deploy/dev-k3d/`. No production cluster was used for these measurements; see the MicroK8s notes above for single-node values.

### Agents and signals

`serve` retires idle agents hourly (`docs/decisions/client-identity.md`). `CODEBOARD_AGENT_RETIRE_AFTER` sets the period: it defaults to `90d` and must be at least 7 days. Days (`90d`) and Go durations (`2160h`) both work. To sweep once by hand as the operator, run `codeboard agents sweep [--retire-after 90d]`. The metrics for reviewing the period (`codeboard_agent_*`, `codeboard_agents_*`) are on serve's metrics listener.

Signal streams (`codeboard.v1.SignalService/Subscribe` under `/rpc`) are long-lived. Each replica holds one extra database connection for `LISTEN`, outside the pool limits. Streams send a heartbeat every 25 s, and draining ends them with UNAVAILABLE so clients reconnect elsewhere. Behind a proxy, allow idle periods longer than 25 s on `/rpc`. The Helm chart does not set a longer ingress read timeout yet.
