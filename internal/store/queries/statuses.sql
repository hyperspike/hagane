-- name: CreateCommitStatus :one
INSERT INTO commit_statuses (repo_id, sha, context, state, description, target_url, creator_id, on_behalf_of, created_at)
VALUES (sqlc.arg(repo_id), sqlc.arg(sha), sqlc.arg(context), sqlc.arg(state), sqlc.arg(description), sqlc.arg(target_url),
  sqlc.narg(creator_id), sqlc.narg(on_behalf_of), sqlc.arg(at))
RETURNING *;

-- name: LatestCommitStatuses :many
-- A commit's status in each context: the latest, by context.
SELECT DISTINCT ON (context) * FROM commit_statuses
WHERE repo_id = sqlc.arg(repo_id) AND sha = sqlc.arg(sha)
ORDER BY context, seq DESC;

-- name: LatestCommitStatusesBySource :many
-- A commit's latest status in each context from each source (actions,
-- api): what required status checks read, since some count only Actions'.
SELECT DISTINCT ON (context, source) context, source, state, seq FROM commit_statuses
WHERE repo_id = sqlc.arg(repo_id) AND sha = sqlc.arg(sha)
ORDER BY context, source, seq DESC;

-- name: CountCommitStatuses :one
-- How many statuses a commit has had, in all contexts: a cap on them.
SELECT count(*) FROM commit_statuses WHERE repo_id = sqlc.arg(repo_id) AND sha = sqlc.arg(sha);
