# Backup and restore (roadmap #11)

Status: agreed 2026-12-26, with the answers under [Decided](#decided). Slice 1 built ([below](#built)); the guide is [docs/guides/backup-restore.md](../guides/backup-restore.md).

A buyer's first operations question is "how do you get us back?", and DORA asks for recovery that is tested and timed. Hagane's data is in seven places, and each already has, or can have, its own backup. What's missing is one procedure that brings them back **to the same moment**, and a check that what comes back agrees with itself. GitHub Enterprise Server's backup service says it plainly: a replica is not a backup. This design is about the backup.

## What there is to bring back

| Store | What's in it | Its own backup today | After a restore |
|---|---|---|---|
| Hagane's Postgres (`HAGANE_DATABASE_URL`) | everything that isn't code: issues, pull requests, permissions, credentials, the audit log and its hash chain, settings | none of ours; any Postgres PITR | restored to the point |
| The signals database (`hagane_signals`) | sightings, refusals, `auth.grant`, the signals' hash chain | none | restored to the point |
| The code graph's database (`HAGANE_GRAPH_DATABASE_URL`) | graphs per commit, embeddings, findings, reference packages | Codeboard's pgBackRest drill, before it moved in | restored to the point, then rebuilt where it disagrees |
| gitdb | refs and their history in its Postgres; objects on its nodes | **built**: WAL-G PITR of its Postgres, encrypted git bundles per repo every hour, a daily restore test (gitdb's `docs/ops/backup-restore.md` and `docs/ops/pg-pitr.md`) | Postgres to the point, then `pitr-resync`; bundles only if replicas are lost |
| Object storage (`HAGANE_BLOB_URL`, LFS, the registry's storage) | attachments, release files, Actions artifacts, LFS files, image layers | the bucket's own durability | nothing to restore, if nothing it needs was deleted (below) |
| The audit anchor bucket | each enterprise's chain heads, under compliance-mode object lock | object lock, 7 years | never restored: it is what the restore is checked against |
| OpenBao, or `HAGANE_SECRETS_KEY_FILE` | the keys that encrypt secrets and sign tokens | Bao's Raft snapshots | **never taken back in time** (below) |

Derived, and rebuilt rather than restored: the search index (`HAGANE_SEARCH_DIR`), Valkey (caches, rate-limit buckets, wake-ups), the Actions cache.

## Decisions proposed

### 1. A restore lands on a cut

Every hour by default (`HAGANE_BACKUP_CUT_INTERVAL`), the worker makes a **cut**: it calls `pg_create_restore_point('hagane-<time>')` in each of Hagane's three databases, asks gitdb for the same in its own (a new gitdb RPC, `CreateRestorePoint`, which returns its Postgres LSN and timeline), and writes a manifest to the anchor bucket under object lock. The manifest names the time, each database's LSN and timeline, and gitdb's.

A cut isn't one transaction across four clusters: nothing could make it one. The few milliseconds between its four points are a seam the reconcile step (§3) closes, as it closes every other disagreement. What the cut gives is exact targets (`recovery_target_name`), no reliance on four clusters' clocks agreeing, and something to check continuously.

Restoring to any other time T (between cuts) is allowed too, with `recovery_target_time`; the reconcile step is the same. So the cut interval doesn't bound what a restore loses: the WAL archive does. Cuts are the named, checked targets, for the drill and for restoring to "before the bad migration" without reading four clusters' clocks.

### 2. "Restorable" is checked all the time, not on the day

Each cut is **restorable** when every database has a base backup older than it and an unbroken WAL archive up to it. The worker checks each new cut against the archive (WAL-G's `backup-list` and `wal-verify`) and records it.

- `hagane_backup_restorable_age_seconds`: how far behind now the WAL archives of all four databases reach, unbroken, from a base backup: the latest time a restore could land on in every store. **This is the RPO**, as one number; the alert pages past twice `archive_timeout`.
- `hagane_backup_cut_age_seconds`: the age of the latest cut restorable in every store; the alert pages past twice the cut interval.
- `hagane backup status` prints each store's latest restorable cut and what's missing from the others.

### 3. A restore ends in a reconcile, and Hagane doesn't serve until it's clean

`hagane restore reconcile [--dry-run]` runs after the databases are back, before anything serves. It reads every place where one store names another's data, and settles each disagreement one way, always the same way:

| Where | Disagreement | Settled by |
|---|---|---|
| Repos | in gitdb, not in Hagane (made after the point) | soft-deleted in gitdb, with its grace, so they can be brought back by hand |
| | in Hagane, not in gitdb (only when replicas were lost and bundles are older) | the repo is marked `restore_incomplete`; its page says so |
| Pull requests | head or base commit missing in gitdb | the pull request is marked as needing a push; its author is told |
| Refs Hagane wrote (`agent/<login>/<n>`, merge-queue refs, `refs/pull/<n>/*`) | ahead of Hagane's idea of them | gitdb's `pitr-resync` already sets them to its Postgres; Hagane re-reads |
| Blobs | a row names a key that isn't there | listed; with §4 this doesn't happen inside the window |
| | a key no row names (written after the point) | queued in `blob_garbage`, deleted after the window |
| Code graph | a graph at a commit gitdb lacks | dropped |
| | a branch head with no graph | queued for a build |
| Search | everything | rebuilt from Postgres |
| Valkey | everything | flushed, and every process restarted, so in-process caches go too |

It prints what it found and what it did, and records it in the audit log (§6).

### 4. Nothing leaves object storage until it's older than the restore window

Blob keys are already written once (`attachments/<repo>/<uuid>`, `lfs/<enterprise>/<uuid>`) and deleted through `blob_garbage`. A database restored to T still names the blobs deleted after T, so `blob_garbage` gets a `not_before`: a key is deleted only once it has been garbage for longer than the restore window. This works on every S3-compatible store, Garage and directories too, where bucket versioning doesn't. The registry's own garbage collect (`registry-forget`, then distribution's) waits the same way.

The window is the PITR retention of Hagane's databases: 14 days by default (`HAGANE_BACKUP_WINDOW`). gitdb keeps 30 days of its own; a restore of the whole install reaches back as far as the shorter of the two, and `hagane backup status` says which.

### 5. Security state never goes back in time

Restoring to T brings back what was true at T: a token revoked after T is live again, a member removed after T is a member, a frozen agent is unfrozen, a signed-out session is signed in. A restore must not undo a security decision. So reconcile, after its table:

1. **Ends every browser session** and every OAuth grant's refresh: everyone signs in again.
2. **Retires every signing key** (Actions', the registry's, the issuer's) and makes new ones, so no token Hagane signed after T, which the database no longer knows, still verifies. Today `rotate-signing-key` keeps the previous key; this needs a `--retire-all`.
3. **Replays the security decisions recorded after T** in the audit tail (§6): credential revocations, deprovisioning, removals from orgs and teams, freezes, IP allowlist changes, issuer and trust-domain deletions, ruleset tightening. Each is re-applied as the `system:restore` principal, audited, and naming the record it replays.
4. **Asks every SCIM provider for a full sync**, which settles membership from the IdP whatever the tail says.

Erasure follows the same rule: a purge or crypto-shred after T is replayed, so a restore never brings back what was erased.

Keys go the other way: OpenBao and the secrets key file are never restored to before the newest data they encrypted. They only gain versions, so a newer Bao serves an older database; an older one can't read a newer database's secrets. They are backed up separately, and the runbook restores them first, to their latest.

### 6. The audit log keeps what happened after the point

The audit log's chain is anchored in object storage, so after a restore to T the anchors go on past the database's last record: exactly what tampering looks like. And the records after T describe things that did happen, which DORA wants kept.

- **Before** the databases are restored, if the damaged one can still be read, `hagane restore save-tail --after <cut>` copies its audit and signals records after the point to the anchor bucket under object lock, with their chain links. If it can't be read, the audit streams' SIEM copies are the only record, and the restore says so.
- **After**, reconcile appends one `system.restore` record to each enterprise's chain. It links to the head at T, and names the cut, the anchors after T that the chain no longer reaches, and the saved tail. The verifier accepts a chain that skips those anchors only through such a record.
- The saved tail is what §5 replays, and what §7 numbers past.

The signals chain does the same.

### 7. Numbers handed out after the point aren't handed out again

Issue #120 made after T may be in a commit message, a link or a chat. After the restore, the next issue must not be #120 again. Reconcile moves every counter past what was handed out after T: each repo's issue and pull request number, from the saved tail and from gitdb's `refs/pull/<n>/*`; and each sequence or id that leaves Hagane (audit record ids, webhook delivery ids, stream positions), past the tail's highest, or by a fixed gap of a million when there is no tail. SIEMs then never see one id with two meanings.

Webhooks and notifications after T are not sent again: they are in the tail, not the outbox. Those pending at T are sent again, each with its original delivery id, which receivers already dedupe on.

### 8. The drill is a test, and its numbers are what we publish

`make restore-drill`, on the compose stack:

1. writes probes into every store (an issue with an attachment and an LFS file, a push, a graph, a signal, an audit record);
2. waits for a cut;
3. writes more: a second issue, a deleted attachment, a revoked token, a removed member, a push;
4. kills everything, saves the tail, restores to the cut, reconciles;
5. checks that the first probes are all there, the second issue's number isn't reused, the deleted attachment is back, the revoked token and the removed member stay revoked and removed, the audit chain verifies through the `system.restore` record, and `gitdb-admin check --full` is clean.

It reports the RPO (time from the cut to the kill) and the RTO (time from the kill to the first served request). Those numbers, and how they grow with data, go into the published RPO and RTO.

## Built

Slice 1, 2026-12-26: Hagane 00200, the signals database's 0005 and the graph's 00070, with gitdb 0045 (`AdminService.CreateRestorePoint` and `GetWALArchive`). It differs from §1, §2 and §4 here:
- **What "restorable" checks.** A cut is restorable when every database's `pg_stat_archiver` has archived the segment holding its point. Hagane can't see the base backups, so WAL-G's or pgBackRest's own checks must watch those; `wal-verify` from Hagane would mean running WAL-G in it.
- **The RPO metric** is the worst of the databases' unarchived WAL, as a time: zero when a database's current segment is its last archived one, else the age of its last archive. A cut's age is a second metric.
- **gitdb's second RPC**, `GetWALArchive`, lets each server read gitdb's archive every minute without making a restore point.
- **Databases on one cluster** each get the cut's point under the same name. WAL is the cluster's, so a recovery stops at the first of them, a few milliseconds apart.
- **Manifests** go to `backup/cuts/<name>.json` in the anchor bucket, locked for the window plus a day. Without the bucket, the database is the only record.
- **The Actions cache's blobs** don't wait out the window: they are rebuilt, not restored.
- **The registry's garbage collect** doesn't wait yet; that's left for slice 2.

Slices 2 and 3, 2026-12-26: Hagane 00210 and 00211, the signals database's 0006 and the graph's 00071. They differ from §3, §5, §6 and §7 here:
- **The gate.** A server refuses to start on a database restored but not reconciled. It knows by comparing: a database claims each cut before the cut's manifest reaches the anchor bucket, so the bucket never holds a newer cut than the database knows, unless the database went back. Reconcile records the newest cut it made unreachable (`backup_restores.superseded_through`), and only a reconcile whose steps all passed opens the gate. Without the bucket there is no gate, only the runbook.
- **The tail** starts an hour before the cut: an audit record's `at` is its transaction's start, so one committed after the point can say it began a little before. Reconcile keeps only what comes after the restored chain's head. The tail also keeps every counter: `issue_numbers` and every sequence's last value.
- **Repos deleted in gitdb after the cut** are brought back (gitdb's `RestoreRepo`, within its grace). §3 had them marked `restore_incomplete`; that's now only for a repo gitdb has no copy of. Orgs in gitdb that Hagane doesn't know are left alone: another forge may share the gitdb.
- **Refs Hagane wrote** need nothing from reconcile: `pitr-resync` sets them to gitdb's restored Postgres, and Hagane reads them through gitdb.
- **The code graph** is settled only in repos that have a graph: a branch whose graph isn't at gitdb's head is queued for a build, and a gone branch's graph for its drop. A repo with no graph gets none from a restore.
- **Search** rebuilds because reconcile marks the change log trimmed up to now (`search_index.trimmed`). Every replica then rebuilds when it next looks. It doesn't depend on the restored database's transaction ids being behind the index's.
- **Signals** after the cut are written back from the tail, with their ids. The signals' own chain is the hourly digest in the audit chain (§6), which the restore record covers.
- **No OAuth refresh tokens exist** to end. WAG credentials live 15 minutes, and a WAG binding removed after the cut is replayed.
- **The replay** covers the decisions the audit records carry enough to redo. A decision undone later in the tail isn't replayed: a freeze then a thaw, or a removal then a re-add. Of IP allowlists, each list's last change is replayed. Three records don't say enough:
  - `team.member.*` named only the team. It now names the principal too, from 00211 on.
  - `scim.group.*` gives only counts of members. The identity provider's full sync settles it.
  - `user.sessions.revoked` gives only a count. Every session ends anyway.
- **SCIM full sync** can't be asked for: providers push, so reconcile names each provider to start one in.
- **The restore record's seq** is the tail's highest seq or the bucket's highest anchor, whichever is larger, plus one. With no tail it is the head or the highest anchor plus the gap. The verifier accepts a jump only at a `system.restore` record written by the system. A second run of reconcile writes nothing twice: it finds its restore record and the records it replayed.
- **Signing keys in OpenBao** can't be deleted from Transit. Hagane keeps the oldest version it still publishes (`signing_key_floors`), and retiring every key raises it to the newest.

## Published RPO and RTO (proposed targets)

| Losing | RPO | RTO |
|---|---|---|
| A Postgres member, a gitdb node, a zone | 0: replicas, not backups | minutes (Patroni, gitdb's heal) |
| A bad migration or a mass change: restore to just before it, within 14 days | `archive_timeout`, about a minute | under 2 hours for a mid-sized install, measured by the drill |
| Every gitdb replica of some repos | those repos' pushes since their last bundle, at most 1 hour (gitdb's `backup_interval`) | bundle download plus `index-pack`, per repo |
| Object storage | the bucket's own durability; replicate it to another region for more | as long as replication takes to fail over |

## Slices

1. **Cuts and status.** The cut worker, the manifests, gitdb's `CreateRestorePoint` (in gitdb), `hagane backup status`, the restorable-age metric and its alert, `blob_garbage.not_before`. One migration.
2. **Restore and reconcile** (built). `save-tail`, the runbook (stop, keys first, the four databases to the cut, `pitr-resync`, reconcile, start), and reconcile's table (§3) with `--dry-run`.
3. **Security, numbers and the chain** (built). §5 to §7: sessions, `--retire-all`, the replay, the SCIM sync, the counters, the `system.restore` record and the verifier's acceptance of it.
4. **The drill** (built). `make restore-drill` and the measured numbers in the guide.

A restore guide (`docs/guides/backup-restore.md`) grows with each slice.

## Not doing

- **Restoring one org or one repo back in time.** A single repo's code already comes back with `gitdb-admin restore`. Taking one org's issues and settings back while the rest go on is a different product, closer to export and import (#12), which reuses this design's reading of the stores.
- **Backing up Valkey, the search index or the Actions cache.** They're rebuilt.
- **Running the Postgres backups ourselves.** WAL-G (gitdb's choice) or pgBackRest does that; Hagane sets restore points, checks the archive, and reconciles. The compose stack and the Helm chart ship WAL-G set up for all four databases.

## Decided

Dan, 2026-12-26:
1. **Cuts every hour** by default, configurable. Restores to a time between cuts still lose only what the WAL archive hadn't taken.
2. **A 14-day window**: Hagane's databases' PITR retention, and how long deleted blobs stay.
3. **A restore signs everyone out.**
4. **With no tail to save, the restore goes ahead**, replaying and numbering from gitdb and with the fixed gap, and its `system.restore` record says no tail was saved.

Slice 4, 2026-12-26: `make restore-drill` (`deploy/compose/restore-drill.sh`, with `docker-compose.drill.yml`). It differs from §8:
- **Its stack** is the demo's, on ports of its own (project `hagane-drill`). All its databases share one Postgres, which archives WAL to a volume with `cp`, not WAL-G. It takes a base backup with `pg_backup_start`, a copy and `pg_backup_stop` before writing its probes (`pg_basebackup` fails on pgGraph's file names, too long for tar), and cuts every minute. Restoring is the guide's runbook with WAL-G's two commands replaced by copies.
- **Its probes** before the cut are an issue with an attachment, an LFS file, a bot's token, dave's membership in acme, a push, and main's code graph. After the cut: a second issue, a second LFS file, the token revoked, dave removed, a branch pushed and its graph built, and the signals recorded. Since the drill's databases share one cluster, its graph comes back to the cut with the rest. So the check is that main's graph is at main and the branch's is gone, not that reconcile rebuilt them. It deletes no attachment, which the API can't do.
- **"Kills everything"** kills Hagane's server and stops gitdb's. The other containers share Hagane's network namespace, so its container stays up.
- **What the drill found.**
  - gitdb refuses reads without Hagane's authz, so reconcile serves it while it runs.
  - `pg_basebackup` can't back up a pgGraph cluster.
  - gitdb-admin's `check --full` and `pitr-resync` never worked: they gave gitexec no git home. `check --full` also checked I1 against a quorum of 2 whatever `write_quorum` was. Both are fixed in gitdb.
  - Its first run: RPO 74 s, RTO 27 s. With the probes of 2026-12-27, counting git as served too: RPO 77 s, RTO 14 s.

Base backups, 2026-12-26 (no migration). The slice-1 gap: Hagane couldn't see base backups. It now reads each database's catalog (`HAGANE_BACKUP_BASE_*`): WAL-G's stop sentinels, pgBackRest's `backup.info`, or, for a plain WAL archive, the backup history files Postgres archives. A cut is then restorable only once a base backup ended before its point (stop LSN at or before it, on its timeline or an earlier one). A database whose catalog lists none counts as not restorable at all. A catalog that can't be read holds up the marking until it can. Catalogs are read every 10 minutes and their files cached, since sentinels and history files don't change. Two new metrics, `base_age` and `base_reach`, and an alert at 36 hours. Without a catalog, a database is "unchecked", as before, and `serve` warns about it. The drill uses the history-file catalog.

