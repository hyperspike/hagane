-- Signing in from a device (00622, RFC 8628).

-- name: DeviceStart :one
SELECT hagane_device_start(sqlc.arg(device_code_hash)::bytea, sqlc.arg(user_code)::text, sqlc.arg(client_id)::text,
  sqlc.arg(device_name)::text, sqlc.narg(scopes)::text[], sqlc.arg(source_ip)::text, sqlc.arg(user_agent)::text,
  sqlc.arg(expires_at)::timestamptz, sqlc.arg(at)::timestamptz)::boolean AS ok;

-- name: DevicePending :many
SELECT id::uuid AS id, client_id::text AS client_id, device_name::text AS device_name, scopes::text[] AS scopes,
  source_ip::text AS source_ip, user_agent::text AS user_agent, created_at::timestamptz AS created_at,
  expires_at::timestamptz AS expires_at
FROM hagane_device_pending(sqlc.arg(user_code)::text, sqlc.arg(at)::timestamptz);

-- name: DeviceDecide :one
SELECT hagane_device_decide(sqlc.arg(id)::uuid, sqlc.arg(approve)::boolean, sqlc.narg(permissions)::text[],
  sqlc.arg(at)::timestamptz)::boolean AS ok;

-- name: DevicePoll :one
SELECT state::text AS state, coalesce(grant_id, '00000000-0000-0000-0000-000000000000')::uuid AS grant_id,
  coalesce(credential_id, '00000000-0000-0000-0000-000000000000')::uuid AS credential_id,
  coalesce(principal_id, '00000000-0000-0000-0000-000000000000')::uuid AS principal_id, permissions::text[] AS permissions
FROM hagane_device_poll(sqlc.arg(device_code_hash)::bytea, sqlc.arg(access_hash)::bytea, sqlc.arg(refresh_hash)::bytea,
  sqlc.arg(access_expires)::timestamptz, sqlc.arg(refresh_life)::interval, sqlc.arg(max_life)::interval,
  sqlc.arg(poll_interval)::interval, sqlc.arg(at)::timestamptz);

-- name: DeviceRefresh :one
SELECT problem::text AS problem, coalesce(grant_id, '00000000-0000-0000-0000-000000000000')::uuid AS grant_id,
  coalesce(credential_id, '00000000-0000-0000-0000-000000000000')::uuid AS credential_id,
  coalesce(principal_id, '00000000-0000-0000-0000-000000000000')::uuid AS principal_id, permissions::text[] AS permissions
FROM hagane_device_refresh(sqlc.arg(refresh_token_hash)::bytea, sqlc.arg(access_hash)::bytea, sqlc.arg(refresh_hash)::bytea,
  sqlc.arg(access_expires)::timestamptz, sqlc.arg(refresh_life)::interval, sqlc.arg(max_life)::interval,
  sqlc.arg(at)::timestamptz);

-- name: DeviceRevoke :one
SELECT hagane_device_revoke(sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz)::boolean AS ok;

-- name: UserDevices :many
-- The caller's devices that were approved, newest first (RLS shows only
-- the caller's). last_used_at is their tokens' latest use.
SELECT g.id, g.client_id, g.device_name, g.source_ip, g.user_agent, g.permissions, g.state,
  coalesce(g.decided_at, g.created_at)::timestamptz AS signed_in_at,
  coalesce(g.refreshed_at, 'epoch')::timestamptz AS refreshed_at,
  coalesce(g.refresh_expires_at, 'epoch')::timestamptz AS expires_at,
  coalesce(g.revoked_at, 'epoch')::timestamptz AS revoked_at, g.revoke_reason,
  coalesce((SELECT max(c.last_used_at) FROM credentials c WHERE c.device_grant_id = g.id), 'epoch')::timestamptz AS last_used_at
FROM device_grants g
WHERE g.principal_id = sqlc.arg(me)::uuid AND g.state IN ('issued', 'revoked')
ORDER BY coalesce(g.decided_at, g.created_at) DESC, g.id;
