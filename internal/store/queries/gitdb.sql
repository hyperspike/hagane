-- name: GitdbCheck :one
-- What an AuthzProvider decision needs, by gitdb's ids.
SELECT c.known::boolean AS known, coalesce(c.kind, '')::text AS kind,
       coalesce(c.default_branch, '')::text AS default_branch,
       (c.perms IS NOT NULL)::boolean AS repo_found, coalesce(c.perms, '{}')::text[] AS perms
FROM hagane_gitdb_check(sqlc.arg(principal)::bigint, sqlc.arg(repo)::bigint) AS c;

-- name: GitdbImporting :one
-- Whether a repo, by gitdb's id, is being imported.
SELECT hagane_gitdb_importing(sqlc.arg(repo)::bigint)::boolean AS importing;

-- name: UnsyncedPrincipals :many
-- Users and bots gitdb doesn't know yet, or that aren't linked under this
-- issuer (agents act through Hagane). after pages by id.
SELECT id, login, coalesce(gitdb_id, 0)::bigint AS gitdb_id FROM principals
WHERE (gitdb_id IS NULL OR (sqlc.arg(issuer)::text <> '' AND gitdb_issuer IS DISTINCT FROM sqlc.arg(issuer)::text))
  AND kind IN ('user', 'bot') AND deleted_at IS NULL AND id > sqlc.arg(after)::uuid
ORDER BY id LIMIT sqlc.arg(lim)::int;

-- name: SetPrincipalGitdbID :exec
UPDATE principals SET gitdb_id = sqlc.arg(gitdb_id)::bigint WHERE id = sqlc.arg(id) AND gitdb_id IS NULL;

-- name: SetPrincipalGitdbIssuer :exec
UPDATE principals SET gitdb_issuer = sqlc.arg(issuer)::text WHERE id = sqlc.arg(id);

-- name: UserGitdb :one
-- A person's gitdb account as Hagane knows it (hagane_user_gitdb).
SELECT login::text AS login, gitdb_id::bigint AS gitdb_id, gitdb_issuer::text AS gitdb_issuer
FROM hagane_user_gitdb(sqlc.arg(id)::uuid);

-- name: UserSetGitdb :one
-- Records a person's gitdb user or link, and audits it, if it's new.
SELECT hagane_user_set_gitdb(sqlc.arg(id)::uuid, sqlc.arg(gitdb_id)::bigint, sqlc.arg(issuer)::text,
  sqlc.arg(via)::text, sqlc.arg(at)::timestamptz)::boolean AS changed;
