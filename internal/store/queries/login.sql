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
  return_to::text AS return_to,
  coalesce(step_up_credential, '00000000-0000-0000-0000-000000000000')::uuid AS step_up_credential,
  expires_at::timestamptz AS expires_at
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
SELECT slug::text AS slug, display_name::text AS display_name, kind::text AS kind FROM hagane_sign_in_providers();

-- name: SAMLMetadata :one
-- A SAML provider's metadata, for sign-in.
SELECT coalesce(hagane_saml_metadata(sqlc.arg(slug)::text), '')::text AS metadata;

-- name: SAMLConsume :one
-- Records an assertion as used: false if it already was.
SELECT hagane_saml_consume(sqlc.arg(provider_id)::uuid, sqlc.arg(id_hash)::bytea, sqlc.arg(expires_at)::timestamptz,
  sqlc.arg(at)::timestamptz)::boolean AS fresh;

-- name: SAMLOptions :one
SELECT allow_idp_initiated::boolean AS allow_idp_initiated, require_encrypted::boolean AS require_encrypted
FROM hagane_saml_options(sqlc.arg(slug)::text);

-- name: SAMLSPKeys :many
SELECT id::uuid AS id, sealed_key::text AS sealed_key, certificate::bytea AS certificate,
  created_at::timestamptz AS created_at,
  (retired_at IS NOT NULL)::boolean AS retired, coalesce(retired_at, created_at)::timestamptz AS retired_at
FROM hagane_saml_sp_keys(sqlc.arg(provider_id)::uuid, sqlc.arg(at)::timestamptz);

-- name: SAMLSPKeyInit :one
SELECT id::uuid AS id, sealed_key::text AS sealed_key, certificate::bytea AS certificate
FROM hagane_saml_sp_key_init(sqlc.arg(provider_id)::uuid, sqlc.arg(id)::uuid, sqlc.arg(sealed_key)::text,
  sqlc.arg(certificate)::bytea, sqlc.arg(at)::timestamptz);

-- name: SessionSAMLSet :exec
SELECT hagane_session_saml_set(sqlc.arg(credential_id)::uuid, sqlc.arg(name_id)::text, sqlc.arg(session_index)::text);

-- name: SessionSAML :one
SELECT provider_id::uuid AS provider_id, slug::text AS slug, name_id::text AS name_id, session_index::text AS session_index
FROM hagane_session_saml(sqlc.arg(secret_hash)::bytea);

-- name: SAMLLogout :many
SELECT credential_id::uuid AS credential_id, login::text AS login
FROM hagane_saml_logout(sqlc.arg(provider_id)::uuid, sqlc.arg(name_id)::text, sqlc.arg(session_indexes)::text[],
  sqlc.arg(at)::timestamptz);

-- name: LoginLookup :one
-- Signing in during a maintenance window (00245): who the identity is,
-- written nowhere.
SELECT outcome::text AS outcome,
  coalesce(principal_id, '00000000-0000-0000-0000-000000000000')::uuid AS principal_id,
  coalesce(principal_login, '')::text AS principal_login, enterprise_id::uuid AS enterprise_id,
  session_ttl::interval AS session_ttl, coalesce(idle_timeout, '0')::interval AS idle_timeout
FROM hagane_login_lookup(sqlc.arg(provider_id)::uuid, sqlc.arg(subject)::text);

-- name: WindowPrincipal :one
SELECT login::text AS login, kind::text AS kind, enterprise_id::uuid AS enterprise_id,
  gitdb_user::text AS gitdb_user, frozen::text AS frozen, frozen_reason::text AS frozen_reason
FROM hagane_window_principal(sqlc.arg(principal_id)::uuid);

