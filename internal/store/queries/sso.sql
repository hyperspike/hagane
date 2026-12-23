-- Identity providers and single sign-on, for the enterprise's owners (00029).

-- name: EnterpriseIdps :many
SELECT id::uuid AS id, slug::text AS slug, kind::text AS kind, issuer::text AS issuer, tenant_id::text AS tenant_id,
  client_id::text AS client_id, subject_claim::text AS subject_claim, scopes::text[] AS scopes,
  display_name::text AS display_name, auto_provision::boolean AS auto_provision, session_ttl::integer AS session_ttl,
  idle_timeout::integer AS idle_timeout, required_acr::text[] AS required_acr,
  has_client_secret::boolean AS has_client_secret, disabled::boolean AS disabled
FROM hagane_idps(sqlc.arg(enterprise_id)::uuid)
WHERE sqlc.arg(slug)::text = '' OR slug = sqlc.arg(slug)::text;

-- name: CreateIdp :one
SELECT coalesce(hagane_create_idp(sqlc.arg(enterprise_id)::uuid, sqlc.arg(slug)::text, sqlc.arg(kind)::text,
  sqlc.arg(issuer)::text, sqlc.arg(tenant_id)::text, sqlc.arg(client_id)::text, sqlc.arg(subject_claim)::text,
  sqlc.arg(scopes)::text[], sqlc.arg(display_name)::text, sqlc.arg(auto_provision)::boolean,
  sqlc.arg(session_ttl)::integer, sqlc.arg(idle_timeout)::integer, sqlc.arg(required_acr)::text[]),
  '00000000-0000-0000-0000-000000000000')::uuid AS id;

-- name: UpdateIdp :one
SELECT hagane_update_idp(sqlc.arg(enterprise_id)::uuid, sqlc.arg(slug)::text, sqlc.arg(client_id)::text,
  sqlc.arg(scopes)::text[], sqlc.arg(display_name)::text, sqlc.arg(auto_provision)::boolean,
  sqlc.arg(session_ttl)::integer, sqlc.arg(idle_timeout)::integer, sqlc.arg(required_acr)::text[],
  sqlc.arg(disabled)::boolean, sqlc.arg(at)::timestamptz)::boolean AS ok;

-- name: OrgSso :one
SELECT coalesce(hagane_org_sso(sqlc.arg(enterprise_id)::uuid, sqlc.arg(org)::text), '-')::text AS slug;

-- name: SetOrgSso :one
SELECT hagane_set_org_sso(sqlc.arg(enterprise_id)::uuid, sqlc.arg(org)::text, sqlc.arg(idp)::text)::text AS problem;

-- name: SetIdpSecret :one
SELECT hagane_set_idp_secret(sqlc.arg(enterprise_id)::uuid, sqlc.arg(slug)::text, sqlc.arg(sealed)::text)::boolean AS ok;

-- name: SetIdpSAML :one
SELECT hagane_set_idp_saml(sqlc.arg(enterprise_id)::uuid, sqlc.arg(slug)::text, sqlc.arg(entity_id)::text,
  sqlc.arg(metadata)::text)::text AS problem;

-- name: EnterpriseIdpsSAML :many
SELECT slug::text AS slug, metadata::text AS metadata FROM hagane_idps_saml(sqlc.arg(enterprise_id)::uuid);
