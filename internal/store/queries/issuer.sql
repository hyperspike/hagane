-- name: SigningKeys :many
SELECT kid, private_key, created_at FROM signing_keys WHERE retired_at IS NULL ORDER BY created_at DESC, kid LIMIT 16;

-- name: AddSigningKey :exec
INSERT INTO signing_keys (kid, private_key, created_at) VALUES (sqlc.arg(kid), sqlc.arg(private_key), sqlc.arg(created_at));

-- name: RetireSigningKeys :exec
-- Retires every live key but the newest keep.
UPDATE signing_keys SET retired_at = sqlc.arg(at)::timestamptz
WHERE retired_at IS NULL AND kid NOT IN (
  SELECT kid FROM signing_keys WHERE retired_at IS NULL ORDER BY created_at DESC, kid LIMIT sqlc.arg(keep)::int);

-- name: CurrentGitdbID :one
SELECT coalesce(hagane_current_gitdb_id(), 0)::bigint AS gitdb_id;

-- name: GitdbRepoIDs :many
-- The gitdb ids of the repos, among these, that the request can see (RLS).
SELECT id, gitdb_id::bigint AS gitdb_id FROM repos
WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND gitdb_id IS NOT NULL AND deleted_at IS NULL;
