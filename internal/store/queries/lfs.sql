-- name: GitTokenPrincipal :one
SELECT id::uuid AS id, login::text AS login, kind::text AS kind, enterprise_id::uuid AS enterprise_id,
  coalesce(on_behalf_of, '00000000-0000-0000-0000-000000000000')::uuid AS on_behalf_of,
  on_behalf_login::text AS on_behalf_login, gitdb_id::bigint AS gitdb_id
FROM hagane_git_token_principal(sqlc.arg(id)::uuid);

-- name: LFSFind :many
SELECT oid::text AS oid, size::bigint AS size, blob_key::text AS blob_key
FROM hagane_lfs_find(sqlc.arg(repo)::uuid, sqlc.arg(oids)::text[]);

-- name: LFSBytes :one
SELECT hagane_lfs_bytes(sqlc.arg(repo)::uuid)::bigint;

-- name: LFSAdd :one
SELECT hagane_lfs_add(sqlc.arg(repo)::uuid, sqlc.arg(oid)::text, sqlc.arg(size)::bigint, sqlc.arg(key)::text, sqlc.arg(quota)::bigint,
  sqlc.arg(now)::timestamptz)::text;

-- name: LFSImport :one
SELECT hagane_lfs_import(sqlc.arg(repo)::uuid, sqlc.arg(oid)::text, sqlc.arg(size)::bigint, sqlc.arg(key)::text, sqlc.arg(quota)::bigint,
  sqlc.arg(now)::timestamptz)::text;

-- name: LFSLacks :one
SELECT hagane_lfs_lacks(sqlc.arg(source)::uuid, sqlc.arg(target)::uuid)::boolean;

-- name: LFSCarry :one
SELECT hagane_lfs_carry(sqlc.arg(source)::uuid, sqlc.arg(target)::uuid, sqlc.arg(oids)::text[], sqlc.narg(pull)::bigint,
  sqlc.arg(now)::timestamptz)::int;

-- name: LFSExpire :one
SELECT hagane_lfs_expire(sqlc.arg(now)::timestamptz, sqlc.arg(lim)::int)::int;

-- name: LFSLocks :many
-- A repo's locks, oldest first; by path or id when given.
SELECT l.*, coalesce(p.login, '')::text AS owner_login FROM lfs_locks l LEFT JOIN principals p ON p.id = l.owner_id
WHERE l.repo_id = sqlc.arg(repo) AND (sqlc.arg(path)::text = '' OR l.path = sqlc.arg(path)::text)
  AND (sqlc.narg(id)::uuid IS NULL OR l.id = sqlc.narg(id)::uuid)
ORDER BY l.created_at, l.id
LIMIT sqlc.arg(lim) OFFSET sqlc.arg(off);

-- name: LFSLock :execrows
INSERT INTO lfs_locks (id, repo_id, path, ref, owner_id, created_at)
VALUES (sqlc.arg(id), sqlc.arg(repo), sqlc.arg(path), sqlc.arg(ref), sqlc.arg(owner), sqlc.arg(now))
ON CONFLICT DO NOTHING;

-- name: LFSUnlock :execrows
DELETE FROM lfs_locks WHERE id = sqlc.arg(id) AND repo_id = sqlc.arg(repo);

-- name: LFSSSH :one
-- The principal is the zero uuid for the user that holds deploy keys.
SELECT coalesce(principal, '00000000-0000-0000-0000-000000000000')::uuid AS principal_id, owner::text AS owner, name::text AS name
FROM hagane_lfs_ssh(sqlc.arg(principal)::bigint, sqlc.arg(repo)::bigint);

-- name: LFSDeployKey :exec
-- Makes the transaction a deploy key's, by gitdb's id of it.
SELECT set_config('hagane.lfs_deploy_key', sqlc.arg(key)::bigint::text, true);

-- name: LFSDeployRepo :one
SELECT id::uuid AS id, enterprise_id::uuid AS enterprise_id, org_id::uuid AS org_id, gitdb_id::bigint AS gitdb_id, owner::text AS owner,
  name::text AS name, archived::boolean AS archived, perms::text[] AS perms
FROM hagane_lfs_deploy_repo(sqlc.arg(owner)::text, sqlc.arg(name)::text);

-- name: LFSAuditDeploy :exec
SELECT hagane_lfs_audit_deploy(sqlc.arg(repo)::uuid, sqlc.arg(ip)::text, sqlc.arg(ua)::text, sqlc.arg(detail)::jsonb, sqlc.arg(now)::timestamptz);

-- name: LFSPending :one
SELECT bytes::bigint AS bytes, crowded::text[] AS crowded
FROM hagane_lfs_pending(sqlc.arg(repo)::uuid, sqlc.arg(oids)::text[], sqlc.arg(many)::int, sqlc.arg(now)::timestamptz);

-- name: LFSStart :exec
SELECT hagane_lfs_start(sqlc.arg(repo)::uuid, sqlc.narg(credential)::uuid, sqlc.arg(ssh_key)::bigint, sqlc.arg(secret_hash)::bytea,
  sqlc.arg(ids)::uuid[], sqlc.arg(oids)::text[], sqlc.arg(sizes)::bigint[], sqlc.arg(keys)::text[], sqlc.arg(expires)::timestamptz);

-- name: LFSUpload :one
-- The principal is the zero uuid for a deploy key's, and the credential
-- when it was a git token or an SSH key.
SELECT repo_id::uuid AS repo_id, repo_gitdb::bigint AS repo_gitdb, coalesce(principal_id, '00000000-0000-0000-0000-000000000000')::uuid AS principal_id,
  coalesce(credential_id, '00000000-0000-0000-0000-000000000000')::uuid AS credential_id, ssh_key::bigint AS ssh_key,
  oid::text AS oid, size::bigint AS size, blob_key::text AS blob_key, result::text AS result
FROM hagane_lfs_upload(sqlc.arg(id)::uuid, sqlc.arg(secret_hash)::bytea, sqlc.arg(now)::timestamptz);

-- name: LFSFinish :one
SELECT result::text AS result, first::boolean AS first FROM hagane_lfs_finish(sqlc.arg(id)::uuid, sqlc.arg(quota)::bigint, sqlc.arg(now)::timestamptz);

-- name: LFSForgetUploads :one
SELECT hagane_lfs_forget_uploads(sqlc.arg(now)::timestamptz, sqlc.arg(lim)::int)::int;