-- name: WindowSession :exec
SELECT hagane_window_session(sqlc.arg(id)::uuid, sqlc.arg(principal_id)::uuid, sqlc.arg(provider_id)::uuid,
  sqlc.arg(secret_hash)::bytea, sqlc.arg(created_at)::timestamptz, sqlc.arg(expires_at)::timestamptz,
  sqlc.narg(idle_timeout)::interval, sqlc.arg(last_used_at)::timestamptz, sqlc.arg(amr)::text[],
  sqlc.arg(acr)::text, sqlc.arg(source_ip)::text, sqlc.arg(user_agent)::text, sqlc.arg(saml_name_id)::text,
  sqlc.arg(saml_session_index)::text, sqlc.narg(revoked_at)::timestamptz);

-- name: WindowRevoke :exec
SELECT hagane_window_revoke(sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz);

-- name: SAMLProviderSlug :one
SELECT slug::text FROM hagane_saml_provider_slug(sqlc.arg(provider_id)::uuid) AS slug WHERE slug IS NOT NULL;

-- name: LoginBeginStepUp :one
-- Begins stepping up the browser's session of the provider (00364): its
-- id, or null when it has none.
SELECT coalesce(hagane_login_begin_step_up(sqlc.arg(state_hash)::bytea, sqlc.arg(provider_id)::uuid, sqlc.arg(nonce)::text,
  sqlc.arg(verifier)::text, sqlc.arg(return_to)::text, sqlc.arg(expires_at)::timestamptz,
  sqlc.arg(secret_hash)::bytea, sqlc.arg(at)::timestamptz), '00000000-0000-0000-0000-000000000000')::uuid AS credential_id;

-- name: StepUp :one
SELECT hagane_step_up(sqlc.arg(credential_id)::uuid, sqlc.arg(provider_id)::uuid, sqlc.arg(subject)::text,
  sqlc.arg(amr)::text[], sqlc.arg(acr)::text, sqlc.arg(auth_at)::timestamptz, sqlc.arg(at)::timestamptz)::text AS outcome;

-- name: SessionAuthenticated :exec
SELECT hagane_session_authenticated(sqlc.arg(credential_id)::uuid, sqlc.arg(auth_at)::timestamptz);

-- name: SSFReceiver :one
-- The receiver a push is for (00365), by its provider's slug.
SELECT provider_id::uuid AS provider_id, enterprise_id::uuid AS enterprise_id, provider_issuer::text AS provider_issuer,
  issuer::text AS issuer, jwks_uri::text AS jwks_uri, audience::text AS audience
FROM hagane_ssf_receiver(sqlc.arg(slug)::text);

-- name: SSFApply :one
SELECT outcome::text AS outcome, login::text AS login
FROM hagane_ssf_apply(sqlc.arg(provider_id)::uuid, sqlc.arg(jti_hash)::bytea, sqlc.arg(event)::text,
  sqlc.arg(subject_kind)::text, sqlc.arg(subject)::text, sqlc.arg(action)::text, sqlc.arg(detail)::jsonb,
  sqlc.arg(at)::timestamptz);

-- name: DBSCSession :one
-- The live session a cookie names, for DBSC's endpoints (00366).
SELECT credential_id::uuid AS credential_id, enabled::boolean AS enabled, bound::boolean AS bound,
       session_id::text AS session_id, public_key::jsonb AS public_key
FROM hagane_dbsc_session(sqlc.arg(secret_hash)::bytea, sqlc.arg(at)::timestamptz);

-- name: DBSCBind :one
SELECT hagane_dbsc_bind(sqlc.arg(credential_id)::uuid, sqlc.arg(session_id)::text, sqlc.arg(public_key)::jsonb,
  sqlc.arg(cookie_hash)::bytea, sqlc.arg(expires_at)::timestamptz)::boolean AS ok;

-- name: DBSCRefresh :exec
SELECT hagane_dbsc_refresh(sqlc.arg(credential_id)::uuid, sqlc.arg(cookie_hash)::bytea,
  sqlc.arg(expires_at)::timestamptz, sqlc.arg(at)::timestamptz);
