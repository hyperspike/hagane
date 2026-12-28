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
- `status --json` prints the same as JSON, for tools: `mode` (`off`,
  `draining` or `read-only`), `reason`, `started_by`, `started_at`,
  `read_only_from` while draining, `writes_back_by`, and, when
  `HAGANE_GITDB_ADDR` is set, `gitdb` with its `read_only`, `source`,
  `reason` and `since` (or an `error` when gitdb couldn't say).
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
- The web UI shows a banner on every page with the reason and `--until`.
  Comment boxes are read-only, and commit buttons are disabled. Other
  buttons get the 503 and show its message.
- Signing in and out work throughout, through Valkey (next section).
- Revoking a session or a token works throughout too, in the UI and the API,
  and takes effect on every replica at once.
- Search falls back to Postgres while the search nodes can't record their
  heartbeats.

## Signing in during the window

While the database can't be written, signing in keeps the new session in
Valkey (`hagane:win:`), and every replica reads it there. Signing out and
revoking go on a deny list there, which every request checks. When the cell
can write again, one replica writes it all to Postgres within a few seconds:
the sessions, the revocations, and their audit records, in order. A flush
cut off part way is resumed.

- Only people already linked to the provider can sign in. Nobody new is
  provisioned until writes are back, and the email kept for them isn't
  updated.
- The deny list must survive a Valkey restart, so Valkey needs AOF
  (`appendonly yes`) for the window. `hagane maintenance on` warns when it
  isn't set, or when there's no Valkey (`HAGANE_VALKEY_URL`). Without Valkey,
  signing in is refused until writes are back, and signing out only clears
  the browser's cookie.
- Sessions made during the window don't appear under Settings › Sessions
  until the flush. They end by signing out in their own browser.
- SAML single logout started by the IdP waits until writes are back.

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

## gitdb

Pushes made with gitdb's own credentials (its tokens and SPIFFE SVIDs)
never ask Hagane, so gitdb has a read-only switch of its own. While the
window is read-only, one replica of `serve` turns gitdb's on, with the same
reason, within a few seconds; when the window ends, it turns it off. It
isn't turned on while draining, nor when Hagane is read-only by itself
(Postgres can't be written, `HAGANE_READ_ONLY`, an expired licence).

While gitdb is read-only, clones and fetches go on; pushes, gitdb's API
writes and its admin writes are refused with the reason; and gitdb's
reconciler pauses its loops that change repos, but keeps healing and
backing up. See gitdb's operations guide (Nodes, routers and the
reconciler › Read-only).

Hagane clears only what it turned on. An operator's
`gitdb-admin readonly on`, for an upgrade of gitdb itself, stays on when
the window ends. `hagane maintenance on`, `off` and `status` end with a
`gitdb:` line saying where gitdb's switch is. A gitdb older than schema 46
has no switch: the line says so, and pushes with gitdb's credentials go on.
