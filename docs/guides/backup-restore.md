# Backups and restore

Hagane keeps its data in four PostgreSQL databases: its own, the security signals', the code graph's, and gitdb's. Object storage holds the rest: attachments, release files, Actions artifacts, LFS files and images. A restore must bring the four databases back to **one moment**, so that what one names, the others still have. This guide covers making that moment restorable, watching that it is, and restoring to it ([design](../design/backup-restore.md)).

## What you set up

**PostgreSQL backups, for each of the four databases.** Hagane doesn't take them; WAL-G (gitdb's choice) or pgBackRest does. For each database's cluster:

- `archive_mode = on`, an `archive_command` that ships WAL to your bucket, and `archive_timeout = 60s`, so a quiet database's WAL still reaches the bucket within a minute;
- a base backup at least nightly, kept for longer than `HAGANE_BACKUP_WINDOW`. `pg_basebackup` can't take one of the code graph's cluster: it sends files as tar, and pgGraph's file names are longer than tar allows. WAL-G and pgBackRest copy the files themselves (`pg_backup_start`, then `pg_backup_stop`), which works;
- gitdb's own repo bundles, as gitdb's `docs/ops/backup-restore.md` says.

When Hagane's three databases share one cluster (the default: `hagane_signals` sits beside Hagane's database, and a small install puts the graph's there too), that cluster's one WAL archive covers all three.

**The right to name restore points.** `pg_create_restore_point` is a superuser's unless granted. `hagane migrate` grants it to the migrator when the migrator is a superuser. Otherwise it leaves a notice, and you run, as a superuser, in each database:

```sql
GRANT EXECUTE ON FUNCTION pg_catalog.pg_create_restore_point(text) TO <the migrator>;  -- Hagane's, the signals' and the graph's
GRANT EXECUTE ON FUNCTION pg_catalog.pg_create_restore_point(text) TO gitdb_owner;     -- in gitdb's
```

**Where the base backups are listed**, so Hagane can check that one exists. Without it, Hagane sees only the WAL archive, and a cut with no base backup before it would still be called restorable. For each database, `HAGANE_BACKUP_BASE_<DATABASE>` (`HAGANE`, `SIGNALS`, `GRAPH`, `GITDB`) names its catalog:

| Setting | Reads |
|---|---|
| `wal-g:s3://bucket/prefix` | WAL-G's backups at `WALG_S3_PREFIX`: the stop sentinel it writes once each base backup is complete |
| `pgbackrest:s3://bucket/prefix#stanza` | pgBackRest's repository (`repo1-path`): the stanza's `backup.info`, leaving out backups it marked damaged |
| `archive:s3://bucket/prefix` | a WAL archive of plain files, from an `archive_command` such as `cp` or `aws s3 cp`: the backup history files Postgres archives at the end of every base backup |

Any of them may be `file:///path` instead of `s3://`. Databases sharing a cluster share its catalog: give each of them the same setting. `HAGANE_BACKUP_S3_ENDPOINT`, `HAGANE_BACKUP_S3_PATH_STYLE=1` and `HAGANE_BACKUP_S3_REGION` set up the s3:// ones, or `?endpoint=…&path_style=1&region=…` on one location; `AWS_*` gives the credentials, read-only being enough. gitdb's catalog is its WAL-G bucket. Catalogs are read every 10 minutes.

**The anchor bucket** (`HAGANE_AUDIT_ANCHOR_BUCKET`, under object lock), if you have one: each cut's manifest goes there too. The database's own record of its cuts goes back in time with a restore; the manifest doesn't.

## Cuts

Every hour, one server makes a **cut**: a restore point named `hagane-<time>` (such as `hagane-20261226T100000Z`) in each of the four databases. A cut is **restorable** once every database's WAL archive has the segment that holds its point, and every database whose catalog Hagane reads has a base backup that ended before it, on its timeline or an earlier one. Restoring to a cut means `recovery_target_name = 'hagane-…'` in each database, which is exact and needs no agreement between four clusters' clocks. A restore can also land on any time between cuts (`recovery_target_time`): what bounds the loss is the WAL archive, not the cut interval.

| Setting | Default | |
|---|---|---|
| `HAGANE_BACKUP_CUT_INTERVAL` | `1h` | how often a cut is made; `off` for none |
| `HAGANE_BACKUP_WINDOW` | `14d` | how far back restores reach: cuts are kept this long, and so are deleted blobs |

