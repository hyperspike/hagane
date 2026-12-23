-- name: CreateWebhook :one
INSERT INTO webhooks (id, enterprise_id, org_id, repo_id, url, secret, events, active, format, confidential, created_by, created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(enterprise_id), sqlc.narg(org_id), sqlc.narg(repo_id), sqlc.arg(url), sqlc.arg(secret),
  sqlc.arg(events)::text[], sqlc.arg(active), sqlc.arg(format), sqlc.arg(confidential), sqlc.narg(created_by), sqlc.arg(at), sqlc.arg(at))
RETURNING id;

-- name: ListWebhooks :many
-- A repo's or an org's hooks, oldest first, after a (created_at, id) key.
SELECT * FROM webhooks
WHERE repo_id IS NOT DISTINCT FROM sqlc.narg(repo_id)::uuid AND org_id IS NOT DISTINCT FROM sqlc.narg(org_id)::uuid
  AND (created_at, id) > (sqlc.arg(after_at)::timestamptz, sqlc.arg(after_id)::uuid)
ORDER BY created_at, id LIMIT sqlc.arg(lim);

-- name: GetWebhook :one
SELECT * FROM webhooks
WHERE id = sqlc.arg(id) AND repo_id IS NOT DISTINCT FROM sqlc.narg(repo_id)::uuid AND org_id IS NOT DISTINCT FROM sqlc.narg(org_id)::uuid;

-- name: UpdateWebhook :execrows
UPDATE webhooks SET url = coalesce(sqlc.narg(url), url), events = coalesce(sqlc.narg(events)::text[], events),
  active = coalesce(sqlc.narg(active), active), secret = coalesce(sqlc.narg(secret), secret),
  format = coalesce(sqlc.narg(format), format),
  confidential = coalesce(sqlc.narg(confidential), confidential), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND repo_id IS NOT DISTINCT FROM sqlc.narg(repo_id)::uuid AND org_id IS NOT DISTINCT FROM sqlc.narg(org_id)::uuid;

-- name: DeleteWebhook :execrows
DELETE FROM webhooks
WHERE id = sqlc.arg(id) AND repo_id IS NOT DISTINCT FROM sqlc.narg(repo_id)::uuid AND org_id IS NOT DISTINCT FROM sqlc.narg(org_id)::uuid;

-- name: ListWebhookDeliveries :many
-- Newest event first, before an event seq (a hook has one delivery per event).
SELECT * FROM webhook_deliveries
WHERE webhook_id = sqlc.arg(webhook_id) AND event_seq < sqlc.arg(before_seq)::bigint
ORDER BY event_seq DESC LIMIT sqlc.arg(lim);

-- name: RedeliverWebhookDelivery :one
UPDATE webhook_deliveries SET state = 'pending', attempts = 0, next_attempt_at = sqlc.arg(at), delivered_at = NULL
WHERE id = sqlc.arg(id) AND webhook_id = sqlc.arg(webhook_id)
RETURNING *;

-- name: WebhookFanout :one
SELECT hagane_webhook_fanout(sqlc.arg(lim)::int, sqlc.arg(at)::timestamptz)::int AS made;

-- name: WebhookDue :many
SELECT id::uuid AS id, webhook_id::uuid AS webhook_id, attempts::int AS attempts, url::text AS url, secret::text AS secret,
  event_id::uuid AS event_id, seq::bigint AS seq, type::text AS type, event_at::timestamptz AS event_at,
  actor_login::text AS actor_login, actor_kind::text AS actor_kind, on_behalf_login::text AS on_behalf_login,
  coalesce(repo_id, '00000000-0000-0000-0000-000000000000')::uuid AS repo_id, repo_full_name::text AS repo_full_name,
  coalesce(org_id, '00000000-0000-0000-0000-000000000000')::uuid AS org_id, org_login::text AS org_login, payload::jsonb AS payload, format::text AS format
FROM hagane_webhook_due(sqlc.arg(lim)::int, sqlc.arg(at)::timestamptz, make_interval(secs => sqlc.arg(lease_secs)::int));

-- name: WebhookAttempt :exec
SELECT hagane_webhook_attempt(sqlc.arg(id)::uuid, sqlc.arg(ok)::boolean, sqlc.narg(status)::int, sqlc.arg(err)::text,
  sqlc.arg(ms)::int, sqlc.narg(next_at)::timestamptz, sqlc.arg(at)::timestamptz);

-- name: WebhookPrune :one
SELECT hagane_webhook_prune(sqlc.arg(before)::timestamptz)::bigint AS removed;

-- name: WebhookContext :one
SELECT coalesce(hagane_webhook_context(sqlc.arg(id)::uuid), 'null')::jsonb AS context;
