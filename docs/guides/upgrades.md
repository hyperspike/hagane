# Upgrading

Hagane upgrades one release at a time, and checks the cell before anything
changes. The design is [maintenance and upgrades](../design/maintenance-and-upgrades.md).

## The check

Run the new release's binary with the cell's config (the same `HAGANE_*`
variables serve has), before migrating anything. forge-operator runs it
for you.

```
hagane upgrade check            # a table, then the plan
hagane upgrade check --json     # the same, for tools
hagane upgrade plan             # only the steps
```

`--summary-file FILE` also writes the plan and the results that didn't
pass, blocks first, as JSON of at most 4 KiB. forge-operator passes
`/dev/termination-log`, so it reads the answer from the pod's status rather
than its log.

If OpenBao's certificate is signed by a private CA, set
`HAGANE_BAO_CA_FILE` to it (a PEM bundle), or the check's Bao probe, and
serve's secrets, fail.

It only reads. It ends with a plan, also given by the exit code:

| Plan | Exit | What to do |
|---|---|---|
| online | 0 | migrate, then roll |
| maintenance | 10 | drain, migrate, roll, end the window |
| blocked | 1 | fix what blocks, and check again |

## What it checks

- **Version path:** every running process (from `processes`, seen in the
  last 5 minutes) is a release the new one upgrades from. Older ones
  block: upgrade through the releases in between first. Newer ones also
  block, because going back isn't supported. More than two releases
  running is a warning: finish the last roll.
- **Schema, for Hagane's, the signals' and the graph's databases:** the
  migrations still to run, each marked expand, contract or offline. An
  offline one makes the plan maintenance. A contract one blocks while a
  process without its expand still runs. A database ahead of the binary
  means the binary is older than the cell's, and blocks.
- **Postgres:** 15 or newer, the extensions the migrations create, and the
  migrator's right to create. Transactions open for over a minute, standby
  lag over 10 seconds, and the size of every table a pending migration
  rewrites are warnings.
- **gitdb:** its schema, from gitdb's `GetVersion`, must be at least the
  oldest this release works with (46 now). A gitdb that's older, or doesn't
  answer, blocks: upgrade gitdb first. Routers older than gitdb's schema (an
  unfinished rollout) and a read-only that gitdb-admin turned on are
  warnings.
- **Backups:** every database can be restored to within the last hour
  (`hagane backup status`), and the newest cut is under 15 minutes old.
  `--allow-no-backup` turns a cell without backups from blocked into a
  warning.
- **Restore:** no restore is waiting to be reconciled.
- **Config:** `HAGANE_DATABASE_URL` and `HAGANE_MIGRATE_DATABASE_URL` are
  set. A `HAGANE_*` variable the release doesn't read, or has renamed, is a
  warning.
- **Services:** Valkey, Bao and the registry answer, when configured. The
  results cache's Valkey only warns.
- **Work in flight:** running imports, graph builds and org exports. They
  resume afterwards, so these are warnings.
- **Maintenance:** a plan that needs a window, while the cell is already in
  one for something else, blocks.

## The steps

An online plan:

```
1. hagane migrate
2. roll Hagane's API replicas, then the search nodes
3. roll the registry (hagane registry)
```

A maintenance plan puts `hagane maintenance on --drain 10m --reason
"upgrade to <release>" --wait` first and `hagane maintenance off` last.
When gitdb is configured, upgrading it comes first. See
[maintenance mode](maintenance.md) for what people see in the meantime.
