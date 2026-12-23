-- OIDC sign-in, before there is a principal: each is a SECURITY DEFINER
-- function that touches only the sign-in's own rows.

-- name: IdentityProvider :one
SELECT id::uuid AS id, enterprise_id::uuid AS enterprise_id, issuer::text AS issuer,
  client_id::text AS client_id, client_secret::text AS client_secret, scopes::text[] AS scopes,
  subject_claim::text AS subject_claim, kind::text AS kind, tenant_id::text AS tenant_id, required_acr::text[] AS required_acr
FROM hagane_identity_provider(sqlc.arg(slug)::text);

-- name: LoginBegin :exec
SELECT hagane_login_begin(sqlc.arg(state_hash)::bytea, sqlc.arg(provider_id)::uuid, sqlc.arg(nonce)::text,
  sqlc.arg(verifier)::text, sqlc.arg(return_to)::text, sqlc.arg(expires_at)::timestamptz);

-- name: LoginTake :one
SELECT provider_id::uuid AS provider_id, nonce::text AS nonce, verifier::text AS verifier,
  return_to::text AS return_to
FROM hagane_login_take(sqlc.arg(state_hash)::bytea, sqlc.arg(at)::timestamptz);

-- name: Login :one
SELECT outcome::text AS outcome,
  coalesce(principal_id, '00000000-0000-0000-0000-000000000000')::uuid AS principal_id,
  coalesce(credential_id, '00000000-0000-0000-0000-000000000000')::uuid AS credential_id,
  coalesce(principal_login, '')::text AS principal_login, enterprise_id::uuid AS enterprise_id
FROM hagane_login(sqlc.arg(provider_id)::uuid, sqlc.arg(subject)::text, sqlc.arg(login)::text,
  sqlc.arg(display_name)::text, sqlc.arg(secret_hash)::bytea, sqlc.arg(amr)::text[], sqlc.arg(acr)::text,
  sqlc.arg(at)::timestamptz);

-- name: Logout :one
SELECT coalesce(hagane_logout(sqlc.arg(secret_hash)::bytea, sqlc.arg(at)::timestamptz),
  '00000000-0000-0000-0000-000000000000')::uuid AS credential_id;

-- name: AuditAuth :exec
SELECT hagane_audit_auth(sqlc.narg(provider_id)::uuid, sqlc.narg(credential_id)::uuid, sqlc.arg(event)::text,
  sqlc.arg(attempted_login)::text, sqlc.arg(source_ip)::text, sqlc.arg(user_agent)::text,
  sqlc.arg(detail)::jsonb, sqlc.arg(at)::timestamptz);

-- name: SignInProviders :many
SELECT slug::text AS slug, display_name::text AS display_name FROM hagane_sign_in_providers();

-- name: SAMLMetadata :one
-- A SAML provider's metadata, for sign-in.
SELECT coalesce(hagane_saml_metadata(sqlc.arg(slug)::text), '')::text AS metadata;

-- name: SAMLConsume :one
-- Records an assertion as used: false if it already was.
SELECT hagane_saml_consume(sqlc.arg(provider_id)::uuid, sqlc.arg(id_hash)::bytea, sqlc.arg(expires_at)::timestamptz,
  sqlc.arg(at)::timestamptz)::boolean AS fresh;
