-- Legal holds and the purge of deleted data (00023).

-- name: ListLegalHolds :many
SELECT h.id, h.scope, coalesce(o.login, '')::text AS org_login, h.repo_name, coalesce(u.login, '')::text AS user_login, h.reason,
  coalesce(c.login, '')::text AS created_by, h.created_at, h.released_at, coalesce(rl.login, '')::text AS released_by
FROM legal_holds h
LEFT JOIN orgs o ON o.id = h.org_id
LEFT JOIN principals u ON u.id = h.principal_id
LEFT JOIN principals c ON c.id = h.created_by
LEFT JOIN principals rl ON rl.id = h.released_by
WHERE h.enterprise_id = sqlc.arg(enterprise_id)
  AND (sqlc.narg(id)::uuid IS NULL OR h.id = sqlc.narg(id))
  AND (sqlc.arg(state)::text = 'all' OR (h.released_at IS NULL) = (sqlc.arg(state)::text = 'active'))
ORDER BY h.created_at DESC, h.id;

-- name: PlaceLegalHold :one
SELECT coalesce(hold_id, '00000000-0000-0000-0000-000000000000')::uuid AS hold_id, problem::text AS problem
FROM hagane_place_hold(sqlc.arg(enterprise_id)::uuid, sqlc.arg(scope)::text, sqlc.arg(org)::text, sqlc.arg(repo)::text,
  sqlc.arg(user_login)::text, sqlc.arg(reason)::text, sqlc.arg(at)::timestamptz);

-- name: ReleaseLegalHold :one
SELECT hagane_release_hold(sqlc.arg(enterprise_id)::uuid, sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz)::boolean AS released;

-- name: GetDeletedRetention :one
SELECT deleted_retention_days FROM enterprises WHERE id = sqlc.arg(enterprise_id);

-- name: SetDeletedRetention :one
SELECT hagane_set_deleted_retention(sqlc.arg(enterprise_id)::uuid, sqlc.arg(days)::int)::boolean AS ok;

-- name: PurgeDue :many
SELECT id::uuid AS id, enterprise_id::uuid AS enterprise_id FROM hagane_purge_due(sqlc.arg(at)::timestamptz);

-- name: PurgeClaim :one
SELECT claimed::boolean AS claimed, gitdb_id FROM hagane_purge_claim(sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz);

-- name: PurgeRepo :one
SELECT hagane_purge_repo(sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz)::boolean AS purged;

-- name: PurgeBranches :one
SELECT hagane_purge_branches(sqlc.arg(at)::timestamptz)::bigint AS removed;

-- name: DeleteOrg :one
SELECT hagane_delete_org(sqlc.arg(org_id)::uuid, sqlc.arg(at)::timestamptz)::boolean AS deleted;

-- name: ListDeletedOrgs :many
SELECT id::uuid AS id, login::text AS login, name::text AS name, deleted_at::timestamptz AS deleted_at,
  purge_after::timestamptz AS purge_after, repos::bigint AS repos
FROM hagane_deleted_orgs(sqlc.arg(enterprise_id)::uuid);

-- name: RestoreOrg :one
SELECT coalesce(org_id, '00000000-0000-0000-0000-000000000000')::uuid AS org_id, problem::text AS problem
FROM hagane_restore_org(sqlc.arg(enterprise_id)::uuid, sqlc.arg(org)::text, sqlc.arg(at)::timestamptz);

-- name: PurgeDuePrincipals :many
SELECT id::uuid AS id FROM hagane_purge_due_principals(sqlc.arg(at)::timestamptz);

-- name: PurgeClaimPrincipal :one
SELECT claimed::boolean AS claimed, gitdb_id FROM hagane_purge_claim_principal(sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz);

-- name: PurgePrincipal :one
SELECT hagane_purge_principal(sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz)::boolean AS purged;

-- name: PurgeDueOrgs :many
SELECT id::uuid AS id FROM hagane_purge_due_orgs(sqlc.arg(at)::timestamptz);

-- name: PurgeClaimOrg :one
SELECT claimed::boolean AS claimed, gitdb_org FROM hagane_purge_claim_org(sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz);

-- name: PurgeOrg :one
SELECT hagane_purge_org(sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz)::boolean AS purged;
