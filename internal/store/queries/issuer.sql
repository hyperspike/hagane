-- name: SigningKeys :many
-- The published keys: live, or retired at a time still to come (handed
-- over to Transit). A key without private_key only verifies.
SELECT kid, private_key, public_key, created_at FROM signing_keys
WHERE purpose = sqlc.arg(purpose)::text AND (retired_at IS NULL OR retired_at > sqlc.arg(at)::timestamptz)
ORDER BY created_at DESC, kid LIMIT 16;

-- name: HandOverSigningKey :exec
-- Drops a key's private half, keeping its public key published until
-- retire_at (or its own retirement, if sooner).
UPDATE signing_keys SET private_key = NULL, public_key = sqlc.arg(public_key),
  retired_at = least(coalesce(retired_at, sqlc.arg(retire_at)::timestamptz), sqlc.arg(retire_at)::timestamptz)
WHERE kid = sqlc.arg(kid) AND private_key IS NOT NULL;

-- name: AddSigningKey :exec
INSERT INTO signing_keys (kid, private_key, created_at, purpose)
VALUES (sqlc.arg(kid), sqlc.arg(private_key), sqlc.arg(created_at), sqlc.arg(purpose)::text);

-- name: RetireSigningKeys :exec
-- Retires every live key but the newest keep.
UPDATE signing_keys SET retired_at = sqlc.arg(at)::timestamptz
WHERE purpose = sqlc.arg(purpose)::text AND retired_at IS NULL AND kid NOT IN (
  SELECT kid FROM signing_keys WHERE purpose = sqlc.arg(purpose)::text AND retired_at IS NULL
  ORDER BY created_at DESC, kid LIMIT sqlc.arg(keep)::int);

-- name: CurrentGitdbID :one
SELECT coalesce(hagane_current_gitdb_id(), 0)::bigint AS gitdb_id;

-- name: GitdbRepoIDs :many
-- The gitdb ids of the repos, among these, that the request can see (RLS).
SELECT id, gitdb_id::bigint AS gitdb_id FROM repos
WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND gitdb_id IS NOT NULL AND deleted_at IS NULL;
