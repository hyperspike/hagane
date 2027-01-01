-- Bots and agents, under RLS. Writes go through hagane_* functions that
-- check who may manage the principal (00019).

-- name: ListWorkloads :many
-- An org's bots or agents (kind), by login; login '' lists every one.
SELECT p.id, p.login, p.display_name, p.description, p.spiffe_id, p.spiffe_permissions, p.created_at,
  coalesce(h.login, '')::text AS on_behalf_login
FROM principals p LEFT JOIN principals h ON h.id = p.on_behalf_of
WHERE p.org_id = sqlc.arg(org_id)::uuid AND p.kind = sqlc.arg(kind) AND p.deleted_at IS NULL
  AND (sqlc.arg(login)::text = '' OR lower(p.login) = lower(sqlc.arg(login)::text))
  AND p.login COLLATE "C" > sqlc.arg(after)::text
ORDER BY p.login COLLATE "C"
LIMIT sqlc.arg(lim);

-- name: AgentRepos :many
SELECT a.id AS agent_id, r.name AS repository, rl.name AS role
FROM repo_grants g JOIN repos r ON r.id = g.repo_id AND r.deleted_at IS NULL
JOIN roles rl ON rl.id = g.role_id
JOIN principals a ON a.id = g.principal_id
WHERE g.principal_id = ANY(sqlc.arg(agent_ids)::uuid[])
ORDER BY r.name COLLATE "C";

-- name: CreateWorkload :one
SELECT coalesce(hagane_create_workload(sqlc.arg(org_id)::uuid, sqlc.arg(kind)::text, sqlc.arg(login)::text,
  sqlc.arg(display_name)::text, sqlc.arg(description)::text, sqlc.narg(spiffe_id)::text, sqlc.arg(at)::timestamptz),
  '00000000-0000-0000-0000-000000000000')::uuid AS id;

-- name: UpdateWorkload :one
SELECT hagane_update_workload(sqlc.arg(id)::uuid, sqlc.narg(display_name)::text, sqlc.narg(description)::text,
  sqlc.arg(set_spiffe)::boolean, sqlc.narg(spiffe_id)::text)::boolean AS ok;

-- name: SetSpiffePermissions :one
SELECT hagane_set_spiffe_permissions(sqlc.arg(id)::uuid, sqlc.narg(permissions)::text[])::boolean AS ok;

-- name: DeleteWorkload :one
SELECT hagane_delete_workload(sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz)::boolean AS ok;

-- name: CanManage :one
SELECT hagane_can_manage(sqlc.arg(id)::uuid)::boolean AS ok;

-- name: MintWorkloadToken :one
SELECT coalesce(hagane_mint_workload_token(sqlc.arg(id)::uuid, sqlc.arg(secret_hash)::bytea, sqlc.arg(name)::text,
  sqlc.narg(permissions)::text[], sqlc.narg(repo_ids)::uuid[], sqlc.arg(expires_at)::timestamptz,
  sqlc.arg(at)::timestamptz, sqlc.arg(run)::text), '00000000-0000-0000-0000-000000000000')::uuid AS id;

-- name: RevokeWorkloadToken :one
SELECT hagane_revoke_workload_token(sqlc.arg(id)::uuid, sqlc.arg(token_id)::uuid, sqlc.arg(at)::timestamptz)::boolean AS ok;

-- name: WorkloadTokens :many
SELECT id::uuid AS id, name::text AS name, permissions::text[] AS permissions, repo_ids::uuid[] AS repo_ids,
  created_at::timestamptz AS created_at, expires_at::timestamptz AS expires_at,
  coalesce(last_used_at, 'epoch')::timestamptz AS last_used_at, (revoked_at IS NOT NULL)::boolean AS revoked,
  run::text AS run
FROM hagane_workload_tokens(sqlc.arg(id)::uuid);

