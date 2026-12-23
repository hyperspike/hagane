-- name: StackPulls :many
-- The repo's open pull requests, for stacks: one is stacked on another
-- when its base is the other's (same-repo) head.
SELECT i.id, i.number, i.title, i.author_id, i.import_author_id, i.created_at, p.draft, p.head_ref, p.base_ref, p.cross_repo
FROM pulls p JOIN issues i ON i.id = p.issue_id
WHERE p.repo_id = sqlc.arg(repo_id) AND p.merged_at IS NULL AND i.state = 'open' AND i.deleted_at IS NULL
ORDER BY i.number
LIMIT 2000;

-- name: MergedPullByHead :one
-- The pull request from head (a branch of this repo) that merged last.
SELECT i.id, i.number, p.base_ref, p.head_sha, p.merge_method, p.merged_at::timestamptz AS merged_at
FROM pulls p JOIN issues i ON i.id = p.issue_id
WHERE p.repo_id = sqlc.arg(repo_id) AND p.head_ref = sqlc.arg(head_ref) AND p.merged_at IS NOT NULL
  AND NOT p.cross_repo AND i.deleted_at IS NULL
ORDER BY p.merged_at DESC
LIMIT 1;

-- name: RestackDue :many
SELECT issue_id::uuid AS issue_id, repo_id::uuid AS repo_id, owner::text AS owner, repo::text AS repo, number::bigint AS number,
  uppers::bigint[] AS uppers, coalesce(merged_by, '00000000-0000-0000-0000-000000000000')::uuid AS merged_by, login::text AS login,
  kind::text AS kind, coalesce(enterprise_id, '00000000-0000-0000-0000-000000000000')::uuid AS enterprise_id,
  coalesce(on_behalf_of, '00000000-0000-0000-0000-000000000000')::uuid AS on_behalf_of, on_behalf_login::text AS on_behalf_login,
  gitdb_user::text AS gitdb_user, merger_live::boolean AS merger_live, attempts::int AS attempts
FROM hagane_restack_due(sqlc.arg(at)::timestamptz, sqlc.arg(lim)::int);

-- name: RestackDone :exec
SELECT hagane_restack_done(sqlc.arg(issue_id)::uuid);

-- name: RestackRetry :exec
SELECT hagane_restack_retry(sqlc.arg(issue_id)::uuid, sqlc.arg(err)::text, sqlc.arg(next_at)::timestamptz);
