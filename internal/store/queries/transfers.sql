-- Repository transfers, under RLS (the request's transaction).

-- name: LapseTransfers :exec
-- A pending offer past its expiry is expired (gitdb lapses its own).
UPDATE repo_transfers SET state = 'expired', decided_at = expires_at
WHERE repo_id = sqlc.arg(repo_id) AND state = 'pending' AND expires_at <= sqlc.arg(now)::timestamptz;

-- name: CreateTransfer :one
INSERT INTO repo_transfers (enterprise_id, repo_id, repo_name, gitdb_id, from_org, to_org, offered_by, created_at, expires_at)
SELECT r.enterprise_id, r.id, r.name, r.gitdb_id, r.org_id, sqlc.arg(to_org), sqlc.arg(offered_by), sqlc.arg(now), sqlc.arg(expires_at)
FROM repos r WHERE r.id = sqlc.arg(repo_id)
RETURNING id;

-- name: GetTransfer :one
SELECT x.id, x.repo_id, x.repo_name AS name, coalesce(x.gitdb_id, 0)::bigint AS gitdb_id, x.from_org, fo.login AS from_login, x.to_org, t.login AS to_login, t.gitdb_org AS to_gitdb_org,
  fo.gitdb_org AS from_gitdb_org, fo.personal_principal_id AS from_user,
  CASE WHEN x.state = 'pending' AND x.expires_at <= sqlc.arg(now)::timestamptz THEN 'expired' ELSE x.state END::text AS state,
  x.teams, x.created_at, x.expires_at, x.decided_at
FROM repo_transfers x
JOIN orgs fo ON fo.id = x.from_org JOIN orgs t ON t.id = x.to_org
WHERE x.id = sqlc.arg(id);

-- name: PendingTransfer :one
SELECT x.id FROM repo_transfers x
WHERE x.repo_id = sqlc.arg(repo_id) AND x.state = 'pending' AND x.expires_at > sqlc.arg(now)::timestamptz;

-- name: ListOrgTransfers :many
SELECT x.id FROM repo_transfers x
WHERE x.to_org = sqlc.arg(org_id) AND x.state = 'pending' AND x.expires_at > sqlc.arg(now)::timestamptz
  AND (x.created_at, x.id::text) > (sqlc.arg(after_at)::timestamptz, sqlc.arg(after_id)::text)
ORDER BY x.created_at, x.id::text
LIMIT sqlc.arg(lim);

-- name: DecideTransfer :one
UPDATE repo_transfers SET state = sqlc.arg(state), decided_at = sqlc.arg(now)::timestamptz, decided_by = sqlc.arg(by)::uuid
WHERE id = sqlc.arg(id) AND state = 'pending' AND expires_at > sqlc.arg(now)::timestamptz
RETURNING id;

-- name: CompleteTransfer :one
SELECT hagane_complete_transfer(sqlc.arg(id)::uuid, sqlc.arg(teams)::jsonb, sqlc.arg(now)::timestamptz)::uuid AS repo_id;


-- name: SetTransferExpiry :exec
UPDATE repo_transfers SET expires_at = sqlc.arg(expires_at) WHERE id = sqlc.arg(id);

-- name: TransferTarget :one
-- An org by login, with its enterprise (orgs are visible to all).
-- A user's personal org is no target: repositories move between orgs.
SELECT id, enterprise_id, login, gitdb_org FROM orgs WHERE lower(login) = lower(sqlc.arg(login)) AND deleted_at IS NULL
  AND personal_principal_id IS NULL;

-- name: OrgHasRepoNamed :one
-- Whether the org has a live repo by the name; past RLS, since the new org
-- may have a private repo the offerer can't see.
SELECT hagane_org_has_repo(sqlc.arg(org_id)::uuid, sqlc.arg(name)::text)::boolean AS taken;
