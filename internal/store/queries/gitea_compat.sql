-- name: IssueCommentByNum :one
-- A comment by its number in Gitea's formats, as the request may see it (RLS).
SELECT c.id, i.number FROM issue_comments c JOIN issues i ON i.id = c.issue_id AND i.deleted_at IS NULL
WHERE hagane_num_id(c.id) = sqlc.arg(num)::bigint AND i.repo_id = sqlc.arg(repo)::uuid AND c.deleted_at IS NULL;

-- name: ReleaseByNum :one
SELECT r.id FROM releases r
WHERE hagane_num_id(r.id) = sqlc.arg(num)::bigint AND r.repo_id = sqlc.arg(repo)::uuid;
