-- Backup cuts (docs/design/backup-restore.md §1, §2): the worker's, with
-- no principal.

-- name: BackupClaim :one
SELECT hagane_backup_claim(sqlc.arg(slot)::timestamptz, sqlc.arg(name)::text, make_interval(secs => sqlc.arg(keep_seconds)::float8))::bool AS claimed;

-- name: BackupRecord :exec
SELECT hagane_backup_record(sqlc.arg(slot)::timestamptz, sqlc.arg(points)::jsonb, sqlc.arg(complete)::bool, sqlc.arg(manifest)::text);

-- name: BackupRestorable :exec
SELECT hagane_backup_restorable(sqlc.arg(slot)::timestamptz, sqlc.arg(at)::timestamptz);

-- name: BackupCuts :many
SELECT slot::timestamptz AS slot, name::text AS name, created_at::timestamptz AS created_at, points::jsonb AS points,
  complete::bool AS complete, coalesce(restorable_at, 'epoch')::timestamptz AS restorable_at, manifest::text AS manifest
FROM hagane_backup_cuts(sqlc.arg(since)::timestamptz);
