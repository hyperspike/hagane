# Design: one install across regions

Status: proposed, 2026-12-29. Dan asked for an install that "go[es] from a single pod w/ a database to multi-region via forge-operator scale up", and chose to design multi-region now, with the single pod. The single pod and its growth into a one-region cell are forge-operator's [Hagane in one pod](https://github.com/hyperspike/forge-operator/blob/main/docs/design/hagane-single-pod.md); this design starts where that one ends.

## Summary

The growth path has three shapes:

1. **One pod** on Postgres. No Valkey.
2. **A cell** in one region: replicas spread over zones, the `NodeSet`, and optionally Valkey.
3. **A cell across regions.** One region is the **primary**. It takes every write: Hagane's API, pushes, and Postgres. The other regions are **standbys**:
   - each standby keeps a streaming copy of Postgres, gitdb replicas of every repo, and a copy of the buckets;
   - it serves clones and fetches from its own nodes;
   - it runs a Hagane that is read-only until it is promoted.

Each region is a `Hagane` resource in that region's Kubernetes cluster, run by that cluster's forge-operator. A standby joins with a bundle the primary makes. Switching the primary is one field, changed in every region, and it follows CloudNativePG's distributed topology. A lost primary is a failover with the RPO of asynchronous replication: seconds of Hagane's writes, and gitdb's pushes put back by `pitr-resync`.

This is active-passive for writes and active-active for git reads. Writes from every region, which mean forwarding the API's writes to the primary, are later work (Not doing, below).

A multi-region cell is still one cell. Data residency is still one cell per jurisdiction (architecture §9, "region-pinned cells"). The regions of one cell are meant to be inside one residency area, such as `eu-west-1` and `eu-central-1`.

## Background

What was found, in the three repos:

- **gitdb places replicas by zone and host, not region.**
  - `nodes.zone` and `nodes.host` exist, and the placement rule is: fewest of the repo's replicas in the zone, then on the host, then the most free space. On Kubernetes they come from gitdb-operator (`publishDomain`). (design.md §7 "Placement", `internal/placement`.)
  - design.md's non-goals still list "running across regions or availability zones with locality-aware placement", although zones were built since.
  - A push commits once `write_quorum` replicas have promoted, then waits for one Apply (`apply_timeout` 5s). Every step is a compare-and-swap in Postgres, and a push makes several round trips to it.
  - At 50–150 ms between regions no timeout breaks by itself (`control_rpc_timeout` 2s is the tightest). But a quorum spanning regions adds an RTT to every push and holds the repo's row lock for it.
  - Reads go to any replica at the repo's current generation, chosen by a hash of the repo id and load, with no regard to zone. Every fetch reads the repo's refs and replicas from Postgres.
  - The router has one DSN, the primary (`target_session_attrs=read-write`).
  - design.md §4.1: Postgres must run with `synchronous_commit = on` and a non-empty `synchronous_standby_names`, or a failover loses acknowledged pushes.
  - `gitdb-admin pitr-resync` already reconciles Postgres being behind the nodes after a point-in-time restore. A failover to an asynchronous standby is the same case.
- **Hagane assumes one primary.**
  - `LISTEN` feeds `hagane_wake`, `hagane_auth` (the C8 cache), `hagane_authz`, chat, job logs, maintenance and tenant keys. `LISTEN` is refused on a hot standby.
  - Leaders are session advisory locks (`internal/server/leader.go` and the KMS, audit log and audit lake workers). On a hot standby they work but are the standby's own, so a standby's workers would elect leaders of their own.
  - `HAGANE_READ_ONLY` and automatic read-only (a database in recovery, or SQLSTATE 25006) already exist for "a process pointed at a standby" (maintenance-and-upgrades.md). Read replicas in other regions were left for later, because routing writes to the primary needs its own design.
  - One `HAGANE_BASE_URL` is the site and the OIDC issuer. Cookies are host-only (`__Host-session`). Nothing ties a user or an org to a region.
- **forge-operator has no multi-cluster support.** No CloudNativePG replica clusters or `externalClusters`. Its `Hagane` `Cluster` sets no synchronous standby, so with `postgres.instances` above 1, gitdb's rule above is broken today (fixed in phase M0).

## Goals

