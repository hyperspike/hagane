# gitdb: research notes (2026-12-20)

Source: `/Users/dan/code/hyperspike/gitdb` (docs/design.md, plan.md, milestones m0–m4, proto/, docs/ops/kubernetes.md).

## What it is
gitdb is Git storage for a single region, built for tens of thousands of repos. It follows the GitHub Spokes model, not Gitaly/Praefect: there is no per-repo leader and no Raft. A Postgres CAS (with Patroni) decides every state change. All pack work runs through the real `git` binary.

- **router** (stateless): terminates SSH and HTTPS, handles authn/authz, and serves receive-pack itself (`internal/receivepack`). It tees each pack to the replicas (`internal/tee`) and routes reads.
- **node**: a gRPC daemon on NVMe, Linux only (XFS, cgroups v2). Repos are bare, use reftable, and need git ≥ 2.45.
- **reconciler**: leader-elected through an advisory lock. It handles heal, placement (zone and host), maintenance, pools, backups and secret rescans.
- **Postgres 16+**: the only source of truth for refs, `ref_log`, `repos.generation`, `replicas.applied_generation`, identity and audit. Tables are org-fenced with RLS.
- **S3**: backups, WAL and v2 cold archives. It is never on the hot path.

Writes go to 3 replicas with a quorum of 2. A push runs Prepare (quarantine, `index-pack --strict`, fsync), then RunHooks, then Promote, then a single Postgres ref CAS that bumps the generation, then Apply. Reads go only to replicas whose `applied_generation` equals the repo's generation, so they are read-your-writes.

## APIs
- **Git over the wire:** smart HTTP (protocol v0 and v2) and SSH.
- **REST `/api/v1`:** orgs, repos (create, delete, fork, detach), tokens, keys, grants, teams, ref-rules, trust-policies, protection, write-quorum and secret findings. OIDC device flow.
- **Internal gRPC only:**
  - BulkService: Prepare, UploadPack, InternalFetch.
  - ControlService: Promote, Abort, Apply, Heal, RunHooks, CreateRepo, Maintenance, Scan, pools, Backup and Restore.
  - `PolicyHookService.Check`: an outbound pre-receive policy plugin with ReadObject and ListNewObjects over the quarantine.
- **No API for reading content:** nothing for tree, blob, log, diff, blame, archive or merge-base. `internal/gitexec` has ObjectReader (`cat-file --batch`), IsAncestor and NewObjects to build on.
- *Since then (M5, 2026-12-20):* the public `gitdb.git.v1` gRPC API, with reads, page views, server-side writes, conflicts, the ref event stream and the forge's AuthzProvider. See "Forge-relevant gaps" below.

## Status
- M0 and M1 are done (2026-12-12).
- M2 is code-complete. The soak, the B1 benchmark and LazyFS still need hardware.
- M3 (SSH, OIDC, federated CI JWTs, ref rules, audit, PolicyHook, pools) is code-complete. The real-CI runs are still open.
- M4 (backup, front door with Cilium, Helm, the `NodeSet` operator, 21 alerts, runbooks, tracing, OpenBao mTLS, threat model and fuzzing) is mostly built. The hardware game day is still open.
- M5 (the public git API for the forge) is built, except A2 (tokens, waiting on the token-issuer decision) and T2 (load, waiting on hardware).
- v2 adds cold archival (up to 60 s rehydration) and bundle URIs.

**v1 non-goals:**
- LFS.
- ~~A server-side merge or edit API.~~ Reversed by M5.
- Multi-region.
- Millions of repos.
- Packs for hot repos in object storage.
- SHA-256.
- Bare metal.

## Forge-relevant gaps

As found on 2026-12-20, before M5. M5 closed 1–5 the same day; 6 stays with gitdb's M2 benchmark and M5.T2.

1. No API for reading content, so Forgejo can't render anything.
2. No server-side writes, so PR merges and web edits are impossible.
3. No post-receive hooks or event stream. `ref_log` (one row per generation: updates jsonb, principal_id, auth_method, committed_at) is the natural outbox. NOTIFY is used today only for the authz cache and secret findings.
4. Its own identity model, which overlaps with Forgejo's.
5. Repo model: `org/name` only. Forks use object pools. Wikis would be separate repos. `refs/pull/*` needs ref rules. There is no endpoint for setting HEAD.
6. Unproven at scale. The documented limit is about 100k repos, and Postgres is the named bottleneck.

## Deployment
It runs on Kubernetes only. Helm chart: `deploy/helm/gitdb`. CRD: `NodeSet` (`nodesets.gitdb.hyperspike.io/v1alpha1`). It needs cert-manager, Cilium BGP and external Postgres 16 with cert auth. The dev cluster runs under compose.
