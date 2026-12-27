-- name: RepoAutolinks :many
SELECT * FROM autolinks WHERE repo_id = sqlc.arg(repo_id) ORDER BY lower(key_prefix);

-- name: OrgAutolinks :many
SELECT * FROM autolinks WHERE org_id = sqlc.arg(org_id) ORDER BY lower(key_prefix);

-- name: AppliedAutolinks :many
-- A repo's and its org's: the repo's first where both have a prefix.
SELECT DISTINCT ON (lower(a.key_prefix)) a.key_prefix, a.url_template, a.alphanumeric
FROM autolinks a, repos r
WHERE r.id = sqlc.arg(repo_id) AND (a.repo_id = r.id OR a.org_id = r.org_id)
ORDER BY lower(a.key_prefix), a.repo_id IS NULL;

-- name: CreateAutolink :one
INSERT INTO autolinks (org_id, repo_id, key_prefix, url_template, alphanumeric, created_by, created_at)
VALUES (sqlc.narg(org_id), sqlc.narg(repo_id), sqlc.arg(key_prefix), sqlc.arg(url_template), sqlc.arg(alphanumeric),
  hagane_current_principal(), sqlc.arg(at))
RETURNING *;

-- name: DeleteAutolink :execrows
DELETE FROM autolinks WHERE id = sqlc.arg(id)
  AND (repo_id = sqlc.narg(repo_id) OR org_id = sqlc.narg(org_id));
