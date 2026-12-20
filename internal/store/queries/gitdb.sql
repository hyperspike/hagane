-- name: GitdbCheck :one
-- What an AuthzProvider decision needs, by gitdb's ids.
SELECT c.known::boolean AS known, coalesce(c.kind, '')::text AS kind,
       coalesce(c.default_branch, '')::text AS default_branch,
       (c.perms IS NOT NULL)::boolean AS repo_found, coalesce(c.perms, '{}')::text[] AS perms
FROM hagane_gitdb_check(sqlc.arg(principal)::bigint, sqlc.arg(repo)::bigint) AS c;

-- name: UnsyncedPrincipals :many
-- Users and bots gitdb doesn't know yet (agents act through Hagane).
SELECT id, login FROM principals
WHERE gitdb_id IS NULL AND kind IN ('user', 'bot') AND deleted_at IS NULL
ORDER BY login COLLATE "C" LIMIT sqlc.arg(lim)::int;

-- name: SetPrincipalGitdbID :exec
UPDATE principals SET gitdb_id = sqlc.arg(gitdb_id)::bigint WHERE id = sqlc.arg(id) AND gitdb_id IS NULL;
