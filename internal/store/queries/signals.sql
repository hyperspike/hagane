-- Security signals (00139). The workers' run as no one, through these
-- functions alone; the reads run in the request's transaction.

-- name: SignalRepo :many
SELECT r.id::uuid AS id, r.enterprise_id::uuid AS enterprise_id, r.org_id::uuid AS org_id
FROM hagane_signal_repo(sqlc.arg(gitdb_id)::bigint) AS r;

-- name: SignalPrincipal :many
SELECT p.id::uuid AS id, p.kind::text AS kind, p.on_behalf_of::uuid AS on_behalf_of, p.enterprise_id::uuid AS enterprise_id
FROM hagane_signal_principal(sqlc.arg(principal)::bigint, sqlc.arg(acting_for)::bigint) AS p;

-- name: SignalSSHKey :many
-- The user SSH key gitdb knows as credential gitdb_id, with when it was
-- last used before at; and the use at at recorded (00623).
SELECT k.id::uuid AS id, k.principal_id::uuid AS principal_id, k.enterprise_id::uuid AS enterprise_id, k.kind::text AS kind,
  coalesce(k.on_behalf_of, '00000000-0000-0000-0000-000000000000')::uuid AS on_behalf_of, k.created_at::timestamptz AS created_at,
  coalesce(k.last_used_at, 'epoch')::timestamptz AS last_used_at
FROM hagane_signal_ssh_key(sqlc.arg(gitdb_id)::bigint, sqlc.arg(at)::timestamptz) AS k;

-- name: SignalsRetention :many
SELECT r.enterprise_id::uuid AS enterprise_id, r.days::int AS days, r.held::boolean AS held
FROM hagane_signals_retention() AS r;

-- name: SignalsAnchor :exec
SELECT hagane_signals_anchor(sqlc.arg(enterprise_id)::uuid, sqlc.arg(detail)::jsonb, sqlc.arg(at)::timestamptz);

-- name: SignalsAnchored :many
-- The anchors of the hours that start in [since, until), as the audit log
-- holds them for the caller.
SELECT a.seq, a.at, a.detail
FROM audit_log a
WHERE a.enterprise_id = sqlc.arg(enterprise_id)::uuid AND a.event = 'signals.anchored'
  AND (a.detail->>'from')::timestamptz >= sqlc.arg(since)::timestamptz
  AND (a.detail->>'from')::timestamptz < sqlc.arg(until)::timestamptz
ORDER BY (a.detail->>'from')::timestamptz, a.seq;

-- name: SignalPrincipals :many
-- Logins for the principals named in a page of signals, as the caller may
-- see them.
SELECT p.id, p.login, p.kind FROM principals p WHERE p.id = ANY(sqlc.arg(ids)::uuid[]);

-- name: SignalRepos :many
SELECT r.id, (o.login || '/' || r.name)::text AS full_name
FROM repos r JOIN orgs o ON o.id = r.org_id
WHERE r.id = ANY(sqlc.arg(ids)::uuid[]);

-- name: SignalOrgs :many
SELECT o.id, o.login FROM orgs o WHERE o.id = ANY(sqlc.arg(ids)::uuid[]);

-- name: SignalPrincipalByLogin :many
-- The principal with a login in an enterprise, for a filter; a user is
-- enterprise-wide, a bot or agent within its org.
SELECT p.id FROM principals p
WHERE p.enterprise_id = sqlc.arg(enterprise_id)::uuid AND lower(p.login) = lower(sqlc.arg(login)::text) AND p.deleted_at IS NULL;

-- name: SignalSettings :many
SELECT s.enterprise_id::uuid AS enterprise_id, s.geo::text AS geo, s.org_addresses::boolean AS org_addresses,
  s.retention_days::int AS retention_days
FROM hagane_signal_settings() AS s;

-- name: SignalOrg :many
SELECT o.enterprise_id::uuid AS enterprise_id, o.org_id::uuid AS org_id FROM hagane_signal_org(sqlc.arg(login)::text) AS o;

-- name: SetSignalSettings :one
SELECT hagane_set_signal_settings(sqlc.arg(enterprise_id)::uuid, sqlc.narg(days)::int, sqlc.narg(geo)::text,
  sqlc.narg(org_addresses)::boolean, sqlc.narg(per_person)::boolean)::boolean AS ok;

-- name: GetSignalSettings :one
-- The request's enterprise's settings, as its owners may read them.
SELECT e.signals_retention_days, e.signals_geo, e.signals_org_addresses, e.signals_per_person_views FROM enterprises e
WHERE e.id = sqlc.arg(id);

-- name: AuditRefusedIP :exec
SELECT hagane_audit_refused_ip(sqlc.arg(principal)::uuid, sqlc.narg(credential)::uuid, sqlc.narg(org)::uuid, sqlc.arg(op)::text,
  sqlc.arg(refused)::bigint, sqlc.arg(ip)::text, sqlc.arg(user_agent)::text, sqlc.arg(at)::timestamptz);

-- name: GetSessionSettings :one
-- The request's enterprise's session settings (00364).
SELECT e.step_up_max_age, e.device_bound_sessions FROM enterprises e WHERE e.id = sqlc.arg(id);

-- name: SetSessionSettings :one
SELECT hagane_set_session_settings(sqlc.arg(enterprise_id)::uuid, sqlc.narg(max_age)::int, sqlc.narg(dbsc)::boolean)::boolean AS ok;
