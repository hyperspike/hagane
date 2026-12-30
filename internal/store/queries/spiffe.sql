-- SPIFFE trust domains (00021).

-- name: ListTrustDomains :many
SELECT id, name, bundle_endpoint, jwks, refreshed_at, refresh_error, created_at, unbindable_prefixes FROM spiffe_trust_domains
WHERE enterprise_id = sqlc.arg(enterprise_id) AND (sqlc.arg(name)::text = '' OR name = sqlc.arg(name)::text)
ORDER BY name;

-- name: CreateTrustDomain :one
INSERT INTO spiffe_trust_domains (enterprise_id, name, bundle_endpoint, jwks, refresh_hint, refreshed_at, created_by,
  created_at, updated_at, unbindable_prefixes)
VALUES (sqlc.arg(enterprise_id), sqlc.arg(name), sqlc.narg(bundle_endpoint), sqlc.arg(jwks),
  coalesce(make_interval(secs => sqlc.narg(refresh_hint_seconds)::int), interval '5 minutes'), sqlc.narg(refreshed_at), hagane_current_principal(),
  sqlc.arg(at), sqlc.arg(at), sqlc.arg(unbindable_prefixes)::text[])
RETURNING id;

-- name: UpdateTrustDomain :execrows
UPDATE spiffe_trust_domains SET
  bundle_endpoint = CASE WHEN sqlc.arg(set_endpoint)::boolean THEN sqlc.narg(bundle_endpoint)::text ELSE bundle_endpoint END,
  jwks = coalesce(sqlc.narg(jwks)::jsonb, jwks),
  refresh_hint = coalesce(make_interval(secs => sqlc.narg(refresh_hint_seconds)::int), refresh_hint),
  refreshed_at = coalesce(sqlc.narg(refreshed_at)::timestamptz, refreshed_at),
  refresh_error = CASE WHEN sqlc.narg(jwks)::jsonb IS NOT NULL THEN '' ELSE refresh_error END,
  unbindable_prefixes = coalesce(sqlc.narg(unbindable_prefixes)::text[], unbindable_prefixes),
  updated_at = sqlc.arg(at)
WHERE enterprise_id = sqlc.arg(enterprise_id) AND name = sqlc.arg(name);

-- name: DeleteTrustDomain :execrows
DELETE FROM spiffe_trust_domains WHERE enterprise_id = sqlc.arg(enterprise_id) AND name = sqlc.arg(name);

-- name: OrgTrustsDomain :one
SELECT hagane_org_trusts_domain(sqlc.arg(org_id)::uuid, sqlc.arg(trust_domain)::text)::boolean AS ok;

-- ---- authentication and refresh (no principal) ----

-- name: SpiffeBundles :many
SELECT id::uuid AS id, enterprise_id::uuid AS enterprise_id, jwks::jsonb AS jwks,
  coalesce(bundle_endpoint, '')::text AS bundle_endpoint
FROM hagane_spiffe_bundles(sqlc.arg(trust_domain)::text);

-- name: SpiffeBundlesFor :many
SELECT id::uuid AS id, enterprise_id::uuid AS enterprise_id, jwks::jsonb AS jwks,
  coalesce(bundle_endpoint, '')::text AS bundle_endpoint
FROM hagane_spiffe_bundles_for(sqlc.arg(spiffe_id)::text, sqlc.arg(trust_domain)::text);

-- name: RegisterSVIDIn :one
SELECT coalesce(hagane_register_svid_in(sqlc.arg(enterprise_id)::uuid, sqlc.arg(spiffe_id)::text, sqlc.arg(trust_domain)::text,
  sqlc.arg(kid)::text, sqlc.arg(secret_hash)::bytea, sqlc.arg(expires_at)::timestamptz, sqlc.arg(at)::timestamptz),
  '00000000-0000-0000-0000-000000000000')::uuid AS id;

-- name: SpiffeDue :many
SELECT id::uuid AS id, name::text AS name, bundle_endpoint::text AS bundle_endpoint, jwks::jsonb AS jwks
FROM hagane_spiffe_due(sqlc.arg(at)::timestamptz);

-- name: SpiffeStore :exec
SELECT hagane_spiffe_store(sqlc.arg(id)::uuid, sqlc.narg(jwks)::jsonb, make_interval(secs => sqlc.narg(hint_seconds)::int), sqlc.arg(err)::text,
  sqlc.arg(at)::timestamptz);

-- name: SpiffeGC :one
SELECT hagane_spiffe_gc(sqlc.arg(at)::timestamptz)::bigint AS removed;
