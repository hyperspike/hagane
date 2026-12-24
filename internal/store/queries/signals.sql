-- Security signals (00139). The workers' run as no one, through these
-- functions alone; the reads run in the request's transaction.

-- name: SignalRepo :many
SELECT r.id::uuid AS id, r.enterprise_id::uuid AS enterprise_id, r.org_id::uuid AS org_id
FROM hagane_signal_repo(sqlc.arg(gitdb_id)::bigint) AS r;

-- name: SignalPrincipal :many
SELECT p.id::uuid AS id, p.kind::text AS kind, p.on_behalf_of::uuid AS on_behalf_of, p.enterprise_id::uuid AS enterprise_id
FROM hagane_signal_principal(sqlc.arg(principal)::bigint, sqlc.arg(acting_for)::bigint) AS p;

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
