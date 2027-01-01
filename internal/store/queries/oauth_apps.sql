-- OAuth apps (00002): the owners' side through RLS, the rest through the
-- hagane_oauth_* functions.

-- name: CreateOAuthApp :one
INSERT INTO oauth_apps (enterprise_id, org_id, name, redirect_uris, confidential, trusted, secret_hash, secret_created_at,
  created_by, created_at, updated_at)
VALUES (coalesce((SELECT o.enterprise_id FROM orgs o WHERE o.id = sqlc.narg(org_id)::uuid), sqlc.arg(enterprise_id)::uuid),
  sqlc.narg(org_id)::uuid, sqlc.arg(name)::text, sqlc.arg(redirect_uris)::text[], sqlc.arg(confidential)::boolean,
  sqlc.arg(trusted)::boolean, sqlc.narg(secret_hash)::bytea, sqlc.narg(secret_created_at)::timestamptz,
  hagane_current_principal(), sqlc.arg(at)::timestamptz, sqlc.arg(at)::timestamptz)
RETURNING id, org_id, name, redirect_uris, confidential, trusted, secret_created_at, created_at, updated_at;

-- name: ListOAuthApps :many
-- The enterprise's own apps (org_id NULL), or an org's, oldest first.
SELECT a.id, a.org_id, coalesce(o.login, '')::text AS org_login, a.name, a.redirect_uris, a.confidential, a.trusted,
  a.secret_created_at, a.created_at, a.updated_at
FROM oauth_apps a LEFT JOIN orgs o ON o.id = a.org_id
WHERE a.deleted_at IS NULL AND a.enterprise_id = hagane_current_enterprise()
  AND a.org_id IS NOT DISTINCT FROM sqlc.narg(org_id)::uuid
  AND (sqlc.narg(after_at)::timestamptz IS NULL OR (a.created_at, a.id) > (sqlc.narg(after_at)::timestamptz, sqlc.arg(after_id)::uuid))
  AND (sqlc.narg(id)::uuid IS NULL OR a.id = sqlc.narg(id)::uuid)
ORDER BY a.created_at, a.id
LIMIT sqlc.arg(lim)::int;

-- name: UpdateOAuthApp :one
UPDATE oauth_apps SET
  name = coalesce(sqlc.narg(name)::text, name),
  redirect_uris = coalesce(sqlc.narg(redirect_uris)::text[], redirect_uris),
  trusted = coalesce(sqlc.narg(trusted)::boolean, trusted),
  updated_at = sqlc.arg(at)::timestamptz
WHERE id = sqlc.arg(id)::uuid AND deleted_at IS NULL AND org_id IS NOT DISTINCT FROM sqlc.narg(org_id)::uuid
RETURNING id, org_id, name, redirect_uris, confidential, trusted, secret_created_at, created_at, updated_at;

-- name: SetOAuthAppSecret :one
UPDATE oauth_apps SET secret_hash = sqlc.arg(secret_hash)::bytea, secret_created_at = sqlc.arg(at)::timestamptz,
  updated_at = sqlc.arg(at)::timestamptz
WHERE id = sqlc.arg(id)::uuid AND deleted_at IS NULL AND confidential
  AND org_id IS NOT DISTINCT FROM sqlc.narg(org_id)::uuid
RETURNING id, secret_created_at;

-- name: DeleteOAuthApp :one
SELECT hagane_oauth_app_delete(sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz)::boolean AS ok;

-- name: OAuthClient :many
SELECT id::uuid AS id, enterprise_id::uuid AS enterprise_id, coalesce(org_id, '00000000-0000-0000-0000-000000000000')::uuid AS org_id, owner_login::text AS owner_login,
  name::text AS name, redirect_uris::text[] AS redirect_uris, confidential::boolean AS confidential, trusted::boolean AS trusted,
  secret_ok::boolean AS secret_ok
FROM hagane_oauth_client(sqlc.arg(client_id)::uuid, sqlc.narg(secret_hash)::bytea);

-- name: OAuthGranted :one
SELECT hagane_oauth_granted(sqlc.arg(app_id)::uuid, sqlc.arg(scopes)::text[])::boolean AS ok;

-- name: OAuthGrant :one
SELECT hagane_oauth_grant(sqlc.arg(app_id)::uuid, sqlc.arg(scopes)::text[], sqlc.arg(at)::timestamptz)::boolean AS ok;

-- name: OAuthCode :one
SELECT hagane_oauth_code(sqlc.arg(code_hash)::bytea, sqlc.arg(app_id)::uuid, sqlc.arg(redirect_uri)::text,
  sqlc.arg(scopes)::text[], sqlc.arg(permissions)::text[], sqlc.arg(nonce)::text, sqlc.arg(code_challenge)::text,
  sqlc.arg(at)::timestamptz, sqlc.arg(expires_at)::timestamptz)::boolean AS ok;

