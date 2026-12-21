# Decision: migration tool

Status: accepted (stage 01, 2026-10-20)

## Decision

Use [goose](https://github.com/pressly/goose) v3 (v3.29.0) as a library. Migrations are plain SQL files in `migrations/`, embedded into the binary with `embed.FS` and applied by `codeboard migrate`, `codeboard serve --migrate`, or `codeboard init`.

## Reasons

- Plain SQL with `-- +goose Up/Down` annotations is read natively by sqlc, so the schema has one source for both migrations and code generation.
- Library use means no separate migration binary in the container or Helm job.
- Supports `StatementBegin/End` for the PL/pgSQL trigger functions this schema relies on (tree derivation, append-only enforcement).

## Conventions

- Migrations are forward-only. Destructive down migrations deliberately raise an error, because dropping revision, event, or audit tables would destroy history. Recovery uses backups (stage 06).
- Later stages add new numbered files. They never edit an applied migration.

## Alternatives considered

- **golang-migrate**: equally capable. Rejected because separate up/down files and a CLI-first workflow add little here.
- **Atlas** (declarative): attractive for diffing. Rejected because it brings a larger toolchain and its declarative model fits poorly with triggers and functions written by hand.

## Locking

`migrateDB` passes `goose.WithSessionLocker(lock.NewPostgresSessionLocker(...))`. goose leaves locking off unless asked. The session locker takes `pg_try_advisory_lock` on one dedicated connection, runs the SQL migrations on that connection, and polls every second for up to ten minutes while another migrator holds the lock. If the process dies, Postgres drops the lock with the connection. goose's `HasPending` check, which `Up` runs first, does not lock, so the empty `goose_db_version` table can be created before the lock is taken; goose retries a concurrent create.

An advisory lock does not hold through a transaction-mode pooler such as PgBouncer. If one is ever put in front of the migrator, use `goose.WithLocker(lock.NewPostgresTableLocker())` instead. A lease-based table lock (goose's, or a library such as `cirello.io/pglock`) was not chosen: the lock outlives a crashed process until its lease ends, a stalled heartbeat can let a second migrator in mid-run, and its table has to exist before any migration runs. The rest of the codebase serialises with advisory locks too (`internal/mirror/export.go`, `internal/auth`).

`internal/postgres/migrate_test.go` covers both: 8 migrators on an empty database each succeed and apply every migration once, and a held lock keeps `Migrate` waiting with nothing applied.
