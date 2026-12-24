-- name: RateLimits :one
-- The caller's enterprise's rate limit settings, when they may read them.
SELECT a.found::boolean AS found, a.budgets::jsonb AS budgets, a.logins::text[] AS logins,
  a.kinds::text[] AS kinds, a.since::timestamptz[] AS since
FROM hagane_rate_limits() a;

-- name: SetRateLimits :one
-- Replaces them: '' when done, forbidden, or unknown:<login>.
SELECT hagane_set_rate_limits(sqlc.arg(budgets)::jsonb, sqlc.arg(exempt)::text[])::text AS result;

-- name: RateLimitSettings :many
-- Every enterprise's settings, for the limiter.
SELECT s.enterprise_id::uuid AS enterprise_id, s.budgets::jsonb AS budgets, s.exempt::uuid[] AS exempt
FROM hagane_rate_limit_settings() s;

-- name: AuditRateLimited :exec
-- A principal's first refusal in an hour, in its enterprise's audit log.
SELECT hagane_audit_rate_limited(sqlc.arg(principal)::uuid, sqlc.narg(credential)::uuid, sqlc.arg(class)::text,
  sqlc.arg(refused)::bigint, sqlc.arg(ip)::text, sqlc.arg(user_agent)::text, sqlc.arg(at)::timestamptz);
