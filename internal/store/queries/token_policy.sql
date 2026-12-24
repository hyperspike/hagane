-- name: TokenPolicy :one
-- An org's token policy (org_login set) or its enterprise's (''), when the
-- caller may read it; for an org, its enterprise's beside it. A lifetime of
-- 0 is none.
SELECT a.found::boolean AS found, coalesce(a.max_lifetime_days, 0)::integer AS max_lifetime_days,
  (a.allowed_scopes IS NOT NULL)::boolean AS restrict_scopes, coalesce(a.allowed_scopes, '{}')::text[] AS allowed_scopes,
  a.workloads::boolean AS workloads, coalesce(a.ent_max_lifetime_days, 0)::integer AS ent_max_lifetime_days,
  (a.ent_allowed_scopes IS NOT NULL)::boolean AS ent_restrict_scopes, coalesce(a.ent_allowed_scopes, '{}')::text[] AS ent_allowed_scopes,
  a.ent_workloads::boolean AS ent_workloads, a.require_approval::boolean AS require_approval,
  a.ent_require_approval::boolean AS ent_require_approval
FROM hagane_token_policy(sqlc.arg(org_login)::text) a;

-- name: SetTokenPolicy :one
-- Replaces it: '' when done, else forbidden. NULLs are no limit.
SELECT hagane_set_token_policy(sqlc.arg(org_login)::text, sqlc.narg(max_lifetime_days)::integer,
  sqlc.narg(allowed_scopes)::text[], sqlc.arg(workloads)::boolean, sqlc.arg(require_approval)::boolean)::text AS result;

-- name: TokenPolicyFor :many
-- The policies a new token is made under: org oid's (NULL for none) and
-- its enterprise's, or enterprise eid's.
SELECT p.layer::text AS layer, coalesce(p.max_lifetime_days, 0)::integer AS max_lifetime_days,
  (p.allowed_scopes IS NOT NULL)::boolean AS restrict_scopes, coalesce(p.allowed_scopes, '{}')::text[] AS allowed_scopes,
  p.workloads::boolean AS workloads
FROM hagane_token_policy_for(sqlc.narg(org_id)::uuid, sqlc.arg(enterprise_id)::uuid) p;

-- name: EnterpriseTokenRefused :one
-- Why the request's token may not act in its enterprise, or ''.
SELECT hagane_token_policy_unmet_enterprise(hagane_current_credential(), hagane_current_enterprise())::text AS why;

-- name: TokenPolicyRefusingOrgs :one
-- The orgs of the caller's enterprise whose policy refuses its credential.
SELECT hagane_token_policy_refusing_orgs()::text[] AS orgs;