**Deleted blobs wait out the window.** A database restored to a moment still names the blobs deleted after it, so a blob is deleted from object storage only once it has been garbage for `HAGANE_BACKUP_WINDOW`. The Actions cache's are deleted at once: a restore rebuilds the cache rather than restoring it. This works on any S3-compatible store, Garage and directories too, without bucket versioning. Budget storage for two weeks of deletions.

**So do deleted images.** A manifest someone deleted stays in the storage registry for the window, and `hagane registry-forget` forgets a layer only a day after the window has passed since no image had it. Run the storage registry's own garbage collect only after `registry-forget`, as before: it then removes nothing a restore within the window could still name.

## Watching it

```sh
hagane backup status
```

It uses `serve`'s settings. It prints each database's WAL archive, its base backups (how many, the newest and the oldest, or `unchecked` without a catalog), and the cuts inside the window, with what each is missing, if anything. It fails unless every database can be restored.

| Metric | |
|---|---|
| `hagane_backup_restorable_age_seconds` | how far behind now a restore of every database could land: **the RPO**. -1 when one can't be restored at all |
| `hagane_backup_cut_age_seconds` | the age of the newest restorable cut; -1 when none is |
| `hagane_backup_wal_behind_seconds{database}` | how much of each database's WAL isn't archived yet |
| `hagane_backup_archiving{database}`, `hagane_backup_archive_failed{database}` | whether it archives, and its failed attempts |
| `hagane_backup_cuts_total{result}` | cuts made, complete or not |
| `hagane_backup_base_age_seconds{database}` | the age of its newest base backup; -1 when its catalog lists none or can't be read. Only databases with a catalog |
| `hagane_backup_base_reach_seconds{database}` | the age of its oldest: a restore can't land before it. Below `HAGANE_BACKUP_WINDOW`, the window promises more than the backups keep |

The alerts in `deploy/observability/hagane-rules.yaml` (group `hagane.backup`) page when a database can't be restored or is more than 10 minutes behind, and warn when archiving fails, the newest restorable cut is over 3 hours old, or a database's newest base backup is over 36 hours old. A database with no base backup at all can't be restored, which pages.

## Restoring

A restore brings all four databases back to one cut, then **reconciles**: it settles every place where one store names another's data, and makes sure no security decision taken after the cut is undone. Nothing serves until reconcile has run. A server that starts on a database restored but not reconciled finds, in the anchor bucket, a cut newer than any its database knows, and refuses to start, saying so.

Pick the cut: the newest restorable one before the damage (`hagane backup status` lists them). Then, in order:

1. **Stop every Hagane process**: servers, workers, the search nodes and the code graph's. Then stop gitdb's writes as its `docs/ops/pg-pitr.md` says: routers to zero and the reconciler stopped. Its nodes may stay up. Nothing must write while the databases go back.
2. **Save the tail**, if the damaged databases can still be read:

   ```sh
   hagane restore save-tail --cut hagane-20261226T100000Z --out tail.json
   ```

   It keeps the audit records and signals written from an hour before the cut on, and every counter (issue numbers, sequences), in `tail.json` and in the anchor bucket under object lock. If the database can't be read, go on without it: the restore then replays nothing, every counter jumps by a million, and the audit log's records after the cut survive only in your SIEM's copies of the audit stream.
3. **Keys first.** OpenBao, or `HAGANE_SECRETS_KEY_FILE`, is never restored to before the newest data it encrypted: it only gains versions, so the newest serves an older database. Restore it to its latest, if it was lost too.
4. **Restore the four databases to the cut**, each with its base backup from before the cut and `recovery_target_name = 'hagane-20261226T100000Z'`, `recovery_target_action = 'promote'`. With WAL-G: `wal-g backup-fetch <data dir> <backup>` (one taken before the cut), `restore_command = 'wal-g wal-fetch %f %p'`, and a `recovery.signal` file. Databases sharing a cluster come back together.
5. **gitdb**: follow its `docs/ops/pg-pitr.md` from step 4: check its schema, bring the reconciler back, and run `gitdb-admin pitr-resync`, so its replicas' refs match its restored Postgres. Then start its routers. (`pitr-resync` and `check --full` need a gitdb from after 2026-12-26: before, both failed on any install, wanting a git home they weren't given.)
6. **Reconcile**, with the same settings `serve` has, first as a dry run:

   ```sh
   hagane restore reconcile --cut hagane-20261226T100000Z --tail tail.json --dry-run
   hagane restore reconcile --cut hagane-20261226T100000Z --tail tail.json
   ```

   Reconcile answers gitdb's authorization questions itself while it runs (on `HAGANE_AUTHZ_LISTEN`, as `serve` does), since gitdb refuses reads without them and no server is running. Without `--tail`, it takes the newest tail saved in the anchor bucket for that cut. It prints what it found and did, step by step (`--json` for the report as JSON), and keeps the report in `backup_restores`. If a step fails, the restore isn't reconciled and the servers still won't start. Fix what it says and run it again: it does only what's left to do.
