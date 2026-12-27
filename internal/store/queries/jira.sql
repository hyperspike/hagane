-- name: OrgJira :many
SELECT org_id, site_url, cloud_id, client_id, created_by, created_at, last_at, last_status, last_error, failures
FROM jira_connections WHERE org_id = sqlc.arg(org_id);

-- name: SaveJira :exec
INSERT INTO jira_connections (org_id, enterprise_id, site_url, cloud_id, client_id, secret, created_by, created_at, seq, next_at)
SELECT o.id, o.enterprise_id, sqlc.arg(site_url), sqlc.arg(cloud_id), sqlc.arg(client_id), sqlc.arg(secret), hagane_current_principal(),
  sqlc.arg(at), hagane_events_top(o.enterprise_id), sqlc.arg(at)
FROM orgs o WHERE o.id = sqlc.arg(org_id)
ON CONFLICT (org_id) DO UPDATE SET site_url = EXCLUDED.site_url, cloud_id = EXCLUDED.cloud_id, client_id = EXCLUDED.client_id,
  secret = EXCLUDED.secret, failures = 0, last_error = '', next_at = EXCLUDED.next_at;

-- name: DeleteJira :execrows
DELETE FROM jira_connections WHERE org_id = sqlc.arg(org_id);

-- name: JiraClaim :many
SELECT c.org_id::uuid AS org_id, c.enterprise_id::uuid AS enterprise_id, c.cloud_id::text AS cloud_id, c.client_id::text AS client_id,
  c.secret::text AS secret, c.seq::bigint AS seq, c.failures::int AS failures
FROM hagane_jira_claim(sqlc.arg(now)::timestamptz, sqlc.arg(until)::timestamptz, sqlc.arg(lease)::uuid, sqlc.arg(lim)::int) c;

-- name: JiraEvents :many
SELECT e.seq::bigint AS seq, e.type::text AS type, e.repo_id::uuid AS repo_id, e.repo_full_name::text AS repo_full_name,
  e.payload::jsonb AS payload, e.at::timestamptz AS at, e.actor_login::text AS actor_login
FROM hagane_jira_events(sqlc.arg(org_id)::uuid, sqlc.arg(after)::bigint, sqlc.arg(lim)::int) e;

-- name: JiraDone :one
SELECT hagane_jira_done(sqlc.arg(org_id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(upto)::bigint, sqlc.arg(at)::timestamptz,
  sqlc.arg(status)::text, sqlc.arg(error)::text, sqlc.arg(next)::timestamptz)::boolean;
