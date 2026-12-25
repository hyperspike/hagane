-- The audit log, under RLS (the tenant's records), newest first.

-- name: ListAuditLog :many
-- org_id narrows to one org's records; org_login does the same by login.
-- event matches exactly, or as a prefix when it ends in a dot.
SELECT a.seq, a.at, a.event, a.operation, a.actor_id, a.actor_login, a.actor_kind, a.on_behalf_login, a.credential_id,
  a.resource, a.approval_id, a.approved_by_login, a.source_ip, a.user_agent, a.detail, a.hash, a.prev_hash, a.run,
  coalesce(o.login, '')::text AS org_login
FROM audit_log a LEFT JOIN orgs o ON o.id = a.org_id
WHERE a.enterprise_id = sqlc.arg(enterprise_id)
  AND (sqlc.narg(org_id)::uuid IS NULL OR a.org_id = sqlc.narg(org_id)::uuid)
  AND (sqlc.arg(org_login)::text = '' OR lower(o.login) = lower(sqlc.arg(org_login)::text))
  AND (sqlc.arg(actor)::text = '' OR lower(a.actor_login) = lower(sqlc.arg(actor)::text))
  AND (sqlc.arg(event)::text = '' OR a.event = sqlc.arg(event)::text
    OR (right(sqlc.arg(event)::text, 1) = '.' AND starts_with(a.event, sqlc.arg(event)::text)))
  AND (sqlc.arg(resource)::text = '' OR a.resource = sqlc.arg(resource)::text)
  AND (sqlc.arg(run)::text = '' OR a.run = sqlc.arg(run)::text)
  AND (sqlc.narg(since)::timestamptz IS NULL OR a.at >= sqlc.narg(since)::timestamptz)
  AND (sqlc.narg(until)::timestamptz IS NULL OR a.at < sqlc.narg(until)::timestamptz)
  AND (sqlc.arg(before_seq)::bigint = 0 OR a.seq < sqlc.arg(before_seq)::bigint)
ORDER BY a.seq DESC
LIMIT sqlc.arg(lim);

-- name: VerifyAuditLog :one
SELECT checked::bigint AS checked, anchors_checked::bigint AS anchors_checked, coalesce(broken_at, 0)::bigint AS broken_at,
  coalesce(last_seq, 0)::bigint AS last_seq, coalesce(last_hash, ''::bytea)::bytea AS last_hash,
  coalesce(first_seq, 0)::bigint AS first_seq
FROM hagane_audit_verify(sqlc.arg(enterprise_id)::uuid, sqlc.arg(from_seq)::bigint);

-- name: ExportAuditLog :many
-- As ListAuditLog, oldest first from from_seq.
SELECT a.seq, a.at, a.event, a.operation, a.actor_id, a.actor_login, a.actor_kind, a.on_behalf_login, a.credential_id,
  a.resource, a.approval_id, a.approved_by_login, a.source_ip, a.user_agent, a.detail, a.hash, a.prev_hash, a.run,
  coalesce(o.login, '')::text AS org_login
FROM audit_log a LEFT JOIN orgs o ON o.id = a.org_id
WHERE a.enterprise_id = sqlc.arg(enterprise_id)
  AND (sqlc.narg(org_id)::uuid IS NULL OR a.org_id = sqlc.narg(org_id)::uuid)
  AND (sqlc.arg(org_login)::text = '' OR lower(o.login) = lower(sqlc.arg(org_login)::text))
  AND (sqlc.arg(actor)::text = '' OR lower(a.actor_login) = lower(sqlc.arg(actor)::text))
  AND (sqlc.arg(event)::text = '' OR a.event = sqlc.arg(event)::text
    OR (right(sqlc.arg(event)::text, 1) = '.' AND starts_with(a.event, sqlc.arg(event)::text)))
  AND (sqlc.arg(resource)::text = '' OR a.resource = sqlc.arg(resource)::text)
  AND (sqlc.arg(run)::text = '' OR a.run = sqlc.arg(run)::text)
  AND (sqlc.narg(since)::timestamptz IS NULL OR a.at >= sqlc.narg(since)::timestamptz)
  AND (sqlc.narg(until)::timestamptz IS NULL OR a.at < sqlc.narg(until)::timestamptz)
  AND a.seq >= sqlc.arg(from_seq)::bigint
ORDER BY a.seq
LIMIT sqlc.arg(lim);

-- name: ListAuditAnchors :many
SELECT seq, hash, at, location, retain_until FROM audit_anchors
WHERE enterprise_id = sqlc.arg(enterprise_id) AND (sqlc.arg(before_seq)::bigint = 0 OR seq < sqlc.arg(before_seq)::bigint)
ORDER BY seq DESC
LIMIT sqlc.arg(lim);

-- name: AuditStatus :one
SELECT coalesce(retention_days, 0)::int AS retention_days, head_seq::bigint AS head_seq, anchored_seq::bigint AS anchored_seq,
  coalesce(anchored_at, 'epoch')::timestamptz AS anchored_at, pruned_through::bigint AS pruned_through,
  (retention_days IS NOT NULL)::boolean AS has_retention, (anchored_at IS NOT NULL)::boolean AS anchored
FROM hagane_audit_status(sqlc.arg(enterprise_id)::uuid);

-- name: SetAuditRetention :one
SELECT hagane_set_audit_retention(sqlc.arg(enterprise_id)::uuid, sqlc.narg(days)::int)::boolean AS ok;

-- ---- streams ----

-- name: ListAuditStreams :many
SELECT id, name, kind, url, enabled, delivered_seq, last_error, last_attempt_at, last_success_at, created_at, classes,
  signals_at
FROM audit_streams WHERE enterprise_id = sqlc.arg(enterprise_id) AND deleted_at IS NULL
  AND (sqlc.narg(id)::uuid IS NULL OR id = sqlc.narg(id)::uuid)
ORDER BY lower(name), id;

-- name: CreateAuditStream :one
-- A new stream starts at the chain's head, or with backfill at its start.
-- Signals start from now either way: they aren't kept long enough to be
-- worth sending again.
INSERT INTO audit_streams (id, enterprise_id, name, kind, url, secret, enabled, delivered_seq, created_by, created_at, updated_at,
  classes, signals_at)
VALUES (sqlc.arg(id), sqlc.arg(enterprise_id), sqlc.arg(name), sqlc.arg(kind), sqlc.arg(url), sqlc.arg(secret), sqlc.arg(enabled),
  CASE WHEN sqlc.arg(backfill)::boolean THEN 0
    ELSE coalesce((SELECT max(seq) FROM audit_log WHERE enterprise_id = sqlc.arg(enterprise_id)), 0) END,
  hagane_current_principal(), sqlc.arg(at), sqlc.arg(at), sqlc.arg(classes)::text[], sqlc.arg(at))
RETURNING id;

-- name: UpdateAuditStream :execrows
UPDATE audit_streams SET name = coalesce(sqlc.narg(name), name), url = coalesce(sqlc.narg(url), url),
  secret = coalesce(sqlc.narg(secret), secret), enabled = coalesce(sqlc.narg(enabled), enabled),
  classes = coalesce(sqlc.narg(classes)::text[], classes), signals_at = coalesce(signals_at, sqlc.arg(at)),
  last_error = CASE WHEN sqlc.narg(url)::text IS NOT NULL OR sqlc.narg(secret)::text IS NOT NULL THEN '' ELSE last_error END,
  updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND enterprise_id = sqlc.arg(enterprise_id) AND deleted_at IS NULL;

-- name: DeleteAuditStream :execrows
UPDATE audit_streams SET deleted_at = sqlc.arg(at)::timestamptz, enabled = false, updated_at = sqlc.arg(at)::timestamptz
WHERE id = sqlc.arg(id) AND enterprise_id = sqlc.arg(enterprise_id) AND deleted_at IS NULL;

-- ---- the worker's (no principal) ----

-- name: AuditUnanchored :many
SELECT enterprise_id::uuid AS enterprise_id, slug::text AS slug, seq::bigint AS seq, hash::bytea AS hash
FROM hagane_audit_unanchored();

-- name: RecordAuditAnchor :one
SELECT hagane_audit_record_anchor(sqlc.arg(enterprise_id)::uuid, sqlc.arg(seq)::bigint, sqlc.arg(hash)::bytea,
  sqlc.arg(at)::timestamptz, sqlc.arg(location)::text, sqlc.arg(retain_until)::timestamptz)::boolean AS ok;

-- name: PendingAuditStreams :many
SELECT id::uuid AS id, enterprise_id::uuid AS enterprise_id, slug::text AS slug, kind::text AS kind, url::text AS url,
  secret::text AS secret, delivered_seq::bigint AS delivered_seq, classes::text[] AS classes,
  signals_at::timestamptz AS signals_at, signals_id::bigint AS signals_id,
  coalesce(retry_after, 'epoch')::timestamptz AS retry_after, findings_at::timestamptz AS findings_at,
  findings_id::uuid AS findings_id
FROM hagane_audit_pending_streams();

-- name: AuditStreamFindings :many
SELECT id::uuid AS id, raised_at::timestamptz AS raised_at, rule_id::text AS rule_id, severity::text AS severity,
  mode::text AS mode, state::text AS state, response::text AS response, group_key::text AS group_key,
  coalesce(principal_id, '00000000-0000-0000-0000-000000000000')::uuid AS principal_id, principal_login::text AS principal_login, principal_kind::text AS principal_kind,
  on_behalf_login::text AS on_behalf_login, coalesce(credential_id, '00000000-0000-0000-0000-000000000000')::uuid AS credential_id, org_login::text AS org_login, run::text AS run,
  source_ip::text AS source_ip, first_at::timestamptz AS first_at, last_at::timestamptz AS last_at, count::bigint AS count,
  evidence::jsonb AS evidence
FROM hagane_audit_stream_findings(sqlc.arg(id)::uuid, sqlc.arg(until)::timestamptz, sqlc.arg(lim)::int);

-- name: AuditStreamFindingsResult :exec
SELECT hagane_audit_stream_findings_result(sqlc.arg(id)::uuid, sqlc.arg(through_at)::timestamptz, sqlc.arg(through_id)::uuid,
  sqlc.arg(err)::text, sqlc.arg(at)::timestamptz);

-- name: AuditStreamSignalsResult :exec
SELECT hagane_audit_stream_signals_result(sqlc.arg(id)::uuid, sqlc.arg(through_at)::timestamptz, sqlc.arg(through_id)::bigint,
  sqlc.arg(err)::text, sqlc.arg(at)::timestamptz);

-- name: StreamSignalNames :many
SELECT kind::text AS kind, id::uuid AS id, name::text AS name
FROM hagane_signal_names(sqlc.arg(principals)::uuid[], sqlc.arg(orgs)::uuid[], sqlc.arg(repos)::uuid[]);

-- name: AuditStreamBatch :many
SELECT a.seq, a.at, a.event, a.operation, a.actor_id, a.actor_login, a.actor_kind, a.on_behalf_login, a.credential_id,
  a.resource, a.approval_id, a.approved_by_login, a.source_ip, a.user_agent, a.detail, a.hash, a.prev_hash, a.run,
  coalesce((SELECT login FROM orgs WHERE id = a.org_id), '')::text AS org_login
FROM hagane_audit_stream_batch(sqlc.arg(id)::uuid, sqlc.arg(lim)::int) a;

-- name: AuditStreamResult :exec
SELECT hagane_audit_stream_result(sqlc.arg(id)::uuid, sqlc.arg(through)::bigint, sqlc.arg(err)::text, sqlc.arg(at)::timestamptz);

-- name: PruneAuditLog :many
SELECT enterprise_id::uuid AS enterprise_id, through::bigint AS through, removed::bigint AS removed
FROM hagane_audit_prune(sqlc.arg(at)::timestamptz);
