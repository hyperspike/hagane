-- name: StarRepo :exec
INSERT INTO repo_stars (principal_id, repo_id, at) VALUES (hagane_current_principal(), sqlc.arg(repo_id), sqlc.arg(at))
ON CONFLICT DO NOTHING;

-- name: UnstarRepo :exec
DELETE FROM repo_stars WHERE principal_id = hagane_current_principal() AND repo_id = sqlc.arg(repo_id);

-- name: RepoStar :one
-- Whether the caller has starred the repo, and how many have.
SELECT EXISTS (SELECT 1 FROM repo_stars WHERE principal_id = hagane_current_principal() AND repo_id = sqlc.arg(repo_id))::boolean AS starred,
  hagane_repo_star_count(sqlc.arg(repo_id)::uuid)::bigint AS count;

-- name: RepoStargazers :many
SELECT principal_id::uuid AS principal_id, at::timestamptz AS at
FROM hagane_repo_stargazers(sqlc.arg(repo_id)::uuid, sqlc.narg(after_at)::timestamptz, sqlc.narg(after_id)::uuid, sqlc.arg(lim)::int);

-- name: MyStarredRepos :many
-- The caller's starred repos that they can still see, newest star first.
SELECT r.*, o.login AS owner_login, o.gitdb_org, o.personal_principal_id AS owner_user, s.at AS starred_at
FROM repo_stars s JOIN repos r ON r.id = s.repo_id JOIN orgs o ON o.id = r.org_id
WHERE s.principal_id = hagane_current_principal() AND r.deleted_at IS NULL
  AND (sqlc.narg(after_at)::timestamptz IS NULL OR (s.at, s.repo_id) < (sqlc.narg(after_at)::timestamptz, sqlc.narg(after_id)::uuid))
  AND 'repo.metadata.read' = ANY(hagane_request_repo_perms(r.id))
ORDER BY s.at DESC, s.repo_id DESC
LIMIT sqlc.arg(lim);
