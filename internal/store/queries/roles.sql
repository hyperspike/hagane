-- Roles, under RLS: built-in ones and the caller's enterprise's own.

-- name: ListRoles :many
SELECT r.id, r.level, r.name, r.description, (r.enterprise_id IS NULL)::boolean AS builtin,
  coalesce(rr.name, '')::text AS repo_role,
  ARRAY(SELECT rp.permission FROM role_permissions rp WHERE rp.role_id = r.id ORDER BY rp.permission)::text[] AS permissions
FROM roles r LEFT JOIN roles rr ON rr.id = r.repo_role_id
WHERE (r.enterprise_id IS NULL OR r.enterprise_id = sqlc.arg(enterprise_id)::uuid)
  AND (sqlc.arg(level)::text = '' OR r.level = sqlc.arg(level)::text)
  AND (sqlc.arg(name)::text = '' OR r.name = sqlc.arg(name)::text)
  AND (r.level, r.name COLLATE "C") > (sqlc.arg(after_level)::text, sqlc.arg(after_name)::text)
ORDER BY r.level, r.name COLLATE "C"
LIMIT sqlc.arg(lim);

-- name: CreateRole :one
INSERT INTO roles (enterprise_id, level, name, description, repo_role_id)
VALUES (sqlc.arg(enterprise_id), sqlc.arg(level), sqlc.arg(name), sqlc.arg(description), sqlc.narg(repo_role_id)::uuid)
RETURNING id;

-- name: ClearRolePermissions :exec
DELETE FROM role_permissions WHERE role_id = sqlc.arg(role_id);

-- name: AddRolePermissions :exec
INSERT INTO role_permissions (role_id, permission) SELECT sqlc.arg(role_id), unnest(sqlc.arg(permissions)::text[]);

-- name: UpdateRole :exec
UPDATE roles SET description = coalesce(sqlc.narg(description), description),
  repo_role_id = CASE WHEN sqlc.arg(set_repo_role)::boolean THEN sqlc.narg(repo_role_id)::uuid ELSE repo_role_id END
WHERE id = sqlc.arg(id) AND enterprise_id IS NOT NULL;

-- name: DeleteRole :exec
DELETE FROM roles WHERE id = sqlc.arg(id) AND enterprise_id IS NOT NULL;

-- name: AuthorizeEnterprise :one
SELECT enterprise_id::uuid AS enterprise_id, effective::text[] AS effective, held::text[] AS held
FROM hagane_authorize_enterprise(sqlc.arg(slug)::text);

-- name: FindRole :one
-- A repo role by name for an enterprise: its own, or built in.
SELECT rl.id FROM roles rl
WHERE rl.level = sqlc.arg(level) AND rl.name = sqlc.arg(name)
  AND (rl.enterprise_id IS NULL OR rl.enterprise_id = sqlc.arg(enterprise_id)::uuid);
