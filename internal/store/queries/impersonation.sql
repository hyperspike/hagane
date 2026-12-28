-- name: StartImpersonation :one
SELECT * FROM hagane_impersonation_start(sqlc.arg(login)::text, sqlc.arg(mode)::text, sqlc.arg(reason)::text,
  sqlc.arg(minutes)::int, sqlc.arg(perms)::text[], sqlc.arg(at)::timestamptz);

-- name: EndImpersonation :one
SELECT * FROM hagane_impersonation_end(sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz);

-- name: ImpersonationFor :one
-- The admin session's active impersonation, for session authentication.
SELECT i.impersonation_id::uuid AS impersonation_id, i.mode::text AS mode, i.reason::text AS reason, i.ends_at::timestamptz AS ends_at,
  i.admin_id::uuid AS admin_id, i.admin_login::text AS admin_login, i.credential_id::uuid AS credential_id,
  i.permissions::text[] AS permissions, i.principal_id::uuid AS principal_id, i.login::text AS login,
  i.enterprise_id::uuid AS enterprise_id, i.gitdb_user::text AS gitdb_user, i.frozen::text AS frozen,
  i.frozen_reason::text AS frozen_reason
FROM hagane_impersonation_for(sqlc.arg(credential_id)::uuid, sqlc.arg(at)::timestamptz) AS i;

-- name: ListImpersonations :many
-- The enterprise's impersonations, newest first; active only, at at.
SELECT i.*, a.login AS admin_login, s.login AS subject_login, coalesce(e.login, '')::text AS ended_by_login,
  (i.ended_at IS NULL AND sqlc.arg(at)::timestamptz < i.ends_at)::boolean AS active
FROM impersonations i
JOIN principals a ON a.id = i.admin_id
JOIN principals s ON s.id = i.subject_id
LEFT JOIN principals e ON e.id = i.ended_by
WHERE i.enterprise_id = hagane_current_enterprise()
  AND (NOT sqlc.arg(active_only)::boolean OR (i.ended_at IS NULL AND sqlc.arg(at)::timestamptz < i.ends_at))
  AND (sqlc.narg(before)::timestamptz IS NULL OR i.started_at < sqlc.narg(before)::timestamptz)
ORDER BY i.started_at DESC, i.id
LIMIT sqlc.arg(lim);

-- name: GetImpersonation :one
SELECT i.*, a.login AS admin_login, s.login AS subject_login, coalesce(e.login, '')::text AS ended_by_login,
  (i.ended_at IS NULL AND sqlc.arg(at)::timestamptz < i.ends_at)::boolean AS active
FROM impersonations i
JOIN principals a ON a.id = i.admin_id
JOIN principals s ON s.id = i.subject_id
LEFT JOIN principals e ON e.id = i.ended_by
WHERE i.id = sqlc.arg(id);
