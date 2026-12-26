-- Workload authorization grants (00187, 00188).

-- name: ListAgentIssuers :many
SELECT id, issuer, platform, tenant, jwks, pasted, refreshed_at, refresh_error, created_at FROM agent_issuers
WHERE enterprise_id = sqlc.arg(enterprise_id) AND (sqlc.narg(id)::uuid IS NULL OR id = sqlc.narg(id)::uuid)
ORDER BY issuer, id;

-- name: CreateAgentIssuer :one
INSERT INTO agent_issuers (enterprise_id, issuer, platform, tenant, jwks, pasted, refreshed_at, created_by, created_at)
VALUES (sqlc.arg(enterprise_id), sqlc.arg(issuer), sqlc.arg(platform), sqlc.arg(tenant), sqlc.arg(jwks), sqlc.arg(pasted),
  sqlc.narg(refreshed_at), hagane_current_principal(), sqlc.arg(at))
RETURNING id;

-- name: DeleteAgentIssuer :one
DELETE FROM agent_issuers WHERE enterprise_id = sqlc.arg(enterprise_id) AND id = sqlc.arg(id)
RETURNING issuer;

-- name: WagBindings :many
SELECT principal_id::uuid AS principal_id, issuer::text AS issuer, agent_id::text AS agent_id, scopes::text[] AS scopes,
  repo_ids::uuid[] AS repo_ids, sub::text AS sub, nickname::text AS nickname
FROM hagane_wag_bindings(sqlc.arg(principals)::uuid[]);

-- name: SetWagBinding :one
SELECT hagane_set_wag_binding(sqlc.arg(principal_id)::uuid, sqlc.arg(issuer)::text, sqlc.arg(agent_id)::text,
  sqlc.narg(scopes)::text[], sqlc.narg(repo_ids)::uuid[], sqlc.arg(at)::timestamptz)::text AS problem;

-- name: UnsetWagBinding :one
SELECT hagane_unset_wag_binding(sqlc.arg(principal_id)::uuid, sqlc.arg(at)::timestamptz)::text AS problem;

-- ---- the token endpoint and key refresh (no principal) ----

-- name: AgentIssuerKeys :many
SELECT id::uuid AS id, enterprise_id::uuid AS enterprise_id, enterprise_slug::text AS enterprise_slug,
  platform::text AS platform, tenant::text AS tenant, jwks::jsonb AS jwks, pasted::boolean AS pasted
FROM hagane_agent_issuer_keys(sqlc.arg(issuer)::text);

-- name: AgentIssuerStore :exec
SELECT hagane_agent_issuer_store(sqlc.arg(id)::uuid, sqlc.narg(jwks)::jsonb, sqlc.arg(err)::text, sqlc.arg(at)::timestamptz);

-- name: AgentIssuersDue :many
SELECT id::uuid AS id, issuer::text AS issuer FROM hagane_agent_issuers_due(sqlc.arg(at)::timestamptz);

-- name: WagBindingFor :one
SELECT problem::text AS problem, principal_id::uuid AS principal_id, coalesce(kind, '')::text AS kind, coalesce(login, '')::text AS login,
  org_id::uuid AS org_id, enterprise_id::uuid AS enterprise_id, scopes::text[] AS scopes, repo_ids::uuid[] AS repo_ids
FROM hagane_wag_binding_for(sqlc.arg(issuer_id)::uuid, sqlc.arg(agent_id)::text);

-- name: MintWag :one
SELECT problem::text AS problem, credential::uuid AS credential
FROM hagane_mint_wag(sqlc.arg(principal_id)::uuid, sqlc.arg(issuer_id)::uuid, sqlc.arg(agent_id)::text, sqlc.arg(jti)::text,
  sqlc.arg(jti_expires)::timestamptz, sqlc.arg(sub)::text, sqlc.arg(nickname)::text, sqlc.arg(secret_hash)::bytea,
  sqlc.narg(permissions)::text[], sqlc.narg(repo_ids)::uuid[], sqlc.arg(expires_at)::timestamptz, sqlc.arg(at)::timestamptz);

-- name: WagGC :one
SELECT hagane_wag_gc(sqlc.arg(at)::timestamptz)::bigint AS removed;

-- ---- slice 3 (00191) ----

-- name: WagTaint :many
SELECT principal_id::uuid AS principal_id, untrusted::text AS untrusted, owners::int AS owners, updated_at::timestamptz AS updated_at
FROM hagane_wag_taint(sqlc.arg(principals)::uuid[], sqlc.arg(at)::timestamptz);

-- name: WagClearTaint :one
SELECT hagane_wag_clear_taint(sqlc.arg(principal_id)::uuid)::text AS problem;

-- ---- slice 4 (00192): workspace bindings ----

-- name: WagWorkspaces :many
SELECT id::uuid AS id, issuer::text AS issuer, workspace::text AS workspace, kind::text AS kind, sponsor::text AS sponsor,
  scopes::text[] AS scopes, repo_ids::uuid[] AS repo_ids, grants::jsonb AS grants, pending::int AS pending,
  created_at::timestamptz AS created_at
FROM hagane_wag_workspaces(sqlc.arg(org_id)::uuid);

-- name: SetWagWorkspace :one
SELECT problem::text AS problem, coalesce(id, '00000000-0000-0000-0000-000000000000')::uuid AS id
FROM hagane_set_wag_workspace(sqlc.arg(org_id)::uuid, sqlc.arg(issuer)::text, sqlc.arg(workspace)::text, sqlc.arg(kind)::text,
  sqlc.narg(scopes)::text[], sqlc.narg(repo_ids)::uuid[], sqlc.arg(grants)::jsonb, sqlc.arg(at)::timestamptz);

-- name: UnsetWagWorkspace :one
SELECT problem::text AS problem, workspace::text AS workspace
FROM hagane_unset_wag_workspace(sqlc.arg(org_id)::uuid, sqlc.arg(id)::uuid);

-- name: WagPending :many
SELECT id::uuid AS id, workspace_id::uuid AS workspace_id, issuer::text AS issuer, workspace::text AS workspace, kind::text AS kind,
  agent_id::text AS agent_id, sub::text AS sub, nickname::text AS nickname, state::text AS state, first_at::timestamptz AS first_at,
  last_at::timestamptz AS last_at, decided_by::text AS decided_by,
  coalesce(decided_at, 'epoch')::timestamptz AS decided_at
FROM hagane_wag_pending(sqlc.arg(org_id)::uuid, sqlc.arg(all_)::boolean);

-- name: ApproveWag :one
SELECT problem::text AS problem, coalesce(principal_id, '00000000-0000-0000-0000-000000000000')::uuid AS principal_id
FROM hagane_approve_wag(sqlc.arg(org_id)::uuid, sqlc.arg(id)::uuid, sqlc.arg(login)::text, sqlc.arg(display_name)::text,
  sqlc.arg(at)::timestamptz);

-- name: RejectWag :one
SELECT hagane_reject_wag(sqlc.arg(org_id)::uuid, sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz)::text AS problem;

-- name: WagPend :one
SELECT state::text AS state, created::boolean AS created, org_id::uuid AS org_id
FROM hagane_wag_pend(sqlc.arg(issuer_id)::uuid, sqlc.arg(agent_id)::text, sqlc.arg(workspace)::text, sqlc.arg(sub)::text,
  sqlc.arg(nickname)::text, sqlc.arg(at)::timestamptz);
