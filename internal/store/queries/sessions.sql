-- A person's signed-in sessions (00124): each a SECURITY DEFINER function
-- that touches only the caller's own.

-- name: SessionOrigin :exec
SELECT hagane_session_origin(sqlc.arg(credential_id)::uuid, sqlc.arg(source_ip)::text, sqlc.arg(user_agent)::text);

-- name: Sessions :many
-- The one asking first, then the last used.
SELECT id::uuid AS id, created_at::timestamptz AS created_at, last_used_at::timestamptz AS last_used_at,
  coalesce(ends_at, 'epoch')::timestamptz AS ends_at, provider::text AS provider, source_ip::text AS source_ip,
  user_agent::text AS user_agent, current::boolean AS current
FROM hagane_sessions(sqlc.arg(at)::timestamptz)
ORDER BY current DESC, last_used_at DESC, id;

-- name: RevokeSession :one
SELECT hagane_revoke_session(sqlc.arg(session_id)::uuid, sqlc.arg(at)::timestamptz)::boolean AS ok;

-- name: RevokeOtherSessions :one
SELECT coalesce(hagane_revoke_other_sessions(sqlc.arg(at)::timestamptz), -1)::integer AS n;
