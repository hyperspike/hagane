-- name: IPAllowlist :one
-- An org's IP allowlist (org_login set) or its enterprise's (''), when the
-- caller may read it.
SELECT a.found::boolean AS found, a.enabled::boolean AS enabled, a.cidrs::text[] AS cidrs,
  a.descriptions::text[] AS descriptions, a.created::timestamptz[] AS created
FROM hagane_ip_allowlist(sqlc.arg(org_login)::text) a;

-- name: SetIPAllowlist :one
-- Replaces it: '' when done, else forbidden, invalid or lockout.
SELECT hagane_set_ip_allowlist(sqlc.arg(org_login)::text, sqlc.arg(enabled)::boolean,
  sqlc.arg(cidrs)::cidr[], sqlc.arg(descriptions)::text[])::text AS result;

-- name: EnterpriseIPRefused :one
-- Whether the request's address is outside its enterprise's allowlist.
SELECT (NOT coalesce(hagane_ip_allows_enterprise(hagane_current_enterprise(), hagane_client_ip()), true))::boolean AS refused;

-- name: GitdbCheckFrom :one
-- hagane_gitdb_check from address ip (empty: unknown).
SELECT coalesce(known, false)::boolean AS known, coalesce(kind, '')::text AS kind,
  coalesce(default_branch, '')::text AS default_branch, (perms IS NOT NULL)::boolean AS repo_found,
  coalesce(perms, '{}')::text[] AS perms,
  coalesce(ip_refused, false)::boolean AS ip_refused, coalesce(frozen, false)::boolean AS frozen
FROM hagane_gitdb_check_from(sqlc.arg(principal)::bigint, sqlc.arg(repo)::bigint, nullif(sqlc.arg(ip)::text, '')::inet);

-- name: GitdbIPAllows :one
SELECT hagane_gitdb_ip_allows(sqlc.arg(repo)::bigint, nullif(sqlc.arg(ip)::text, '')::inet) AS allowed;

-- name: DisableIPAllowlist :one
-- For the CLI, as the schema owner.
SELECT hagane_disable_ip_allowlist(sqlc.arg(enterprise)::text, sqlc.arg(org_login)::text) AS done;

-- name: RequestIP :one
-- The address the request transaction carries.
SELECT coalesce(host(hagane_client_ip()), '')::text AS ip;
