-- Org export (00232). The worker's own SQL is in internal/export.

-- name: CreateExport :one
SELECT coalesce(hagane_create_export(sqlc.arg(org_id)::uuid, sqlc.arg(include)::text[], sqlc.arg(now)::timestamptz),
  '00000000-0000-0000-0000-000000000000')::uuid AS id;

-- name: Exports :many
-- Times that aren't set are the epoch.
SELECT x.id::uuid AS id, x.state::text AS state, x.include::text[] AS include, x.requested_by::uuid AS requested_by,
  x.created_at::timestamptz AS created_at, coalesce(x.started_at, 'epoch')::timestamptz AS started_at,
  coalesce(x.finished_at, 'epoch')::timestamptz AS finished_at, coalesce(x.expires_at, 'epoch')::timestamptz AS expires_at,
  coalesce(x.deleted_at, 'epoch')::timestamptz AS deleted_at, x.error::text AS error,
  x.units::int AS units, x.units_done::int AS units_done, x.parts::int AS parts, x.bytes::bigint AS bytes, x.counts::jsonb AS counts
FROM hagane_exports(sqlc.arg(org_id)::uuid, sqlc.narg(id)::uuid, sqlc.narg(before_at)::timestamptz, sqlc.narg(before_id)::uuid,
  sqlc.arg(lim)::int) AS x;

-- name: ExportParts :many
SELECT p.n::int AS n, p.size::bigint AS size, p.sha256::text AS sha256 FROM hagane_export_parts(sqlc.arg(org_id)::uuid, sqlc.arg(id)::uuid) AS p;

-- name: ExportPart :many
SELECT p.key::text AS key, p.size::bigint AS size, p.sha256::text AS sha256
FROM hagane_export_part(sqlc.arg(org_id)::uuid, sqlc.arg(id)::uuid, sqlc.arg(n)::int) AS p;

-- name: DeleteExport :one
SELECT hagane_delete_export(sqlc.arg(org_id)::uuid, sqlc.arg(id)::uuid, sqlc.arg(now)::timestamptz)::boolean AS deleted;
