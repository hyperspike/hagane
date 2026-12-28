-- The security overview's vulnerabilities (00356): reads as the request,
-- the sweep's as no one.

-- name: Vulnerabilities :many
-- closed_at and the synced oldest are the epoch when unset.
SELECT v.id::uuid AS id, v.org_login::text AS org_login, v.repo_name::text AS repo_name, v.kind::text AS kind,
  v.severity::text AS severity, v.rank::int AS rank, v.state::text AS state, coalesce(v.reachable, false)::boolean AS reachable,
  coalesce(v.level, '')::text AS level, v.title::text AS title, v.summary::text AS summary, v.location::text AS location,
  v.tool::text AS tool, v.fixed_in::text AS fixed_in, v.aliases::text[] AS aliases, v.url::text AS url, v.ref::text AS ref,
  v.commit_id::text AS commit_id, v.first_seen_at::timestamptz AS first_seen_at, v.last_seen_at::timestamptz AS last_seen_at,
  coalesce(v.closed_at, 'epoch')::timestamptz AS closed_at
FROM hagane_vulns(sqlc.narg(org_id)::uuid, sqlc.narg(enterprise_id)::uuid, sqlc.arg(kind)::text, sqlc.arg(severity)::text,
  sqlc.arg(state)::text, sqlc.arg(repo)::text, sqlc.narg(reachable)::boolean, sqlc.narg(opened_after)::timestamptz,
  sqlc.narg(opened_before)::timestamptz, sqlc.narg(after_rank)::int, sqlc.narg(after_at)::timestamptz, sqlc.narg(after_id)::uuid,
  sqlc.arg(lim)::int) AS v;

-- name: VulnerabilityCounts :many
SELECT coalesce(c.kind, '')::text AS kind, coalesce(c.severity, '')::text AS severity, coalesce(c.reachable, false)::boolean AS reachable,
  c.n::bigint AS n, c.repos::bigint AS repos
FROM hagane_vuln_counts(sqlc.narg(org_id)::uuid, sqlc.narg(enterprise_id)::uuid, sqlc.arg(kind)::text, sqlc.arg(severity)::text,
  sqlc.arg(state)::text, sqlc.arg(repo)::text, sqlc.narg(reachable)::boolean, sqlc.narg(opened_after)::timestamptz,
  sqlc.narg(opened_before)::timestamptz) AS c;

-- name: VulnerabilityTopRepos :many
SELECT t.org_login::text AS org_login, t.repo_name::text AS repo_name, t.n::bigint AS n, t.critical::bigint AS critical,
  t.high::bigint AS high, t.medium::bigint AS medium, t.low::bigint AS low, t.unknown::bigint AS unknown
FROM hagane_vuln_top_repos(sqlc.narg(org_id)::uuid, sqlc.narg(enterprise_id)::uuid, sqlc.arg(kind)::text, sqlc.arg(severity)::text,
  sqlc.arg(state)::text, sqlc.arg(repo)::text, sqlc.narg(reachable)::boolean, sqlc.narg(opened_after)::timestamptz,
  sqlc.narg(opened_before)::timestamptz, sqlc.arg(lim)::int) AS t;

-- name: VulnerabilityTrend :many
SELECT t.day::date AS day, t.open::bigint AS open
FROM hagane_vuln_trend(sqlc.narg(org_id)::uuid, sqlc.narg(enterprise_id)::uuid, sqlc.arg(kind)::text, sqlc.arg(severity)::text,
  sqlc.arg(repo)::text, sqlc.narg(reachable)::boolean, sqlc.arg(from_day)::date, sqlc.arg(to_day)::date) AS t;

-- name: VulnerabilitySynced :one
SELECT coalesce(s.oldest, 'epoch')::timestamptz AS oldest, s.unread::bigint AS unread
FROM hagane_vuln_synced(sqlc.narg(org_id)::uuid, sqlc.narg(enterprise_id)::uuid) AS s;

-- name: VulnerabilityClaim :many
SELECT c.repo_id::uuid AS repo_id, c.org_id::uuid AS org_id, c.gitdb_id::bigint AS gitdb_id, c.default_branch::text AS default_branch
FROM hagane_vuln_claim(sqlc.arg(now)::timestamptz, sqlc.arg(until)::timestamptz, sqlc.arg(lease)::uuid, sqlc.arg(lim)::int) AS c;

-- name: VulnerabilityPut :one
SELECT coalesce(hagane_vuln_put(sqlc.arg(repo_id)::uuid, sqlc.arg(kind)::text, sqlc.arg(lease)::uuid, sqlc.arg(now)::timestamptz,
  sqlc.arg(alerts)::jsonb, sqlc.arg(complete)::boolean), false)::boolean AS kept;

-- name: VulnerabilityDone :one
SELECT coalesce(hagane_vuln_done(sqlc.arg(repo_id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(now)::timestamptz, sqlc.arg(next)::timestamptz,
  sqlc.arg(err)::text), false)::boolean AS kept;

-- name: VulnerabilityDirty :exec
SELECT hagane_vuln_dirty(sqlc.arg(repo_id)::uuid);
