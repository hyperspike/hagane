-- name: StartOverride :one
SELECT * FROM hagane_override_start(sqlc.arg(repo_id)::uuid, sqlc.arg(number)::bigint, sqlc.arg(reason)::text, sqlc.arg(minutes)::int);

-- name: EndOverride :one
SELECT * FROM hagane_override_end(sqlc.arg(id)::uuid);

-- name: MyOverride :one
SELECT coalesce(hagane_my_override(sqlc.arg(repo_id)::uuid), '00000000-0000-0000-0000-000000000000')::uuid AS id;

-- name: OverrideUsed :one
SELECT coalesce(hagane_override_used(sqlc.arg(principal)::uuid, sqlc.arg(repo_id)::uuid, sqlc.narg(at)::timestamptz,
  sqlc.arg(detail)::jsonb), '00000000-0000-0000-0000-000000000000')::uuid AS id;

-- name: ListOverrides :many
-- The enterprise's overrides, newest first; active only, or a repo's.
-- The repo's name now if the caller reads it, else as it was named.
SELECT o.*, p.login AS holder_login, coalesce(e.login, '') AS ended_by_login,
  coalesce(ow.login || '/' || r.name, o.repo_full_name)::text AS repo,
  (o.ended_at IS NULL AND now() < o.ends_at)::boolean AS active
FROM emergency_overrides o
JOIN principals p ON p.id = o.principal_id
LEFT JOIN principals e ON e.id = o.ended_by
LEFT JOIN repos r ON r.id = o.repo_id
LEFT JOIN orgs ow ON ow.id = r.org_id
WHERE o.enterprise_id = hagane_current_enterprise()
  AND (NOT sqlc.arg(active_only)::boolean OR (o.ended_at IS NULL AND now() < o.ends_at))
  AND (sqlc.narg(repo_id)::uuid IS NULL OR o.repo_id = sqlc.narg(repo_id)::uuid)
  AND (sqlc.narg(before)::timestamptz IS NULL OR o.started_at < sqlc.narg(before)::timestamptz)
ORDER BY o.started_at DESC, o.id
LIMIT sqlc.arg(lim);

-- name: GetOverride :one
-- The repo's name now if the caller reads it, else as it was named.
SELECT o.*, p.login AS holder_login, coalesce(e.login, '') AS ended_by_login,
  coalesce(ow.login || '/' || r.name, o.repo_full_name)::text AS repo,
  (o.ended_at IS NULL AND now() < o.ends_at)::boolean AS active
FROM emergency_overrides o
JOIN principals p ON p.id = o.principal_id
LEFT JOIN principals e ON e.id = o.ended_by
LEFT JOIN repos r ON r.id = o.repo_id
LEFT JOIN orgs ow ON ow.id = r.org_id
WHERE o.id = sqlc.arg(id);

-- name: OrgOwnerLogins :many
SELECT login::text AS login FROM hagane_repo_org_owners(sqlc.arg(repo_id)::uuid) AS login;
