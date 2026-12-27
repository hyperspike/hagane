# Maintenance mode

Hagane can stop writing while it keeps serving reads: pages, the API's
reads, clones and fetches, LFS downloads and image pulls. Use it for a
Postgres major upgrade, a failover, or a migration marked `-- hagane:offline`.
The design is [maintenance and upgrades](../design/maintenance-and-upgrades.md).

## Turning it on and off

As the schema owner (`HAGANE_MIGRATE_DATABASE_URL`), from anywhere that
reaches the database. forge-operator runs these for you.

```
hagane maintenance on --reason "Postgres 18 upgrade" --until 30m --wait
hagane maintenance status
hagane maintenance off
```

- `on` drains first, for `--drain` (10 minutes by default; `--drain 0` for
  read-only at once). While draining, people's and agents' writes are
  refused, and nothing new starts: no Actions job is handed out, nothing
  merges, imports or is delivered. Running jobs finish and report.
- With `--wait`, the command waits until the cell is read-only. That is as
  soon as no Actions job runs, or at the drain's end.
- `--until` is when you expect writes back. It's shown to people and sent
  as `Retry-After`. It ends nothing: `off` does.
- Every enterprise's audit log gets `system.maintenance.started` and
  `system.maintenance.ended` (and `changed` in between), with the reason
  and who (`HAGANE_OPERATOR`, or the OS user).

Every process follows within a moment (`NOTIFY hagane_maintenance`), and
within 5 seconds at most.

## What people see

- Writes are `503` with the code `maintenance`, the reason and
  `Retry-After`. Every response carries `Hagane-Maintenance: draining` or
  `read-only`, and `GET /api/v1/meta` says the mode, the reason and the
  times.
- `git push` is refused with the reason, over HTTP and SSH. LFS uploads,
  locks and image pushes are refused with 503, which their clients retry.
  SCIM gets 503 with `Retry-After`, which IdPs retry.
- Signing in is refused until writes are back. Signing out only clears the
  browser's cookie, and the response says so.
- Search falls back to Postgres while the search nodes can't record their
  heartbeats.

## Without the row: HAGANE_READ_ONLY, and the database itself

- `HAGANE_READ_ONLY=on` makes a process read-only whatever the row says.
  Use it to serve from a database that can't be written, such as a standby,
  or the old cluster during `pg_upgrade`, where the row itself can't be set.
- A process also goes read-only by itself while Postgres is in recovery, or
  for 30 seconds after Postgres refuses a write as read-only (25006). So a
  switchover gives clean 503s rather than 500s.

## What keeps running

- Clone auditing, into the signals database, while that can be written.
- Each process's heartbeat (`processes`), so `hagane upgrade check` still
  sees the fleet.
- While draining: the audit log's anchors, deliveries and pruning, backup
  cuts, inboxes from changes already made, and Actions housekeeping.

Everything else pauses, and its metrics count passes as `paused`.
`hagane_maintenance_mode` is 1 while draining and 2 while read-only, and
`HaganeWorkerStalled` is quiet while it's above 0. `HaganeMaintenanceOverrun`
fires when `--until` has passed. `/readyz` stays ready, while
`/readyz?write=1` isn't.

## Not covered yet

- gitdb's own read-only, for gitdb-native tokens and SVIDs, which don't
  ask Hagane (M3).
- Signing in during the window, with sessions kept in Valkey (M2).
- The SPA's banner (M2).
