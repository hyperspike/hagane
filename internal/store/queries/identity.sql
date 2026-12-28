-- name: Authenticate :one
-- Runs before the request transaction (no principal yet): the function is
-- SECURITY DEFINER and returns only a live credential's own row.
SELECT credential_id::uuid AS credential_id, credential_kind::text AS credential_kind,
  permissions::text[] AS permissions, repo_ids::uuid[] AS repo_ids, principal_id::uuid AS principal_id,
  login::text AS login, kind::text AS kind, enterprise_id::uuid AS enterprise_id,
  coalesce(on_behalf_of, '00000000-0000-0000-0000-000000000000')::uuid AS on_behalf_of,
  on_behalf_login::text AS on_behalf_login,
  coalesce(last_used_at, 'epoch')::timestamptz AS last_used_at, gitdb_user::text AS gitdb_user,
  frozen::text AS frozen, frozen_reason::text AS frozen_reason,
  coalesce(valid_until, 'epoch')::timestamptz AS valid_until,
  authenticated_at::timestamptz AS authenticated_at, step_up_pending::boolean AS step_up_pending,
  provider_slug::text AS provider_slug, step_up_max_age::int AS step_up_max_age,
  dbsc_enabled::boolean AS dbsc_enabled, dbsc_bound::boolean AS dbsc_bound,
  coalesce(dbsc_cookie_hash, '')::bytea AS dbsc_cookie_hash,
  coalesce(dbsc_cookie_expires, 'epoch')::timestamptz AS dbsc_cookie_expires,
  coalesce(dbsc_prev_hash, '')::bytea AS dbsc_prev_hash,
  coalesce(dbsc_prev_expires, 'epoch')::timestamptz AS dbsc_prev_expires
FROM hagane_authenticate(sqlc.arg(secret_hash)::bytea, sqlc.arg(at)::timestamptz);

-- name: TouchCredential :exec
SELECT hagane_touch_credential(sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz);

-- name: InsertApproval :exec
INSERT INTO approvals (id, enterprise_id, agent_id, on_behalf_of, operation, method, path, body,
  request_digest, state, requested_at, expires_at)
VALUES (sqlc.arg(id), sqlc.arg(enterprise_id), sqlc.arg(agent_id), sqlc.arg(on_behalf_of), sqlc.arg(operation),
  sqlc.arg(method), sqlc.arg(path), sqlc.arg(body), sqlc.arg(request_digest), 'pending',
  sqlc.arg(requested_at), sqlc.arg(expires_at));

-- name: GetApproval :one
-- The state is computed: pending or approved past expires_at is expired.
SELECT a.id, a.operation, a.method, a.path, a.body, a.request_digest, a.reason,
  a.requested_at, a.expires_at, a.decided_at, a.decided_by, a.agent_id, a.on_behalf_of,
  CASE WHEN a.state IN ('pending', 'approved') AND a.expires_at <= sqlc.arg(now)::timestamptz
       THEN 'expired' ELSE a.state END::text AS state,
  ag.login AS agent_login, h.login AS on_behalf_login, coalesce(d.login, '')::text AS decided_by_login
FROM approvals a
JOIN principals ag ON ag.id = a.agent_id
JOIN principals h ON h.id = a.on_behalf_of
LEFT JOIN principals d ON d.id = a.decided_by
WHERE a.id = sqlc.arg(id);

-- name: ListApprovals :many
-- Approvals the caller asked for (agents) or must decide (humans) in one
-- state, newest first. The cursor is the last item's (requested_at, id).
SELECT a.id, a.operation, a.method, a.path, a.body, a.request_digest, a.reason,
  a.requested_at, a.expires_at, a.decided_at, a.decided_by, a.agent_id, a.on_behalf_of,
  s.state, ag.login AS agent_login, h.login AS on_behalf_login, coalesce(d.login, '')::text AS decided_by_login
