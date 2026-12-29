-- name: ListMySSHKeys :many
SELECT id, title, public_key, fingerprint, created_at, last_used_at FROM user_ssh_keys
WHERE principal_id = hagane_current_principal() AND deleted_at IS NULL
ORDER BY created_at, id;

-- name: SSHKeyTaken :one
SELECT hagane_ssh_key_taken(sqlc.arg(fingerprint)::text)::boolean;

-- name: AddMySSHKey :one
INSERT INTO user_ssh_keys (principal_id, title, public_key, fingerprint, gitdb_id, created_at)
VALUES (hagane_current_principal(), sqlc.arg(title), sqlc.arg(public_key), sqlc.arg(fingerprint), sqlc.arg(gitdb_id), sqlc.arg(at))
RETURNING id, title, public_key, fingerprint, created_at;

-- name: RemoveMySSHKey :one
-- The removed key's gitdb id, to revoke it there.
UPDATE user_ssh_keys SET deleted_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND principal_id = hagane_current_principal() AND deleted_at IS NULL
RETURNING gitdb_id;

-- name: ListDeployKeys :many
SELECT d.id, d.title, d.public_key, d.fingerprint, d.write, d.created_at, coalesce(p.login, '')::text AS created_by
FROM deploy_keys d LEFT JOIN principals p ON p.id = d.created_by
WHERE d.repo_id = sqlc.arg(repo) AND d.deleted_at IS NULL
ORDER BY d.created_at, d.id;

-- name: AddDeployKey :one
INSERT INTO deploy_keys (enterprise_id, repo_id, title, public_key, fingerprint, write, gitdb_id, created_by, created_at)
SELECT r.enterprise_id, r.id, sqlc.arg(title), sqlc.arg(public_key), sqlc.arg(fingerprint), sqlc.arg(write), sqlc.arg(gitdb_id),
  hagane_current_principal(), sqlc.arg(at)
FROM repos r WHERE r.id = sqlc.arg(repo)
RETURNING id, title, public_key, fingerprint, write, created_at;

-- name: RemoveDeployKey :one
UPDATE deploy_keys SET deleted_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND repo_id = sqlc.arg(repo) AND deleted_at IS NULL
RETURNING gitdb_id;

-- name: GitdbSSHKey :one
-- What gitdb's SSH key is to Hagane, for the AuthzProvider.
SELECT kind::text AS kind, write::boolean AS write, repo_ok::boolean AS repo_ok, default_branch::text AS default_branch
FROM hagane_gitdb_ssh_key(sqlc.arg(credential)::bigint, sqlc.arg(principal)::bigint, sqlc.arg(repo)::bigint);
