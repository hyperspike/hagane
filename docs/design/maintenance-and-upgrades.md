# Maintenance mode and upgrade pre-flight (design, 2026-12-27)

Hagane runs as a single pod with one Postgres, and as a large cell of a region: many API replicas, many gitdb routers and nodes, the registry, search nodes, Valkey, and four databases (Hagane's, signals, the code graph and gitdb's). A cell is the unit here: cells share nothing (architecture §9 of the up-front items), so maintenance and upgrades happen one cell at a time, and whatever runs a fleet of cells (forge-operator, a SaaS control plane) runs them cell by cell.

Two things are missing at every size:
- **A read-only maintenance mode.** It keeps reads, clones, pulls and downloads working while nothing is written, for a Postgres major upgrade, a failover, a migration that can't run online, or a restore check. Today the only choice is to stop serving.
- **A pre-flight upgrade check.** The new release runs it against the running cell before anything changes. It says whether the upgrade can roll online, needs a maintenance window, or is blocked, and why. Today `hagane migrate` runs goose `Up` with no lock and no check. `serve` doesn't compare the schema with what it was built for. The usage string mentions `hagane check`, but nothing implements it.

"Maintenance" here is the mode. It isn't gitdb's repack loop, the graph's `Maintainer` or `signals.maintain`.

## What there is today

- **Every write is known.** specgen fails the build if an operation other than GET or HEAD lacks `x-audit.event` (cmd/specgen/main.go:308). `txMiddleware` (internal/server/server.go:503) already opens a read-only transaction for every unaudited GET. The Gitea compat API and the MCP gateway call the native handlers, so a gate there covers them too.
- **Surfaces that write outside the native API:**
  - git pushes: HTTP through `GitProxy`, SSH straight to gitdb, and both reach Hagane's `AuthzProvider.Check`;
  - LFS's batch upload, verify and locks;
  - the OCI registry's write methods;
  - SCIM;
  - the Actions runner RPCs and artifacts;
  - sign-in, the issuer and OAuth tokens;
  - `TouchCredential`, `RegisterSVID` and sightings, which are written outside the request transaction.
- **Workers** run on every replica. They coordinate by `SKIP LOCKED`, advisory locks, CAS cursors and `leader()` (internal/server/leader.go). There is no global leader, so each worker must pause on its own.
- **Coordination:** NOTIFY channels (`hagane_auth`, `hagane_authz`, `hagane_wake`…), the version counters in Valkey, and the singleton-row pattern of `search_index` (00088).
- **Schema checks:**
  - The graph database is checked at startup (`graphdb.CheckSchema`): it refuses only a database that is behind.
  - `restore.Gate` refuses to serve an unreconciled restore.
  - gitdb's is the model to copy: `gitdb.schema_version(version, min_binary)`, checked by every gitdb service at startup, which refuses a schema whose `min_binary` is newer than the binary. Its migrations are serialized by an advisory lock.
- **gitdb** has a per-repo `read_only` flag (set during transfers). It's checked at the push precheck, again inside the ref CAS, and in `apiWriteOpen`. gitdb has no instance-wide flag, and no RPC that says its version.

## Part 1: maintenance mode

### Decisions proposed