-- name: SetAgentRepo :one
SELECT hagane_set_agent_repo(sqlc.arg(id)::uuid, sqlc.arg(repo_id)::uuid, sqlc.narg(role_id)::uuid)::boolean AS ok;

-- name: OrgRepoID :one
-- A repo of the org the caller can see, by name.
SELECT id, name FROM repos WHERE org_id = sqlc.arg(org_id) AND lower(name) = lower(sqlc.arg(name)) AND deleted_at IS NULL;

-- name: RepoNames :many
SELECT id, name FROM repos WHERE id = ANY(sqlc.arg(ids)::uuid[]);

-- name: ListEnterpriseBots :many
-- The enterprise's own bots (no org), by login; login '' lists every one.
SELECT p.id, p.login, p.display_name, p.description, p.spiffe_id, p.spiffe_permissions, p.created_at
FROM principals p
WHERE p.enterprise_id = sqlc.arg(enterprise_id)::uuid AND p.org_id IS NULL AND p.kind = 'bot' AND p.deleted_at IS NULL
  AND (sqlc.arg(login)::text = '' OR lower(p.login) = lower(sqlc.arg(login)::text))
  AND p.login COLLATE "C" > sqlc.arg(after)::text
ORDER BY p.login COLLATE "C"
LIMIT sqlc.arg(lim);

-- name: CreateEnterpriseBot :one
SELECT coalesce(hagane_create_enterprise_bot(sqlc.arg(enterprise_id)::uuid, sqlc.arg(login)::text,
  sqlc.arg(display_name)::text, sqlc.arg(description)::text, sqlc.narg(spiffe_id)::text, sqlc.arg(at)::timestamptz),
  '00000000-0000-0000-0000-000000000000')::uuid AS id;

-- name: EnterpriseTrustsDomain :one
SELECT hagane_enterprise_trusts_domain(sqlc.arg(enterprise_id)::uuid, sqlc.arg(trust_domain)::text)::boolean AS ok;

-- name: BotOrgs :many
SELECT login::text AS login FROM hagane_bot_orgs(sqlc.arg(id)::uuid);

-- name: EnterpriseRepoID :one
-- A repo of the enterprise the caller can see, by org and name.
SELECT r.id, (o.login || '/' || r.name)::text AS name FROM repos r JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
WHERE r.enterprise_id = sqlc.arg(enterprise_id) AND lower(o.login) = lower(sqlc.arg(org)::text)
  AND lower(r.name) = lower(sqlc.arg(name)::text) AND r.deleted_at IS NULL;

-- name: RepoFullNames :many
SELECT r.id, (o.login || '/' || r.name)::text AS name FROM repos r JOIN orgs o ON o.id = r.org_id
WHERE r.id = ANY(sqlc.arg(ids)::uuid[]);

-- name: MintUserToken :one
SELECT coalesce(hagane_mint_user_token(sqlc.arg(secret_hash)::bytea, sqlc.arg(name)::text, sqlc.narg(permissions)::text[],
  sqlc.narg(repo_ids)::uuid[], sqlc.arg(expires_at)::timestamptz, sqlc.arg(at)::timestamptz),
  '00000000-0000-0000-0000-000000000000')::uuid AS id;

-- name: RevokeUserToken :one
SELECT hagane_revoke_user_token(sqlc.arg(token_id)::uuid, sqlc.arg(at)::timestamptz)::boolean AS ok;

-- name: UserTokens :many
-- The caller's own API tokens, newest first (RLS shows only the caller's).
SELECT id, name, permissions, repo_ids, created_at, coalesce(expires_at, 'epoch')::timestamptz AS expires_at,
  coalesce(last_used_at, 'epoch')::timestamptz AS last_used_at, (revoked_at IS NOT NULL)::boolean AS revoked
FROM credentials WHERE principal_id = sqlc.arg(me)::uuid AND kind = 'token' AND expires_at IS NOT NULL
  AND device_grant_id IS NULL AND oauth_token_id IS NULL
ORDER BY created_at DESC, id;
