-- The audit log, under RLS (the tenant's records), newest first.

-- name: ListAuditLog :many
-- org_id narrows to one org's records; org_login does the same by login.
-- event matches exactly, or as a prefix when it ends in a dot.
SELECT a.seq, a.at, a.event, a.operation, a.actor_id, a.actor_login, a.actor_kind, a.on_behalf_login, a.credential_id,
  a.resource, a.approval_id, a.approved_by_login, a.source_ip, a.user_agent, a.detail, a.hash, a.prev_hash,
  coalesce(o.login, '')::text AS org_login
FROM audit_log a LEFT JOIN orgs o ON o.id = a.org_id
WHERE a.enterprise_id = sqlc.arg(enterprise_id)
  AND (sqlc.narg(org_id)::uuid IS NULL OR a.org_id = sqlc.narg(org_id)::uuid)
  AND (sqlc.arg(org_login)::text = '' OR lower(o.login) = lower(sqlc.arg(org_login)::text))
  AND (sqlc.arg(actor)::text = '' OR lower(a.actor_login) = lower(sqlc.arg(actor)::text))
  AND (sqlc.arg(event)::text = '' OR a.event = sqlc.arg(event)::text
    OR (right(sqlc.arg(event)::text, 1) = '.' AND starts_with(a.event, sqlc.arg(event)::text)))
  AND (sqlc.arg(resource)::text = '' OR a.resource = sqlc.arg(resource)::text)
  AND (sqlc.narg(since)::timestamptz IS NULL OR a.at >= sqlc.narg(since)::timestamptz)
  AND (sqlc.narg(until)::timestamptz IS NULL OR a.at < sqlc.narg(until)::timestamptz)
  AND (sqlc.arg(before_seq)::bigint = 0 OR a.seq < sqlc.arg(before_seq)::bigint)
ORDER BY a.seq DESC
LIMIT sqlc.arg(lim);

-- name: VerifyAuditLog :one
SELECT checked::bigint AS checked, coalesce(broken_at, 0)::bigint AS broken_at, coalesce(last_seq, 0)::bigint AS last_seq,
  coalesce(last_hash, ''::bytea)::bytea AS last_hash
FROM hagane_audit_verify(sqlc.arg(enterprise_id)::uuid, sqlc.arg(from_seq)::bigint);