FROM approvals a
CROSS JOIN LATERAL (SELECT CASE WHEN a.state IN ('pending', 'approved') AND a.expires_at <= sqlc.arg(now)::timestamptz
       THEN 'expired' ELSE a.state END::text AS state) s
JOIN principals ag ON ag.id = a.agent_id
JOIN principals h ON h.id = a.on_behalf_of
LEFT JOIN principals d ON d.id = a.decided_by
WHERE (a.agent_id = sqlc.arg(principal_id) OR a.on_behalf_of = sqlc.arg(principal_id))
  AND s.state = sqlc.arg(state)::text
  AND (sqlc.narg(before_at)::timestamptz IS NULL
       OR (a.requested_at, a.id) < (sqlc.narg(before_at)::timestamptz, sqlc.narg(before_id)::uuid))
ORDER BY a.requested_at DESC, a.id DESC
LIMIT sqlc.arg(lim);

-- name: DecideApproval :one
-- Pending and unexpired only; an approval gets a fresh window for the agent
-- to use it.
UPDATE approvals SET state = sqlc.arg(state), decided_by = sqlc.arg(decided_by)::uuid, decided_at = sqlc.arg(now)::timestamptz,
  reason = sqlc.arg(reason), expires_at = sqlc.arg(expires_at)
WHERE id = sqlc.arg(id) AND state = 'pending' AND expires_at > sqlc.arg(now)
RETURNING id;

-- name: UseApproval :one
-- Spends an approved, unexpired approval exactly once.
UPDATE approvals SET state = 'used'
WHERE id = sqlc.arg(id) AND state = 'approved' AND expires_at > sqlc.arg(now)
RETURNING id;

-- name: InsertAudit :exec
INSERT INTO audit_log (enterprise_id, at, event, operation, actor_id, actor_login, actor_kind, on_behalf_of,
  on_behalf_login, credential_id, resource, approval_id, approved_by, approved_by_login, source_ip, user_agent, detail, org_id)
VALUES (sqlc.arg(enterprise_id), sqlc.arg(at), sqlc.arg(event), sqlc.arg(operation), sqlc.narg(actor_id),
  sqlc.arg(actor_login), sqlc.arg(actor_kind), sqlc.narg(on_behalf_of), sqlc.arg(on_behalf_login),
  sqlc.narg(credential_id), sqlc.arg(resource), sqlc.narg(approval_id), sqlc.narg(approved_by),
  sqlc.arg(approved_by_login), sqlc.arg(source_ip), sqlc.arg(user_agent), coalesce(sqlc.narg(detail)::jsonb, '{}'),
  sqlc.narg(org_id)::uuid);

-- name: ListAudit :many
SELECT * FROM audit_log WHERE id > sqlc.arg(after) ORDER BY id LIMIT sqlc.arg(lim);

-- name: CurrentPrincipal :one
-- The caller, for getAuthenticatedUser.
SELECT p.login, p.kind, p.display_name, e.slug AS enterprise, coalesce(h.login, '')::text AS on_behalf_of,
  coalesce(a.hash, '')::text AS avatar_hash
FROM principals p
JOIN enterprises e ON e.id = p.enterprise_id
LEFT JOIN principals h ON h.id = p.on_behalf_of
LEFT JOIN avatars a ON a.principal_id = p.id
WHERE p.id = sqlc.arg(id) AND p.deleted_at IS NULL;

-- name: GetProfile :one
-- A user, bot or agent by login, for getUser. RLS keeps it to the caller's
-- enterprise; a purged principal's tombstone keeps deleted_at.
SELECT p.login, p.kind, p.display_name, p.created_at, coalesce(h.login, '')::text AS on_behalf_of,
  coalesce(a.hash, '')::text AS avatar_hash
FROM principals p
LEFT JOIN principals h ON h.id = p.on_behalf_of
LEFT JOIN avatars a ON a.principal_id = p.id
WHERE lower(p.login) = lower(sqlc.arg(login)) AND p.deleted_at IS NULL;
