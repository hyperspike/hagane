# Installation

Hagane installs on Kubernetes with one Helm chart. The chart runs Hagane itself (`hagane
serve`). It does not run what Hagane depends on:
PostgreSQL, Valkey and gitdb are yours to run, and the chart is given their addresses and the
Secrets that hold their credentials. [forge-operator](https://docs.hyperspike.io/forge-operator/)
is the other way to run Hagane on Kubernetes, with those dependencies included; the chart is
for clusters that already have them.

## Prerequisites

- Kubernetes 1.30 or later, and Helm 3.15 or later.
- PostgreSQL 17 or 18 (the versions the tests run on) for Hagane's database, with two logins: one that owns the database,
  which migrations run as, and `hagane_app`, which Hagane serves as. For the code graph, a
  second database on PostgreSQL 18 with pgvector and pgGraph: the
  `ghcr.io/hyperspike/hagane-postgres:18` image has both.
- A [gitdb](https://docs.hyperspike.io/gitdb/installation/) cluster, and a forge service
  account on it: its principal ID and token.
- Valkey (the demo stack runs 8.1), for rate limits and the caches replicas share. Optional for a single
  replica.
- Somewhere for blobs (LFS objects, packages, artifacts, registry layers): an S3 bucket, or a
  PersistentVolume for a single replica.
- A secret store for the secrets Hagane seals (Actions secrets, client secrets, webhook
  keys): OpenBao or Vault Transit in production (`HAGANE_BAO_ADDR`). A local key file, made
  with `hagane secrets keygen`, is for development and evaluation only. Keep the key or the
  Transit key outside the cluster: without it, sealed secrets can't be read back after a
  restore.

## Install

Add the Helm repository, or use the chart from the OCI registry:

```sh
helm repo add hagane https://hyperspike.github.io/hagane
helm repo update
# or: oci://ghcr.io/hyperspike/charts/hagane
```

Make the Secrets the chart reads. Their names are yours; the values say which to use:

```sh
kubectl create namespace hagane
# app-password is hagane_app's: the hook Job sets it, and app-url logs in with it.
kubectl -n hagane create secret generic hagane-db \
  --from-literal=app-url='postgres://hagane_app:APP@pg.example:5432/hagane?sslmode=verify-full' \
  --from-literal=migrate-url='postgres://hagane_owner:OWNER@pg.example:5432/hagane?sslmode=verify-full' \
  --from-literal=app-password=APP
kubectl -n hagane create secret generic hagane-gitdb \
  --from-literal=principal=<forge principal id> --from-literal=token=<forge token>
# The authz listener's certificate (tls.crt, tls.key and ca.crt; cert-manager writes one).
# gitdb's routers reach Hagane on it, and its ca.crt verifies the routers' certificate.
# evaluation only; production uses OpenBao or Vault Transit
docker run --rm -v "$PWD:/out" -w /out ghcr.io/hyperspike/hagane:<version> secrets keygen secrets.key
kubectl -n hagane create secret generic hagane-secrets-key --from-file=secrets.key
```

Then install, with a values file along these lines:

```yaml
baseURL: https://hagane.example.com
database:
  secret: hagane-db
gitdb:
  enabled: true
  addr: gitdb-router.gitdb.svc:9443
  gitURL: https://gitdb-router.gitdb.svc
  forgeSecret:
    name: hagane-gitdb
  authzTLSSecret: hagane-authz-tls
secrets:
  keySecret:
    name: hagane-secrets-key
blobs:
  url: s3://hagane-blobs/hagane
valkey:
  url: valkey://valkey.hagane.svc:6379
ingress:
  enabled: true
```

With no `ingress.host`, the Ingress takes its host from `baseURL`. `helm show values
hagane/hagane` lists every value with what it sets; more than one replica needs Valkey and
S3 (or a shared volume), and the chart refuses to render without them.

```sh
helm install hagane hagane/hagane --namespace hagane -f values.yaml
```

Before Hagane starts, a hook Job runs `hagane migrate` as the database's owner, then
`hagane setup-roles`, which gives `hagane_app` its password and grants. It runs again before
each upgrade, so an upgrade migrates first.

Hagane serves the web UI and the API on port 8080, and `/healthz`, `/readyz` and Prometheus
metrics on 9090. gitdb's routers reach Hagane's authorization service on 9443 and its
issuer's keys on 9444, over TLS.

The reviewer agent isn't part of the chart: it runs as an Actions job on your agent
runners, not as a service. See [the reviewer agent](https://github.com/hyperspike/hagane/blob/main/docs/design/reviewer-agent.md).

## Upgrading

Read [upgrading](guides/upgrades.md) first: Hagane upgrades one release at a time, and
`hagane upgrade check` says whether the cell can take the next one. Then:

```sh
helm upgrade hagane hagane/hagane --namespace hagane -f values.yaml
```

The pre-upgrade Job migrates the database before the new pods start.

## Verifying what you install

The images and the chart are signed. [Verifying releases](signing.md) shows how to check
them, and to install with `helm install --verify`.