-- name: OAuthRequestStart :one
SELECT coalesce(hagane_oauth_request_start(sqlc.arg(app_id)::uuid, sqlc.arg(redirect_uri)::text, sqlc.arg(scopes)::text[],
  sqlc.arg(permissions)::text[], sqlc.arg(state)::text, sqlc.arg(nonce)::text, sqlc.arg(code_challenge)::text,
  sqlc.arg(at)::timestamptz, sqlc.arg(expires_at)::timestamptz), '00000000-0000-0000-0000-000000000000')::uuid AS id;

-- name: OAuthRequest :many
SELECT id::uuid AS id, app_id::uuid AS app_id, name::text AS name, owner_kind::text AS owner_kind, owner_login::text AS owner_login,
  redirect_uri::text AS redirect_uri, scopes::text[] AS scopes, permissions::text[] AS permissions, state::text AS state,
  nonce::text AS nonce, code_challenge::text AS code_challenge, expires_at::timestamptz AS expires_at
FROM hagane_oauth_request(sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz);

-- name: OAuthRequestEnd :one
SELECT hagane_oauth_request_end(sqlc.arg(id)::uuid)::boolean AS ok;

-- name: OAuthExchange :one
SELECT problem::text AS problem, coalesce(token_id, '00000000-0000-0000-0000-000000000000')::uuid AS token_id,
  coalesce(principal_id, '00000000-0000-0000-0000-000000000000')::uuid AS principal_id,
  coalesce(credential_id, '00000000-0000-0000-0000-000000000000')::uuid AS credential_id,
  coalesce(scopes, '{}')::text[] AS scopes, coalesce(nonce, '')::text AS nonce,
  coalesce(auth_time, 'epoch')::timestamptz AS auth_time, coalesce(login, '')::text AS login, coalesce(name, '')::text AS name,
  coalesce(email, '')::text AS email, coalesce(groups, '{}')::text[] AS groups
FROM hagane_oauth_exchange(sqlc.arg(code_hash)::bytea, sqlc.arg(app_id)::uuid, sqlc.arg(redirect_uri)::text,
  sqlc.arg(code_challenge)::text, sqlc.arg(access_hash)::bytea, sqlc.arg(refresh_hash)::bytea,
  sqlc.arg(access_expires)::timestamptz, sqlc.arg(refresh_life)::interval, sqlc.arg(max_life)::interval, sqlc.arg(at)::timestamptz);

-- name: OAuthRefresh :one
SELECT problem::text AS problem, coalesce(token_id, '00000000-0000-0000-0000-000000000000')::uuid AS token_id,
  coalesce(principal_id, '00000000-0000-0000-0000-000000000000')::uuid AS principal_id,
  coalesce(credential_id, '00000000-0000-0000-0000-000000000000')::uuid AS credential_id,
  coalesce(scopes, '{}')::text[] AS scopes, coalesce(auth_time, 'epoch')::timestamptz AS auth_time,
  coalesce(login, '')::text AS login, coalesce(name, '')::text AS name,
  coalesce(email, '')::text AS email, coalesce(groups, '{}')::text[] AS groups
FROM hagane_oauth_refresh(sqlc.arg(refresh_token_hash)::bytea, sqlc.arg(app_id)::uuid, sqlc.arg(access_hash)::bytea,
  sqlc.arg(refresh_hash)::bytea, sqlc.arg(access_expires)::timestamptz, sqlc.arg(refresh_life)::interval,
  sqlc.arg(max_life)::interval, sqlc.arg(at)::timestamptz);

-- name: OAuthUserinfo :many
SELECT principal_id::uuid AS principal_id, scopes::text[] AS scopes, login::text AS login, name::text AS name,
  email::text AS email, groups::text[] AS groups
FROM hagane_oauth_userinfo();

-- name: MyOAuthGrants :many
SELECT client_id::uuid AS client_id, name::text AS name, owner_kind::text AS owner_kind, owner_login::text AS owner_login,
  scopes::text[] AS scopes, granted_at::timestamptz AS granted_at, coalesce(last_used_at, 'epoch')::timestamptz AS last_used_at
FROM hagane_oauth_my_grants();

-- name: RevokeOAuthGrant :one
SELECT hagane_oauth_revoke_grant(sqlc.arg(app_id)::uuid, sqlc.arg(at)::timestamptz)::boolean AS ok;

-- name: OAuthSSOUnmet :one
-- What keeps the signed-in person from using the org's app: its SSO or IP
-- allowlist ('' when nothing does), as hagane_sso_unmet says.
SELECT hagane_sso_unmet(hagane_current_principal(), hagane_current_credential(), sqlc.arg(org_id)::uuid)::text AS unmet;
