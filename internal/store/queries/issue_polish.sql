-- name: PinnedIssues :many
-- A repo's pinned issues the caller sees, in order.
SELECT i.* FROM issue_pins p JOIN issues i ON i.id = p.issue_id AND i.deleted_at IS NULL
WHERE p.repo_id = sqlc.arg(repo_id) ORDER BY p.position;

-- name: PinnedIssueIDs :many
-- Every pinned issue of a repo the caller may pin in, in order, seen or not.
SELECT issue_id FROM issue_pins WHERE repo_id = sqlc.arg(repo_id) ORDER BY position;

-- name: ClearIssuePins :exec
DELETE FROM issue_pins WHERE repo_id = sqlc.arg(repo_id);

-- name: InsertIssuePin :exec
INSERT INTO issue_pins (issue_id, repo_id, position, pinned_by, at)
VALUES (sqlc.arg(issue_id), sqlc.arg(repo_id), sqlc.arg(position), hagane_current_principal(), sqlc.arg(at));

-- name: IssuePinsSince :many
-- When and by whom each pin was made, to keep them across a reorder.
SELECT issue_id, pinned_by, at FROM issue_pins WHERE repo_id = sqlc.arg(repo_id);

-- name: SavedReplies :many
SELECT * FROM saved_replies WHERE principal_id = hagane_current_principal() ORDER BY lower(title), id;

-- name: CreateSavedReply :one
INSERT INTO saved_replies (principal_id, title, body, created_at, updated_at)
VALUES (hagane_current_principal(), sqlc.arg(title), sqlc.arg(body), sqlc.arg(at), sqlc.arg(at))
RETURNING *;

-- name: UpdateSavedReply :one
UPDATE saved_replies SET title = sqlc.arg(title), body = sqlc.arg(body), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND principal_id = hagane_current_principal()
RETURNING *;

-- name: DeleteSavedReply :execrows
DELETE FROM saved_replies WHERE id = sqlc.arg(id) AND principal_id = hagane_current_principal();

-- name: IssueEdits :many
-- The versions of an issue's body (comment null) or a comment's, newest first.
SELECT * FROM issue_edits
WHERE issue_id = sqlc.arg(issue_id) AND comment_id IS NOT DISTINCT FROM sqlc.narg(comment_id)::uuid
ORDER BY at DESC, id DESC;

-- name: IssueEdit :one
SELECT * FROM issue_edits WHERE id = sqlc.arg(id) AND issue_id = sqlc.arg(issue_id);

-- name: CommentAny :one
-- A comment of an issue, deleted or not.
SELECT * FROM issue_comments WHERE id = sqlc.arg(id) AND issue_id = sqlc.arg(issue_id);

-- name: DeleteIssueEdit :one
SELECT hagane_issue_edit_delete(sqlc.arg(id)::uuid)::boolean;

-- name: OrgLabels :many
SELECT * FROM org_labels WHERE org_id = sqlc.arg(org_id) ORDER BY lower(name) OFFSET sqlc.arg(off) LIMIT sqlc.arg(lim);

-- name: OrgLabel :one
SELECT * FROM org_labels WHERE id = sqlc.arg(id) AND org_id = sqlc.arg(org_id);

-- name: CreateOrgLabel :one
INSERT INTO org_labels (org_id, name, color, description, exclusive, created_at, updated_at)
VALUES (sqlc.arg(org_id), sqlc.arg(name), sqlc.arg(color), sqlc.arg(description), sqlc.arg(exclusive), sqlc.arg(at), sqlc.arg(at))
RETURNING *;

-- name: UpdateOrgLabel :one
UPDATE org_labels SET name = sqlc.arg(name), color = sqlc.arg(color), description = sqlc.arg(description),
  exclusive = sqlc.arg(exclusive), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND org_id = sqlc.arg(org_id)
RETURNING *;

-- name: DeleteOrgLabel :execrows
DELETE FROM org_labels WHERE id = sqlc.arg(id) AND org_id = sqlc.arg(org_id);

-- name: TransferIssue :one
SELECT hagane_issue_transfer(sqlc.arg(issue_id)::uuid, sqlc.arg(target)::uuid)::bigint;

-- name: IssueForward :one
-- Where an issue that was here lives now, if the caller sees it.
SELECT o.login AS owner, r.name AS repo, i.number FROM issue_forwards f
JOIN issues i ON i.id = f.issue_id AND i.deleted_at IS NULL
JOIN repos r ON r.id = i.repo_id AND r.deleted_at IS NULL
JOIN orgs o ON o.id = r.org_id
WHERE f.repo_id = sqlc.arg(repo_id) AND f.number = sqlc.arg(number);