1. A one-region cell becomes a multi-region cell by adding a `Hagane` in another cluster, with no downtime in the first.
2. Losing a standby region changes nothing for users outside it.
3. Losing the primary region: promoting a standby gets the install back with an RPO of the replication lag (seconds), and an RTO of minutes, mostly DNS.
4. A planned switchover loses nothing.
5. Clones and fetches in a standby region come from its own nodes, when they are current.
6. A push is never slower because a standby region exists.

## Non-goals

- Writes in more than one region (multi-primary Postgres, or forwarding the API's writes). See Not doing.
- Residency: which region an org's data lives in. That is cells, and a SaaS control plane above them.
- Global DNS. The install says which region is primary in its status; external-dns, a GSLB or a person moves the name.
- Network between clusters. The install needs the regions' pods to reach each other on a few ports (Requirements); how is the cluster owner's: Cilium ClusterMesh, Submariner, a VPN, or LoadBalancers.

## Design

### Regions in the resource

Every region's `Hagane` names all the regions and which is primary:

```yaml
spec:
  regions:
    self: eu-central
    primary: eu-west
    peers:
      - name: eu-west
        postgres: pg.eu-west.hagane.internal:5432   # the primary's replication endpoint
        gitdb: gitdb.eu-west.hagane.internal         # its routers' API, and its nodes' addresses suffix
      - name: eu-central
        postgres: pg.eu-central.hagane.internal:5432
        gitdb: gitdb.eu-central.hagane.internal
  join: {name: hagane-join}                          # standbys only, until joined
```

- **`regions` absent** is a one-region cell, as today. Adding it to the primary changes nothing that serves: the primary starts accepting standbys.
- **`primary`** is CloudNativePG's distributed topology: `spec.replica.primary` and `spec.replica.self` on each region's `Cluster`, with the peers as `externalClusters`. CloudNativePG demotes the old primary, hands over its demotion token, and promotes the new one. Changing `primary` in every region is a switchover.
- **`join`** is a Secret the primary's operator writes, `<name>-join`, for a person or external-secrets to copy to the new region:
  - the internal CA's certificate and key, and the Postgres client CA's, so every region's certificates chain to one CA and gitdb's SPIFFE ids and Postgres logins are the same everywhere;
  - the streaming replica's client certificate;
  - the secrets key file, when there is no Bao (with Bao, each region reaches Bao, or a Bao performance replica);
  - gitdb's KEK and secret-finding key, and the Hagane service account's token for gitdb;
  - the issuer's signing keys, so tokens Hagane signed in one region verify in another.

  Sharing a CA key between clusters is the price of one identity space. The alternative is a root kept outside Kubernetes, with an intermediate per region; it is an open question.

### Postgres

- **Within a region**, synchronously: with `postgres.instances` of 2 or more, the `Cluster` gets `synchronous: {method: any, number: 1}`, so a standby in another zone of the same region confirms each commit. That is gitdb's §4.1 rule, missing from the driver today.
- **Across regions**, asynchronously: each standby region's `Cluster` is a replica cluster of the primary's, streaming from `peers[primary].postgres` with the streaming replica's certificate, and falling back to the primary's WAL archive in the bucket when the stream is down. A synchronous standby in another region would add an RTT to every commit in Hagane and gitdb, against goal 6.
- **The RPO between regions** is the stream's lag, shown as `status.regions[].lagSeconds` and Hagane's `hagane_db_replication_lag_seconds` (new), which the backup work's restorable-age metric sits beside.
- One `Cluster` per region holds every database, as now. With an external Postgres (the single-pod design's `postgres.external`), replication is the provider's (RDS cross-region read replicas, Cloud SQL replicas). The operator then needs only each region's read-only endpoint, and promotion is the provider's. Open question.

### gitdb

gitdb gets a region level above zone, and region-aware quorums and reads.

- **`nodes.region`** (migration), from a `region` setting, or on Kubernetes from the node's `topology.kubernetes.io/region` label, written by gitdb-operator's `publishDomain` beside zone and host.
- **`home_region`**: the primary's name. Every router and reconciler reads it from `cluster_settings`, so a switchover is one row, not a config roll.
- **Placement.** `replication_factor` stays the home region's count, spread by zone and host as now. A new `region_replicas` (default 1) is the count in each other region. Placement picks home replicas first, then each other region's.
- **Quorum.** `write_quorum` counts replicas in the home region only. Other regions' replicas don't take the push's tee. They catch up by Apply when they are current, or by healing when they aren't. A push's latency doesn't change: its quorum and its Postgres commit are both in the home region.
- **Reads.** A router prefers a current replica in its own region, then the home region's. "Current" is unchanged: at the repo's generation as Postgres says. So a standby region's clone is exactly as fresh as one in the primary's, or comes from the primary's nodes.
- **Postgres reads.** A standby region's routers read refs, replicas and grants from their local replica (`GITDB_PG_READ_DSN`, new). A lagging replica advertises an older generation, which is a consistent older state, and objects outlive it by `prune_grace`. To keep read-your-writes (invariant I3): a client that has seen generation N (the router's cookie on HTTPS; a reconnect on SSH has none) waits, up to `read_wait`, for the replica to reach N, then reads from the primary.
- **Pushes in a standby region** go to the home region: the standby's router proxies the whole receive-pack to a home router, as one stream. This keeps every write path's Postgres in one region.
- **Heartbeats and death.** A standby region's nodes heartbeat to the primary over the WAN. `heartbeat_ttl` (30s) and `dead_after` (15m) stand. A partition marks the far side's nodes not alive, not dead, within the TTL. The reconciler doesn't replace another region's replicas from the home region; it waits `dead_after`, as for any node.
- **Region failover** (the primary is gone, a standby promoted) is `pitr-resync` on the new primary: Postgres is behind the nodes that took the last pushes, which is the PITR case already handled. `home_region` changes, and the new home region's `replication_factor` is met by healing.
- **The design's non-goal is corrected:** zones are done; regions are this.

### Hagane

- **`HAGANE_REGION`** names the region, for metrics, logs and the audit log's `region` field (new column, nullable).
- **A standby region runs `serve` read-only**, automatically, because its database is in recovery:
  - signed-in users read everything they can read in the primary, a few seconds behind;
  - writes are refused with the existing maintenance-style 503 and a `Location` of the primary's region-specific URL (`regions.peers[].url`, optional);
  - signing in is refused (no writes), so a standby's API serves sessions that already exist. Sessions' `last_used_at` writes are already skipped when the database can't be written.
- **Workers are off in a standby.** Every leader lock is taken only by a process whose database is not in recovery, so standbys never elect leaders of their own.
- **`LISTEN` falls back.** On a standby, `LISTEN` fails. The auth cache (C8) is already off unless it is listening. `hagane_wake`'s pollers already tick without it. Chat and job-log streams poll at 2s instead, which `feed` gains.
- **Blobs, LFS, artifacts and the registry** are in the primary's bucket, replicated to each standby region's bucket by the provider (S3 Replication, GCS dual-region, R2 is global). Reads in a standby use its own bucket, and fall back to the primary's on a miss (replication lags). Writes are the primary's. `HAGANE_BLOBS_READ_URL` (new) is the local copy.
- **Valkey** is per region. Rate limits are per region, which over-grants an abuser who spreads requests by at most the number of regions. The maintenance window is the primary's.
- **The issuer** is `HAGANE_BASE_URL`, the same in every region, with the same keys from the join bundle. gitdb in every region trusts it.
- **Upgrades** go region by region, primary first. The check and the migration run in the primary. Each standby's database receives the schema by replication, and its `serve` rolls after: its `serve` refuses a schema older than itself, so the standby waits for its replica's `hagane_schema_version` to reach the release. gitdb rolls first everywhere, as now.

### Switchover and failover

**Switchover** (planned): change `regions.primary` in every region's `Hagane`, the old primary first.

1. The old primary's operator puts Hagane into maintenance (drain), sets gitdb's routers read-only (`gitdb-admin readonly on`), and demotes its `Cluster`. CloudNativePG writes the demotion token into the `Cluster`'s status, and the operator copies it into `status.regions`.
2. The new primary's operator waits for its replica to replay to that token, then promotes its `Cluster` with it. No transaction is lost.
3. It sets gitdb's `home_region`, turns gitdb's read-only off, and its `serve` leaves read-only by itself once the database is writable. Maintenance ends.
4. `status.primary` changes in both regions, and DNS follows it.

Writes stop for the replay, about the lag (seconds).

**Failover** (the primary is lost): change `regions.primary` in the surviving regions only. The new primary promotes without a token, and its operator runs `gitdb-admin pitr-resync`, then turns writes on. If the old primary comes back, its operator sees it isn't `primary` any more and rejoins it as a standby: CloudNativePG rebuilds it with `pg_rewind`, and gitdb's nodes there heal to the new primary's refs. A person makes the decision, and the operator never fails over by itself: a partition looks like a loss from both sides.

### Requirements on the clusters

- Postgres streaming: each standby reaches `peers[primary].postgres` (5432, TLS with client certificates).
- gitdb: every node reaches every other region's nodes on control, bulk and read (7001–7003, mTLS). Every router reaches the home region's routers (API, 9443). Every node and router reaches the primary's Postgres.
- Hagane: standbys reach nothing in the primary but Postgres and gitdb, as above.
- The addresses in `peers` resolve in every region. Node addresses are `<id>.<peers[].gitdb>`, so each region's operator publishes one Service per node under that suffix. With ClusterMesh that is a global Service; with LoadBalancers, one per node. The operator's `spec.regions.exposure` picks `ClusterIP` (a mesh makes it reachable) or `LoadBalancer`.

### The growth path, as forge-operator does it

| From | To | What the person does | What the operator does |
|---|---|---|---|
| — | one pod | `kubectl apply` a `Hagane` with no counts | the pod, the database, Jobs |
| one pod | cell | raise a count | the single-pod design's growth |
| cell | primary of a multi-region cell | add `spec.regions` | the join bundle, the replication endpoint, synchronous standby within the region |
| — | standby region | in the new cluster, apply a `Hagane` with `regions` and `join` | the replica `Cluster`, the nodes (gitdb places `region_replicas` there), read-only `serve`, routers |
| standby | primary | change `regions.primary` everywhere | switchover |

A one-pod install can't be a region: a standby region needs the cell's shape on both sides. Adding `spec.regions` to a one-pod install grows it into a cell first.

## Not doing

- **Writes in a standby region.** Forwarding the API's writes to the primary, from every region, gets the latency benefit for writes only for users far from the primary, at the cost of every write handler being safe to run against a database a few seconds behind what it just wrote. It is the next design after this one, if asked for.
- **Synchronous replication across regions.** It costs every commit an RTT (goal 6). An install that wants RPO 0 across regions can set `postgres.synchronous.crossRegion`, documented as costing that, later.
- **Automatic failover.** As above: a person decides.

## Phases

| | Repo | What |
|---|---|---|
| **M0** | forge-operator | Synchronous standby within the region when `postgres.instances` ≥ 2. A bug today; small. Built (forge-operator `feat/hagane-single-pod`): quorum `any` of 1 with CloudNativePG's failover quorum; `dataDurability: preferred` at 2 instances, so a down standby doesn't stop writes, `required` at 3 or more. |
| **M1** | gitdb | `nodes.region`, `home_region`, `region_replicas`, home-only quorum, region-first reads. Tested with `testcluster` and injected latency (toxiproxy, as compose's game day). |
| **M2** | gitdb | `GITDB_PG_READ_DSN` with generation fencing; pushes proxied home. |
| **M3** | Hagane | `HAGANE_REGION`; standby `serve` (writes refused with the primary's URL, workers off, `feed` polling); `HAGANE_BLOBS_READ_URL`; replication lag metric. |
| **M4** | forge-operator | `spec.regions`, the join bundle, replica `Cluster`s, node exposure, standby install. |
| **M5** | forge-operator, gitdb | Switchover and failover, with the demotion token and `pitr-resync`. |

M1–M3 don't depend on each other. M4 needs M1 and M3; M5 needs M4.

## Testing

- gitdb: placement and quorum against `testcluster` nodes in two regions; a push's latency with 100 ms injected between regions must equal one-region's; a fetch from a standby region's router reads its own nodes; a failover's `pitr-resync` against a promoted replica that missed the last pushes.
- Hagane: `serve` against a hot standby (pgtest gains a streaming replica): reads served, writes refused with the URL, no leader taken, `LISTEN` fallback.
- Two minikube profiles joined by a shared Docker network, as the cross-cluster stand-in: join a standby, clone from it, switchover with a push loop running (no push lost), kill the primary profile and fail over.

## Open questions

1. **One CA across clusters, or a root outside them.** Proposed: one CA in the join bundle, for now.
2. **External Postgres across regions.** Proposed: the provider's replicas, the operator given each region's endpoint, and switchover the provider's. It needs a trial on RDS.
3. **`region_replicas` above 1.** One replica per standby region loses that region's local reads while it heals after a node loss, but never data. Proposed: 1 by default.
4. **The audit chain across a failover.** The anchors written in the last seconds before a loss may be lost with them; the chain's next anchor would skip them. Proposed: on promotion, the new primary anchors at once and marks the gap in the chain.
