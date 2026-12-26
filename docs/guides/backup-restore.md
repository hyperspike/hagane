# Backups and restore

Hagane keeps its data in four PostgreSQL databases: its own, the security signals', the code graph's, and gitdb's. Object storage holds the rest: attachments, release files, Actions artifacts, LFS files and images. A restore must bring the four databases back to **one moment**, so that what one names, the others still have. This guide covers what is built so far: making that moment restorable and watching that it is. The restore itself, and the check after it, come next ([design](../design/backup-restore.md), slices 2 and 3).

## What you set up

**PostgreSQL backups, for each of the four databases.** Hagane doesn't take them; WAL-G (gitdb's choice) or pgBackRest does. For each database's cluster:

- `archive_mode = on`, an `archive_command` that ships WAL to your bucket, and `archive_timeout = 60s`, so a quiet database's WAL still reaches the bucket within a minute;
- a base backup at least nightly, kept for longer than `HAGANE_BACKUP_WINDOW`;
- gitdb's own repo bundles, as gitdb's `docs/ops/backup-restore.md` says.

When Hagane's three databases share one cluster (the default: `hagane_signals` sits beside Hagane's database, and a small install puts the graph's there too), that cluster's one WAL archive covers all three.

**The right to name restore points.** `pg_create_restore_point` is a superuser's unless granted. `hagane migrate` grants it to the migrator when the migrator is a superuser. Otherwise it leaves a notice, and you run, as a superuser, in each database:

```sql
GRANT EXECUTE ON FUNCTION pg_catalog.pg_create_restore_point(text) TO <the migrator>;  -- Hagane's, the signals' and the graph's
GRANT EXECUTE ON FUNCTION pg_catalog.pg_create_restore_point(text) TO gitdb_owner;     -- in gitdb's
```

**The anchor bucket** (`HAGANE_AUDIT_ANCHOR_BUCKET`, under object lock), if you have one: each cut's manifest goes there too. The database's own record of its cuts goes back in time with a restore; the manifest doesn't.

## Cuts

Every hour, one server makes a **cut**: a restore point named `hagane-<time>` (such as `hagane-20261226T100000Z`) in each of the four databases. A cut is **restorable** once every database's WAL archive has the segment that holds its point. Restoring to a cut means `recovery_target_name = 'hagane-…'` in each database, which is exact and needs no agreement between four clusters' clocks. A restore can also land on any time between cuts (`recovery_target_time`): what bounds the loss is the WAL archive, not the cut interval.

| Setting | Default | |
|---|---|---|
| `HAGANE_BACKUP_CUT_INTERVAL` | `1h` | how often a cut is made; `off` for none |
| `HAGANE_BACKUP_WINDOW` | `14d` | how far back restores reach: cuts are kept this long, and so are deleted blobs |

**Deleted blobs wait out the window.** A database restored to a moment still names the blobs deleted after it, so a blob is deleted from object storage only once it has been garbage for `HAGANE_BACKUP_WINDOW`. The Actions cache's are deleted at once: a restore rebuilds the cache rather than restoring it. This works on any S3-compatible store, Garage and directories too, without bucket versioning. Budget storage for two weeks of deletions.

## Watching it

```sh
hagane backup status
```

It uses `serve`'s settings, prints each database's WAL archive and the cuts inside the window (what each is missing, if anything), and fails unless every database can be restored.

| Metric | |
|---|---|
| `hagane_backup_restorable_age_seconds` | how far behind now a restore of every database could land: **the RPO**. -1 when one can't be restored at all |
| `hagane_backup_cut_age_seconds` | the age of the newest restorable cut; -1 when none is |
| `hagane_backup_wal_behind_seconds{database}` | how much of each database's WAL isn't archived yet |
| `hagane_backup_archiving{database}`, `hagane_backup_archive_failed{database}` | whether it archives, and its failed attempts |
| `hagane_backup_cuts_total{result}` | cuts made, complete or not |

The alerts in `deploy/observability/hagane-rules.yaml` (group `hagane.backup`) page when a database can't be restored or is more than 10 minutes behind, and warn when archiving fails or the newest restorable cut is over 3 hours old.

## Not yet

- Restoring: the runbook, saving the audit log's tail, and the reconcile step that settles what the databases disagree on (slice 2), with sessions, keys and numbers (slice 3), and the drill that measures RPO and RTO (slice 4).
- Image layers: the storage registry's garbage collect doesn't wait out the window yet. Run it no more often than the window, or not at all, until it does.
- Checking base backups: Hagane sees how far each WAL archive reaches, not whether a base backup older than the cut exists. WAL-G's and pgBackRest's own checks watch that.