1. **Two states past `off`: `draining`, then `read-only`.**
   - **Draining:** writes by people and agents are refused at once. Hagane starts no new work: no job dispatch, auto-merge, merge queue, imports, purges, emails or webhook deliveries. Work already started may finish and report: running Actions jobs, the item a worker holds. Draining ends when that work is done, or at the drain deadline (`--drain`, default 10 minutes, `0` to skip it).
   - **Read-only:** nothing writes. That includes the runners, which then get 503 and retry (the runner protocol retries; a job's lease outlasts a short window).
   - Without the drain, an upgrade that takes the cell read-only would cut running jobs off mid-log.
2. **The state is a singleton row in Hagane's database:** `maintenance(mode, reason, started_by, started_at, drain_until, until)`. A trigger sends `NOTIFY hagane_maintenance`. Every process listens, and also re-reads the row every 5 seconds, so a dropped LISTEN connection costs at most 5 seconds. `until` is a promise shown to users (and in `Retry-After`). It ends nothing on its own.
3. **Two more sources make a process read-only:**
   - `HAGANE_READ_ONLY=1`, for a process started against a database that can't be written. That covers a Postgres major upgrade, where the row itself can't be set, and a process pointed at a standby.
   - **Automatically,** when Postgres says it can't be written: `pg_is_in_recovery()` at startup, or SQLSTATE 25006 on a write. The process re-checks every 5 seconds. A Patroni switchover then gives a few seconds of clean 503s instead of 500s.
   - The effective mode is the strictest of the three. The reason shown for the automatic one is "the database is read-only".
4. **Writes are refused in two places, so a path the gate misses still can't write.**
   - The gate: `txMiddleware` refuses every operation with an `AuditEvent`. That is every non-GET, plus the four audited GETs, since their audit row can't be written either. The refusal is 503 `maintenance`, with `Retry-After` and the reason and `until` in the body. The native API, the Gitea compat API and the MCP gateway all go through it.
   - The database: while not `off`, every request and worker transaction begins `READ ONLY`. A write the gate missed fails with 25006, and is mapped to the same 503.
   - Writes outside a transaction are skipped while not `off`: `TouchCredential`, `RegisterSVID`, and a session's idle deadline being moved.
5. **Surfaces:**

   | Surface | In read-only (draining is the same unless noted) |
   |---|---|
   | API (native, compat, MCP) | reads served; writes 503 `maintenance` |
   | git over HTTP and SSH | `AuthzProvider.Check` refuses every op but READ with the reason, which git shows; Hagane's own forge principal too (merges, imports) |
   | git through a gitdb-native token or an SVID | gitdb's own instance read-only (decision 7) |
   | LFS | downloads served; batch `upload`, verify and locks refused with LFS's 503 and the message; no presigned uploads |
   | Registry | the door gives pull-only tokens; the in-process handler answers write methods with OCI `DENIED` and the reason |
   | SCIM | 503 with `Retry-After`; Okta and Entra retry |
   | Actions runners | draining: no new task from `FetchTask`, reports from running jobs accepted. Read-only: 503 |
   | Sign-in and sign-out | allowed, through Valkey (decision 11); without Valkey, new sign-ins are refused with a page that says why |
| OAuth and issuer tokens | existing tokens keep working; new ones refused |
   | Chat's live sync | served (it only reads); sending is a REST write, refused |
   | Search | served; indexing pauses and catches up from its change log |

   On every change of mode, Hagane sends `NOTIFY hagane_authz {All:true}`. gitdb then drops the authz answers it keeps for a minute, so pushes are refused at once, and allowed again at once afterwards.
6. **Workers pause.** One helper, `s.writable(ctx)`, is checked before a worker claims an item. `leader()` loops release their lock while not `off`.
   - In draining, a worker finishes the item it holds and claims no more.
   - Two exceptions keep writing as long as their own database can be written:
     - **Clone auditing** (signals): reads are being served, so their audit record must be kept (#13). If the signals database can't be written, nothing is lost as long as the window is shorter than gitdb's git-access retention, because the consumer resumes from its cursor on gitdb's stream.
     - **Backup cuts**: a quiet window is a good point to restore to.
7. **gitdb gets an instance read-only of its own** (a gitdb change). It's needed for gitdb's own upgrades, and for gitdb-native tokens and SVIDs, which never reach Hagane's exchange.
   - A row checked at `RouterStore.Commit` (every ref write) and in the `apiUnary` interceptor and the admin API's mutations.
   - Set by `gitdb-admin readonly on|off --reason`, and by a new admin RPC that `hagane maintenance` calls, so one command covers the cell.
   - The reconciler pauses the loops that change repos: maintenance, transfer, erasure, purge, import-scan, restore and pool-sync. It keeps heal, mark-dead and backup, since replicas still have to be kept safe.
8. **Who turns it on: the operator only, by CLI**, as the schema owner (as `ip-allowlist disable` is): `hagane maintenance on [--drain 10m] [--until 30m] --reason "…"`, `hagane maintenance off`, `hagane maintenance status`. A cell holds many enterprises, and none of them should freeze the others. An instance-admin API waits for instance admins, which Hagane doesn't have.
9. **Everyone sees it.**
   - `GET /api/{v1,ui}/meta`, open to anyone, says the mode, reason, `until` and the server's version.
   - Every response carries `Hagane-Maintenance: draining|read-only`. The SPA shows a banner across every page, and disables composers and write buttons, when the header appears; it reads `/meta` again when the header changes.
   - The metric `hagane_maintenance_mode{mode}`, with an alert when `until` has passed and the cell is still not `off`.
   - `/readyz` stays ready in read-only: reads should be served. `/readyz?write=1` says whether the process can write, for a load balancer that wants to route writes elsewhere later.
10. **Audit.** `system.maintenance.started` and `system.maintenance.ended`, with the reason, the mode and who, go into every enterprise's chain. They are written before the cell stops writing and after it starts again, so the window is in each enterprise's record. A window entered automatically (decision 3) is recorded when it ends, with its start and end.

11. **Signing in still works, through Valkey.** A session made while the cell can't write is kept in Valkey (`hagane:sess:`), for its usual lifetime, and read by every replica as Postgres's sessions are.
    - Its sign-in audit record and its signals sighting wait in Valkey too, in order.
    - Signing out, and revoking a session or token, must work throughout. They go to a deny list in Valkey (`hagane:deny:`) that every request checks, until they can be written.
    - When the cell can write again, one replica (`leader("maintenance.flush")`) writes the sessions to Postgres, applies the deny list and appends the audit records and sightings. Then it clears the keys. Each step is idempotent, so a flush cut off part way is resumed.
    - SCIM deprovisioning during the window is refused (503), and the IdP retries. A user the IdP removed can still sign in until the retry lands, as with any SCIM delay.
    - Without Valkey, or when Valkey can't be written, new sign-ins are refused. A Valkey restart without persistence during the window signs out those who signed in during it; the deny list is the part that mustn't be lost, so Valkey needs AOF while maintenance is on, and `maintenance on` warns when it isn't set.

### Not doing

- **Read-only per enterprise or org.** That would be a tenant freeze, which security signals' freezes already do for their own case.
- **Serving writes during maintenance by queueing them.** A refused write is honest, while a queued one may fail later with nobody watching.
- **Read replicas in other regions** (roadmap: later). `HAGANE_READ_ONLY` and the automatic mode are what such a replica would run, but routing writes to the primary is its own design.

## Part 2: upgrades

### The rules that make rolling upgrades possible

1. **Expand, then contract.** A migration must not break the previous release's binary, which is still serving while the new one rolls out. A migration that would break it is marked `-- hagane:contract` in its header, and lands one release after the expand it cleans up.
   - Each contract migration sets `min_binary` in a new `schema_compat` row, as gitdb's `schema_version` does.
   - `serve` refuses to start against a schema whose `min_binary` is past what it was built with. It also refuses one with pending migrations, which is the graph's rule.
   - A binary against a newer schema without a contract past it is fine. That's the old replicas during a roll.
2. **One release at a time.** Each release names the oldest release it upgrades from (`upgrades_from`). Skipping past it means upgrading through the releases in between, each with its own check.
3. **A migration that can't run online is marked `-- hagane:offline`.** Examples: one that rewrites a large table, takes a long `ACCESS EXCLUSIVE` lock, or backfills more than a request's worth. An upgrade with one pending needs a maintenance window. `-- hagane:rewrites <table>` lets the check estimate from the table's size.
4. **Migrations take a lock.** goose's Postgres session locker, as gitdb's and the graph's migrations already do. Today two `hagane migrate` runs at once (two Helm hooks, or `serve -fixture` beside a job) can both run goose `Up`.
5. **Order within a cell:**
   1. gitdb (its migrations, then its routers and nodes, which gitdb-operator rolls);
   2. Hagane's migrations (all four databases);
   3. Hagane's API replicas, then the search nodes;
   4. the registry, which is independent and upgraded on distribution's own schedule.

   Hagane names the oldest gitdb schema it works with, and gitdb keeps working with the Hagane release before its own.
6. **A build knows its version.** A `version` package, set by ldflags (falling back to the VCS revision, as `tracing.Version` does): the release, the commit, the newest migration of each database, and `upgrades_from`.
7. **The fleet is visible.** Every process (API, registry door, search node) upserts a `processes` row every 30 seconds: its kind, host, version, the schema it was built for, its start, and when it was last seen. Rows not seen for 5 minutes go. In a single pod this is one row. In a cell it's how the check knows what's running, without asking Kubernetes.

### `hagane upgrade check`

The new release's binary runs it before anything changes, with the cell's config: as forge-operator's pre-upgrade step, a Helm pre-upgrade hook, or by hand. It only reads. Every check passes, warns or blocks. It prints a table, or JSON with `--json` for the operator. It ends with a plan:
- **online**: migrate, then roll;
- **maintenance**: drain, migrate, roll, end;
- **blocked**: with what to fix.

The exit codes are 0 for online, 10 for maintenance and 1 for blocked.

| Check | Blocks when | Warns when |
|---|---|---|
| **Version path** | a running process is older than `upgrades_from` | processes of more than two versions are running |
| **Schema**, for each of the four databases | a pending migration's `min_binary` is past a running process, and the plan isn't maintenance | pending migrations are listed, each with expand, contract or offline; an offline one makes the plan maintenance |
| **Postgres** | a version below what the release supports; a required extension missing (`pg_trgm`…); the migrator lacks a privilege it needs | transactions open more than 60 s, or idle in transaction, that would block DDL; standby lag above 10 s; tables named by `rewrites`, with their size |
| **gitdb** | its schema is below the oldest Hagane works with; nodes are dead or repos are under-replicated | the reconciler has no leader; nodes are draining |
| **Backups** | no restorable cut in the last hour (`hagane backup status`) | the newest cut is older than 15 minutes (`--cut` takes one) |
| **Restore** | an unreconciled restore (`restore.Gate`) | |
| **Config** | an env var the new release requires is missing | a `HAGANE_*` it doesn't know or has renamed, with the new name |
| **Services** | Valkey, the blob store, Bao or the registry door is unreachable | a search node of another version; SMTP unreachable |
| **Work in flight** | | imports, restores or graph builds running (they resume, but take longer) |
| **Maintenance** | the plan needs it and the cell is already in it for another reason | |

The check needs two things that don't exist yet:
- gitdb's version and schema, from a new `GetVersion` admin RPC. Reading `gitdb.schema_version` directly would tie the check to gitdb's tables.
- Each release's compatibility table: the oldest gitdb schema, the supported Postgres versions and the required env vars. These are declared in code beside the migrations, so the binary carries its own.

`hagane upgrade plan` prints the steps for the plan it found. For example:

```
hagane maintenance on --drain 10m --reason "upgrade to 0.42"
gitdb-admin migrate up
hagane migrate
roll gitdb, then Hagane's API and search nodes
hagane maintenance off
```

## Slices

| | Repo | What |
|---|---|---|
| **M1** | hagane | The `maintenance` row, `NOTIFY` and polling, `HAGANE_READ_ONLY`, the automatic mode, draining (its deadline, job dispatch stopping, runners reporting, workers finishing what they hold), the gate and `READ ONLY` transactions, the 503 error, authz refusal and its invalidation, LFS, the registry, SCIM, runners, workers pausing, the CLI, `/meta`, the header, the metric, audit. One migration. |
| **M2** | hagane | Sign-in and sign-out through Valkey, and the flush (decision 11). The SPA: the banner and disabled writes. |
| **M3** | gitdb | Instance read-only: its row, checks at the commit and the API, `gitdb-admin readonly`, the admin RPC, the reconciler's loops pausing, and `GetVersion`. Hagane's CLI calls it. |
| **U1** | hagane | The `version` package, `processes`, `schema_compat` and `min_binary`, the migration annotations and a test that every migration has a valid header, the lock on migrate, the startup check. One migration. |
| **U2** | hagane | `hagane upgrade check` and `plan`, the compatibility table, `--json` and exit codes, an upgrade guide, and a test that runs the check of `main` against the previous release's schema. |
| **U3** | forge-operator | Run the check before an upgrade, follow its plan, and refuse a blocked one. It is phase H3 of forge-operator's Hagane driver (its `docs/design/hagane.md`, decided with Dan 2026-12-27), which deploys Hagane first. Hagane's part, H0: the release image (`deploy/image`, `make image`), the CloudNativePG Postgres image (`make image-postgres`), `HAGANE_GITDB_CA_FILE`, `hagane setup-roles` and `maintenance status --json`. |

M1 and U1 don't depend on each other. U2 needs U1, and needs M3 for its gitdb row.

## Decided

Dan, 2026-12-27:
1. **The operator turns it on, by CLI.** It is for forge-operator, which runs `hagane maintenance` (decision 8).
2. **Signing in works during the window,** with sessions kept in Valkey (decision 11).
3. **Draining is in M1.**
4. **Upgrades are from the release before only,** online by default, with `contract` and `offline` marked.

Clone auditing keeps writing while its database can (question 5 as proposed).

## Built

**U1** (00243): `internal/version`, set by `-ldflags -X` (the Dockerfile's `HAGANE_RELEASE` and `HAGANE_UPGRADES_FROM`), with the commit from the build's VCS stamp. Migrations' `-- hagane:contract`, `offline` and `rewrites <table>` lines are read by `store.Migrations`, and an unknown one fails the tests. `hagane migrate` takes goose's session lock (waiting up to 10 minutes), then raises `schema_compat.min_binary` to the newest contract migration applied. `serve` and `hagane registry` check the schema at startup (`hagane_schema()`, which hagane_app may call). They refuse one that is behind the binary or that has a contract migration past it, then upsert their `processes` row every 30 seconds and remove it as they stop.

**M1** (00244), with draining. `internal/maintenance` keeps each process's mode: the row, `HAGANE_READ_ONLY`, and the database (in recovery, or for 30 seconds after an unexpected 25006). It follows the row by `NOTIFY hagane_maintenance` and a 5-second poll, and works out for itself when a drain has ended. `store.OpenGated` sets each pooled connection's `default_transaction_read_only` as it's taken, when the mode has changed. The refusals:
- the API in `txMiddleware`, 503 `maintenance` with `Retry-After`;
- authz's `Check` for every op but READ, with gitdb told to ask again on each change;
- git pushes over HTTP in the proxy, before the pack is sent;
- LFS uploads, verifies and locks;
- the registry's writes, in serve and in `hagane registry`;
- SCIM's writes;
- the runner protocol: no task while draining, Unavailable while read-only; artifacts and the cache while read-only;
- sign-in, SAML single logout and `POST /oauth/token`.

Workers pause in `metrics.Run` (`maintenance.WorkerMay`), counted as `paused`. `GET /meta` (getMeta, the 670th operation) says the version and the mode. `Hagane-Maintenance` is on every response, and `/readyz?write=1` is there for load balancers. There are two metrics and the `HaganeMaintenanceOverrun` alert, and `HaganeWorkerStalled` is quiet in maintenance. `hagane maintenance on|off|status`, with `--wait`, ends a drain early once no Actions job runs ([guide](../guides/maintenance.md)).

Where M1 differs from the decisions above:
- **Backup cuts pause while read-only.** Decision 6 kept them. They need writes, and a window with no writes loses nothing to the next cut.
- **Search nodes' heartbeats fail while read-only,** so after their TTL, searches are answered by Postgres.
- **The process heartbeat is the one write a read-only process makes** (a `READ WRITE` transaction), so the pre-flight check sees the fleet during a window.
- **Sign-in is refused until M2,** and signing out clears only the browser's cookie, saying so. M2 brings both through Valkey (decision 11), and keeps this as the fallback when there's no Valkey.
- **Sessions' idle clocks aren't moved while read-only,** so a long window can end idle sessions sooner.
- **A JWT-SVID not seen before can't be registered while read-only;** it gets the 503.

**Other sources of read-only** (for #16, the licence). `Watcher.AddSource(name, keepDatabase, f)` adds a source asked every 5 seconds. With `keepDatabase`, as an expired licence's is, the gates refuse writes but the pool's connections stay writable, and three things still go through:
- the operations marked `x-maintenance: licence` in the spec (specgen checks the value and that the operation writes): creating an org export and downloading its parts, and revoking sessions and tokens;
- signing in and out, and SCIM, so that deprovisioning still works;
- the audit log's workers and backup cuts.

A stricter source (the operator's row, `HAGANE_READ_ONLY`, the database) wins over a licence and makes the database read-only too. `/meta` gives the source as `licence`, with its own reason and no `until`.

**M2** (00245). `internal/window` holds the window in Valkey under `hagane:win:`, rather than the `hagane:sess:` and `hagane:deny:` named in decision 11:
- sign-ins begun (`login:`, 10 minutes, taken once) and SAML assertions seen (`once:`);
- sessions (`sess:`, until they expire), plus a copy of each as it was made (`sessions`), so an expired one is still written: its audit records name it;
- the deny list (`deny`), the audit records (`audit`, in order), and `pending`.

While the database can't be written (read-only and not kept, so not while draining), sign-in goes through the window:
- `hagane_login_lookup` reads who the identity is and the provider's lifetimes, and provisions nobody;
- the session gets its credential id at once, and the flush writes it under that id (`hagane_window_session`, a worker's function);
- logout and the six operations marked `x-maintenance: window` put credentials on the deny list. They read in a read-only transaction and queue their audit record. `window` implies `licence`.
- the operations marked `x-maintenance: lease`, a runner scale set's heartbeat ([runner-autoscaling.md](runner-autoscaling.md), decision 9), are written while draining or with the database kept, and answered from a read-only transaction while it can't be written: leases live when writes stopped hold until a lease after they resume, so the window ends no scaler's share.

A window session has no `credentials` row until the flush. The request says its provider in `hagane.session_provider`. Then `hagane_window_credential(c)` lets the four permission functions that refuse an unknown credential (repo, project, projects and enterprise perms) take it as a session, and `hagane_sso_satisfied` checks the provider in place of the row's.

`lookup` asks Valkey only while the window is open: while the database can't be written, or while anything waits for the flush. A deny list Valkey can't answer refuses the credential. `RunWindow` flushes on the leader (`maintenance.flush`, the `maintenance_flush` worker), sessions first, then revocations, then records, each removed once written.

The SPA watches `Hagane-Maintenance` on every answer and reads `/meta` when it changes (`lib/readonly.ts`). It shows a banner on every page, makes `MarkdownInput` read-only and disables `CommitForm`'s button. Other write buttons get the 503 and show its message.

Where M2 differs:
- **Sign-in during the window is for linked identities only;** the kept email isn't updated.
- **Settings › Sessions doesn't list window sessions until the flush.**
- **IdP-initiated SAML single logout waits for writes.**
- **Sign-in while draining writes to Postgres as ever:** the database can still be written then.

**U2.** `internal/upgrade` judges `Facts` against the release's `Compat` (`upgrade.This`). The facts are gathered by `hagane upgrade check|plan`, so the rules are tested without a cell. The compatibility table holds:
- Postgres 15 or newer, for `NULLS NOT DISTINCT`;
- each database's extensions;
- the required variables;
- every `HAGANE_*` variable the release reads (a test keeps the list to the source's);
- renames, none so far;
- a place for the oldest gitdb schema.

Each rule is as in the table above. The schema check reads goose's version table for each of the three Hagane databases. Only Hagane's migrations are annotated; the signals' and the graph's are taken as online. `--allow-no-backup` turns the backups block into a warning, for cells that keep none. A test migrates a database a few migrations down and checks it, which also runs those migrations' Down.

Where U2 differs:
- **gitdb is a warning, not a check,** until gitdb's `GetVersion` (M3). M3 made it a check.
- **Search nodes' versions aren't checked:** they don't record a `processes` row.
- **The blob store and SMTP aren't asked;** Valkey, Bao and the registry door are.

**M3.** gitdb's migration 0046 adds the switch: one `instance_mode` row with its reason, source, who and since. Where it's enforced:
- every ref CAS (`Commit`, `SetHead`) reads it under the repo row's lock;
- the router refuses pushes and API writes early, from a 2-second cache, before objects reach the nodes;
- the admin API refuses writes over REST (503) and gRPC (`UNAVAILABLE`), but keeps revoking access and making restore points;
- the reconciler pauses the loops marked as changing repos, and keeps heal, replace, mark-dead, backups and key rotation.

It's set three ways:
- `gitdb-admin readonly on|off|status`, as the migrator;
- AdminService `SetReadOnly`, for site admins;
- AdminService `GetVersion` reads it, with the router's build and the schema's version.

On the Hagane side:
- `serve`'s leader runs `maintenance_gitdb`, a worker that runs in every mode. It turns gitdb's switch on while the operator's window is read-only, and off after.
- `hagane maintenance` prints gitdb's state.
- U2's gitdb row is a check against `MinGitdbSchema` 46.

Where M3 differs:
- **The window, not the CLI, drives gitdb.** The design had `hagane maintenance` call the RPC. A drain ends on a timer, with no command running, so serve's leader follows the window instead. A crashed CLI can't leave gitdb read-only either.
- **The switch has a source.** Off clears only what that source turned on, unless forced. Hagane's window ending doesn't end a gitdb upgrade, and gitdb-admin can't end Hagane's window by mistake.
- **No NOTIFY.** Routers poll every 2 seconds and the reconciler every 5. The CAS check makes the cache's lag harmless.
- **Only the operator's window sets gitdb's switch.** Hagane being read-only by itself doesn't: Postgres can't be written, `HAGANE_READ_ONLY` is set, or the licence has expired.
