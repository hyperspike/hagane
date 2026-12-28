# Storage quotas per org, and the health page (design, 2026-12-28)

Two rows of the roadmap's "Enterprise and identity" table:
- **Storage quotas per org:** one total for everything an org stores, shown to its owners, with a warning before it fills. Over it, uploads and pushes are refused; reads and deletes still work.
- **An admin health and stats page:** what the cell is running, and whether its parts are well, in one place, as an API operation and an SPA page.

Status: built on `ent-quotas` (migrations 00510–00511), waiting for Dan's review of [Decisions taken](#decisions-taken).

## What there is today

Each kind of stored bytes has its own quota, checked where it is written, with its own counting:

| What | Quota | Counted by | Where |
|---|---|---|---|
| LFS files | `HAGANE_LFS_QUOTA`, 50 GiB a repo | the repo's own links' object sizes (`NOT inherited`) | `hagane_lfs_link`, under an advisory lock |
| Registry | `HAGANE_PACKAGE_QUOTA`, 50 GiB a repo | `package_blobs` not freed, plus manifests | `hagane_package_add_blob` and the manifest push |
| Actions artifacts | `HAGANE_ACTIONS_ARTIFACT_QUOTA`, 10 GiB an **org** | `workflow_artifacts.size` | `hagane_artifact_block` |
| Actions cache | `HAGANE_ACTIONS_CACHE_QUOTA`, 10 GiB a repo | committed entries; LRU eviction | `hagane_actions_cache_commit_within` |
| Attachments | `HAGANE_ATTACHMENT_QUOTA`, 1 GiB a repo | `attachments.size` | `CreateAttachment`, in Go, not exact |
| Release files | `HAGANE_RELEASE_QUOTA`, a repo | `release_assets.size` | `uploadable`, in Go |
| Chat attachments | `HAGANE_CHAT_ATTACHMENT_QUOTA`, 10 GiB an org's channels; 1 GiB a person's direct uploads | `attachments` by conversation | `CreateConversationAttachment` |
| Git | none | gitdb doesn't say | – |

Each of those sums its rows at every upload. Summing every one of them across an org's repos at every upload is what an org total mustn't do.

For health, `/metrics` (00132) already has: HTTP and gRPC calls, each worker's runs, failures and last success (`metrics.Run`), database pool statistics for Hagane's and the graph's pools, queue backlogs (`hagane_metrics_backlog`), runners online and registered (`hagane_metrics_runners`), the licence and cache errors. The upgrade check (`internal/upgrade`) reads the migration level, long transactions and standby lag, and `processes` (00243) lists every running process with its release. gitdb answers `GetVersion` (its release, schema and read-only mode).

## 1. Storage quotas per org

### Categories