7. **Start Hagane.** Then do what reconcile's report asks of you: give the storage registry the new `hagane registry-jwks` and restart it, and start a full sync in each identity provider it names.

### What reconcile does

**Counters.** Each repo's issue and pull request numbers move past what the tail and gitdb's `refs/pull/<n>` show was handed out, so #120 made after the cut never means a second issue. Every sequence (audit record ids, delivery ids) moves past the tail's, or by a million with no tail.

**The audit chain.** Each enterprise's chain gets one `system.restore` record. It links to the head at the cut, and takes the seq after everything the tail and the anchors had, so no seq names two records. It names the cut, the tail, and the anchors the chain no longer reaches. The verifier accepts that one jump, and no other.

**Security never goes back in time.**
- Every browser session ends: everyone signs in again.
- Every signing key is retired, the issuer's, Actions' and the registry's, and a new one signs, so no token signed after the cut still verifies. `hagane rotate-signing-key [actions|registry] --retire-all` does the same by hand.
- The security decisions the tail recorded after the cut are replayed, in order, each audited as `system.restore.replayed`, naming the record it replays. A decision undone later in the tail (a freeze then a thaw, a removal then a re-add) isn't replayed. These are replayed:
  - token, credential and session revocations, and revoked token approvals;
  - deleted agents and bots, and SCIM deprovisioning;
  - removals from orgs, teams, repos and projects;
  - freezes;
  - deleted agent issuers, trust domains, SSH CAs, Actions trust, WAG bindings and workspaces;
  - deleted SSH, deploy and signing keys;
  - each IP allowlist's last change;
  - chat blocks and ended emergency overrides;
  - erasures: purged people, repos and orgs, in gitdb too.
- A SCIM group's change can't be replayed, because the record doesn't say which members changed. The identity provider's full sync settles it.

**The rest, from the databases at the cut:**

| Where | When | What reconcile does |
|---|---|---|
| Repos | gitdb has a repo that Hagane doesn't (made after the cut) | deletes it in gitdb, within gitdb's grace, so it can still be brought back |
| | gitdb deleted a repo after the cut | brings it back |
| | gitdb has no copy of a repo | marks it; its page says the code may be missing |
| Pull requests | gitdb lacks the head or base commit of an open pull request | marks it as needing a push, and tells its author |
| Blobs | an object no row names, written after the cut | queues it for deletion after the window |
| | a row names an object the store doesn't have | lists it |
| Code graph | a branch's graph isn't at gitdb's head, or the branch is gone | queues a build, or the graph's drop |
| Search | every time | every replica rebuilds from Postgres |
| Signals | every time | writes back the tail's signals that the restored database lacks |
| Valkey | every time | deletes every `hagane:` key |

## The drill

```sh
make restore-drill
```

It brings up a demo stack of its own, writes to it, waits for a cut, writes more, then loses it all: it kills Hagane, saves the tail, and restores Postgres to the cut from a base backup and the WAL archive. It runs `pitr-resync` and reconcile, starts Hagane, and checks what came back and what didn't:
- the issue, attachment, LFS file, bot and push from before the cut are back, and main's code graph is at main;
- the issue, LFS file and branch from after it aren't, the branch's graph is gone, the LFS file's blob waits as garbage, and the next issue doesn't reuse the lost one's number;
- the signals recorded after the cut are back;
- `hagane backup status` lists the base backup the restore started from;
- the token revoked and the member removed after the cut stay so;
- the audit chain verifies through the restore record;
- `gitdb-admin check --full` is clean.

It prints the RPO (the cut to the loss) and the RTO (the loss to the first API and git requests served). On a laptop, 2026-12-27, with the demo's data: **RPO 77 s, RTO 14 s**. The RPO here is the cut's age at the loss: a restore to the newest WAL instead of to a cut (`recovery_target_time`) loses at most `archive_timeout`. The RTO grows with the data: replaying WAL from the base backup, and the reconcile steps that read every repo and blob. Run the drill on a copy of your own data to know yours.

## Not yet

- Checking that a base backup is whole: Hagane reads what the catalog says, not the backup's files. `wal-g backup-verify` or `pgbackrest verify` checks those, and a drill on a copy proves them.
