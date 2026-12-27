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

-- name: CreateOrgImport :one
SELECT coalesce(hagane_org_import_create(sqlc.arg(org_id)::uuid, sqlc.narg(from_export)::uuid, sqlc.arg(parts)::int, sqlc.arg(now)::timestamptz),
  '00000000-0000-0000-0000-000000000000')::uuid AS id;

-- name: CreateOrgImportFrom :one
SELECT coalesce(hagane_org_import_create_from(sqlc.arg(id)::uuid, sqlc.arg(org_id)::uuid, sqlc.arg(kind)::text, sqlc.arg(url)::text,
  sqlc.arg(org)::text, sqlc.arg(export_id)::text, sqlc.arg(endpoint)::text, sqlc.arg(region)::text, sqlc.arg(path_style)::boolean,
  sqlc.arg(access_key)::text, sqlc.arg(secret)::text, sqlc.arg(parts)::jsonb, sqlc.arg(now)::timestamptz),
  '00000000-0000-0000-0000-000000000000')::uuid AS id;

-- name: OrgImportOrigins :many
SELECT x.import_id::uuid AS import_id, x.kind::text AS kind, x.url::text AS url, x.org::text AS org, x.export_id::text AS export_id
FROM hagane_org_import_origins(sqlc.arg(org_id)::uuid) x;

-- name: OrgImportPart :one
SELECT hagane_org_import_part(sqlc.arg(org_id)::uuid, sqlc.arg(id)::uuid, sqlc.arg(n)::int, sqlc.arg(key)::text, sqlc.arg(size)::bigint,
  sqlc.arg(sha256)::text, sqlc.arg(now)::timestamptz)::text AS replaced;

-- name: OrgImports :many
SELECT x.id::uuid AS id, x.state::text AS state, coalesce(x.from_export, '00000000-0000-0000-0000-000000000000')::uuid AS from_export,
  x.parts::int AS parts, x.parts_here::int AS parts_here,
  coalesce(x.requested_by, '00000000-0000-0000-0000-000000000000')::uuid AS requested_by, x.units::int AS units,
  x.units_done::int AS units_done, x.counts::jsonb AS counts, x.left_out::jsonb AS left_out, x.people::jsonb AS people, x.error::text AS error,
  x.created_at::timestamptz AS created_at, coalesce(x.started_at, 'epoch')::timestamptz AS started_at,
  coalesce(x.finished_at, 'epoch')::timestamptz AS finished_at
FROM hagane_org_imports(sqlc.arg(org_id)::uuid, sqlc.narg(id)::uuid, sqlc.arg(lim)::int) AS x;

-- name: CreateHoldExport :one
-- E4 (00242): problem is '' or what refused it.
SELECT coalesce(x.export_id, '00000000-0000-0000-0000-000000000000')::uuid AS id, x.problem::text AS problem
FROM hagane_create_hold_export(sqlc.arg(enterprise_id)::uuid, sqlc.arg(hold_id)::uuid, sqlc.arg(reason)::text,
  sqlc.arg(custodians)::text[], sqlc.arg(now)::timestamptz) AS x;

-- name: HoldExports :many
SELECT x.id::uuid AS id, x.state::text AS state, x.reason::text AS reason, coalesce(x.custodians, '{}')::text[] AS custodians,
  x.requested_by::uuid AS requested_by, x.created_at::timestamptz AS created_at, coalesce(x.started_at, 'epoch')::timestamptz AS started_at,
  coalesce(x.finished_at, 'epoch')::timestamptz AS finished_at, coalesce(x.expires_at, 'epoch')::timestamptz AS expires_at,
  coalesce(x.deleted_at, 'epoch')::timestamptz AS deleted_at, x.error::text AS error,
  x.units::int AS units, x.units_done::int AS units_done, x.parts::int AS parts, x.bytes::bigint AS bytes, x.counts::jsonb AS counts
FROM hagane_hold_exports(sqlc.arg(enterprise_id)::uuid, sqlc.arg(hold_id)::uuid, sqlc.narg(id)::uuid, sqlc.arg(lim)::int) AS x;

-- name: HoldExportParts :many
SELECT p.n::int AS n, p.size::bigint AS size, p.sha256::text AS sha256
FROM hagane_hold_export_parts(sqlc.arg(enterprise_id)::uuid, sqlc.arg(hold_id)::uuid, sqlc.arg(id)::uuid) AS p;

-- name: HoldExportPart :many
SELECT p.key::text AS key, p.size::bigint AS size, p.sha256::text AS sha256
FROM hagane_hold_export_part(sqlc.arg(enterprise_id)::uuid, sqlc.arg(hold_id)::uuid, sqlc.arg(id)::uuid, sqlc.arg(n)::int) AS p;

-- name: DeleteHoldExport :one
SELECT hagane_delete_hold_export(sqlc.arg(enterprise_id)::uuid, sqlc.arg(hold_id)::uuid, sqlc.arg(id)::uuid,
  sqlc.arg(now)::timestamptz)::boolean AS deleted;