`git`, `lfs`, `packages`, `artifacts`, `caches`, `attachments`, `releases`, `chat`. Each is counted as its own quota counts it, so a category's number on the org's page is the sum of what the per-feature quotas see in its repos:
- `lfs`: the org's repos' own (not inherited) links' object sizes. An object two repos link counts in each, as in each repo's quota.
- `packages`: blobs not freed, and manifests.
- `artifacts` and `caches`: by the org the run was in (the tables' own `org_id`), as the artifact quota does. Caches count committed entries only.
- `attachments`: repo attachments; `chat`: attachments in the org's channels. Direct conversations' attachments are nobody's org's and stay with each person's 1 GiB.
- `releases`: release files.
- `git`: measured, not counted (below).

A soft-deleted repo's bytes count until it is purged, since they're still stored.

### Counting: counters kept by triggers, reconciled by a job

```
org_storage        org_id PK, id (a notification's subject), quota (the org's override), level, reconciled_at, drift
org_storage_usage  org_id, category, bytes                    PRIMARY KEY (org_id, category)
storage_settings   enterprise_id PK, default_quota, warn_percent, updated_at
```

- **Triggers** on `lfs_links`, `package_blobs`, `package_manifests`, `workflow_artifacts`, `actions_caches`, `attachments` and `release_assets` add each row's change to `org_storage_usage` (`hagane_storage_add`), in the writer's transaction. Reading an org's usage is one primary-key range of eight rows.
- A trigger on `repos` moves a transferred repo's bytes between orgs, and takes a purged repo's bytes away before its rows go (their own triggers then find no repo and do nothing).
- Some changes can't be counted from the row: a package's manifests deleted with their package, attachments deleted with their conversation, a freed layer that counts again after a day. Those drift until the reconcile.
- **The reconcile** (`hagane_org_storage_reconcile`) sums an org's rows exactly and sets its counters, recording the drift it corrected. It first takes the org's counter rows `FOR UPDATE`, in category order, then sums in a later statement. A write whose trigger got there first has committed before the sums see it; one that comes after waits on the row lock and adds its change to the reconciled number. So a reconcile and an upload never lose each other's bytes.
- **The job** (`RunStorage`, every minute) runs under `leader("storage")`, so one replica works at a time, and is safe even if two did (the reconcile serializes on the rows). Each pass reconciles the 50 orgs reconciled longest ago (each at most hourly), then sets each org's level and notifies (below). Per pass the work is bounded; a cell with N orgs has each reconciled about every N/50 minutes, and at least hourly for up to 3,000 orgs.

### Git

gitdb has no RPC that says how big a repo is, and this branch doesn't change gitdb. Hagane asks through an optional interface:

```go
// GitSizes is a Git that can say how many bytes repos take: their packs and loose objects on one replica.
type GitSizes interface {
	RepoSizes(ctx context.Context, gitdbIDs []int64) (map[int64]int64, error)
}
```

The fake implements it, and the reconcile writes `git` from it. `*gitdb.Git` doesn't yet, so on a real cell `git` stays 0 until gitdb grows the RPC (see [Not done](#not-done)). Git is measured at reconcile time, not counted at push, so a push shows in the total up to one reconcile later.

### The limit

- **The instance's default** is `HAGANE_ORG_STORAGE_QUOTA` (bytes). Unset or 0 is no limit, so a cell that upgrades changes nothing.
- **The enterprise's default** (`storage_settings.default_quota`): NULL takes the instance's, 0 is no limit.
- **The org's override** (`org_storage.quota`): NULL takes the enterprise's, 0 is no limit.
- **The warning** is at `warn_percent` of the limit, 80 by default, set per enterprise.

Enterprise owners set the enterprise's default and each org's override (`enterprise.storage.write`). The operator sets the instance's. Org owners see their usage (`org.storage.read`) but don't set their own limit.

The per-feature quotas stay as they are, each checked where it was. The org total is an extra check before them: an upload must fit both.

### Refusing

`hagane_org_storage_state(org, instance_quota)` returns the usage, the limit and where it came from. One query of eight counter rows and three settings rows.
- **Uploads** are checked before they start: LFS batch uploads (HTTP, SSH and direct), registry blob uploads and manifest pushes, attachments, chat attachments in channels, release files, Actions artifacts and cache reservations. An upload is refused when the org is at its limit, or when its size is known and wouldn't fit. The answer is each protocol's own quota refusal, with a message naming the org's total:
  - the API: 409 `quota`, the code clients already know, with "The organization's storage is full: it uses 10.2 GiB of its 10 GiB. Reading and deleting still work; delete something, or ask an enterprise owner for more.";
  - LFS: the object's error 507 (Insufficient Storage), with that message;
  - the registry: `DENIED`, with that message;
  - Actions: the Twirp or cache error the per-feature quota already gives.
- **Pushes** are refused in gitdb's policy hook: every ref update that isn't a delete gets a rejection with that message, so `git push` prints it. Deletes go through, so a push can free space.
- **Not refused:** reads, downloads and clones; deletes of anything; Hagane's own git writes (merging a pull request, the web editor, reverts), which the hook skips as it skips every forge write. Blocking merges would stop review work for small writes. Imports aren't refused either; an import into a full org fills it past the limit, and it's then refused for new uploads.
- **Not exact.** The check is before an upload, not inside the write's transaction, so uploads at once may each see room and together pass the limit by what they carry, as attachments already do. The per-feature quotas stay exact.

### Warnings

Each pass, the job compares every org with counters to its limit: `ok`, `warning` (at `warn_percent`) or `full` (at the limit). When an org's level rises, its owners get an inbox entry (`notifications.storage_org_id`, subject `org_storage.id`, event `storage.warning` or `storage.full`), unread again at each rise. When it falls to `ok`, the entry goes. Like other access entries, it isn't mailed. The SPA's inbox shows "Storage" with the org's name and links to the org's storage page.

### API

| Operation | Path | Permission |
|---|---|---|
| `getOrgStorage` | `GET /orgs/{org}/storage` | `org.storage.read` (owners) |
| `getEnterpriseStorage` | `GET /enterprises/{enterprise}/storage` | `enterprise.storage.read` |
| `setEnterpriseStorage` | `PUT /enterprises/{enterprise}/storage` | `enterprise.storage.write`, audited |
| `listEnterpriseStorageOrgs` | `GET /enterprises/{enterprise}/storage/orgs` | `enterprise.storage.read` |
| `setOrgStorageQuota` | `PUT /enterprises/{enterprise}/storage/orgs/{org}` | `enterprise.storage.write`, audited |
| `deleteOrgStorageQuota` | `DELETE /enterprises/{enterprise}/storage/orgs/{org}` | `enterprise.storage.write`, audited |

`OrgStorage` has `used`, `quota` (0 for none), `quota_from` (`org`, `enterprise` or `instance`), `warn_at`, `level`, the categories with their bytes, and `reconciled_at`. Agents may read (`x-agent: allow`) and not set.

The SPA: **Org settings › Storage** (a bar, the categories, the limit and where it comes from) and **Enterprise settings › Storage** (the default, the warning, every org with its usage and override).

## 2. The health page

`GET /enterprises/{enterprise}/health` (`getEnterpriseHealth`, `enterprise.health.read`, owners), and **Enterprise settings › Health**. Everything is read when asked, at most every 10 seconds per process, and nothing new is stored.

| Section | From |
|---|---|
| Version | `tracing.Version()`, and `processes` (every running process, its release, host and schema) |
| Licence | `s.Licence` |
| Database | the pool's statistics (as `/metrics`), `pg_database_size`, connections to the database (`pg_stat_activity`), the migration applied and the newest the binary has, long transactions and standby lag (as the upgrade check reads them), via `hagane_health_database` |
| gitdb | `GetVersion` (release, schema, read-only), when the cell has gitdb; nodes and quorum say "not reported" (gitdb has no RPC for them) |
| Valkey, S3, the graph | a probe each, with how long it took: `PING`, a `Get` of a key that isn't there, the graph pool's `Ping` and statistics |
| Workers | `metrics.Run`'s per-worker runs, failures, last success, and now its last error and when (kept in memory beside the counters) |
| Queues | `hagane_metrics_backlog` |
| Runners | `hagane_metrics_runners` |
| Storage | the enterprise's orgs' totals by category |
| Counts | the enterprise's users, bots, agents, orgs and repos |
| Recent errors | the last 50 failures of the process that answered: workers' failed passes (`metrics.Run`) and requests' internal errors, each with its time, message, worker and error text (`metrics.RecordError`) |

The workers' numbers and the errors are the answering process's own; the page says which process that is. With several replicas, Prometheus is still where the cell-wide picture is.

## Operations for the passkey gate

The `ent-passkeys` branch adds a passkey confirmation for sensitive admin operations. On `ent-all` these use it (`x-passkey: required`; not step-up, which sec-stepup keeps for security settings):
- `setEnterpriseStorage`, `setOrgStorageQuota` and `deleteOrgStorageQuota`: lowering a limit can stop an org's pushes at once.

`getEnterpriseHealth` shows the cell's internals (database size, errors) but changes nothing; it shouldn't need a passkey.

## Decisions taken

For Dan to review:

1. **"Instance admin" is the operator plus enterprise owners.** Hagane has no instance-admin role. The instance default is an environment variable (`HAGANE_ORG_STORAGE_QUOTA`), and the health page is an enterprise operation in the owner role, as the licence (the cell's) already is. On a cell with several enterprises (SaaS), every enterprise owner would see the cell's database, queues and errors; that needs an operator-only role before SaaS.
2. **No limit by default.** `HAGANE_ORG_STORAGE_QUOTA` unset means no org total, so upgrading changes nothing.
3. **The warning is at 80%**, per enterprise, with one level of warning and one of full.
4. **Org owners can't raise their own limit**; enterprise owners set it.
5. **Each category counts as its per-feature quota does**, so deduplicated LFS objects count once per repo that links them, and artifacts and caches stay with the org their run was in after a transfer.
6. **Soft-deleted repos count until they are purged.**
7. **Triggers keep the counters**, on an (org, category) row each. Uploads in one org at once queue on that row for the rest of their transaction. The writes it covers are already short and mostly serialized per repo.
8. **The org check is before an upload, not inside its transaction**, so concurrent uploads can overshoot the total by what they carry. The per-feature quotas stay exact.
9. **Over the limit, Hagane's own git writes still work**: merges, web edits, reverts. Only pushes and uploads are refused, and ref deletes in a push go through.
10. **Imports aren't refused.**
11. **The API refusal reuses 409 `quota`**, the code the per-feature quotas give, so clients that handle one handle both. LFS uses 507.
12. **Reconcile 50 orgs a minute**, each at most hourly; the job is leader-run and the reconcile is safe to run twice.
13. **Warnings go to the org's owners' inboxes only, not mailed**, like other access entries.
14. **Health is read on request, cached 10 seconds per process**, and stores nothing; workers' figures and recent errors are the answering process's.
15. **Recent errors are an in-memory ring of the last 50 worker failures and request internal errors**, recorded where they happen (`metrics.RecordError`, from `metrics.Run` and `internalError`), not by wrapping the log handler: wrapping slog's default handler either deadlocks or changes the log's format. Each keeps only its time, message, worker and error text.

## Not done

- **gitdb's repo sizes and its nodes and quorum.** gitdb needs an admin RPC for each (`GetRepoSizes`, `GetCluster`). Until then `git` is 0 on a real cell and the health page says gitdb's nodes aren't reported. `*gitdb.Git` implements `GitSizes` once the RPC exists.
- An operator CLI for per-org overrides; enterprise owners use the API.
- Mailing the warnings.
