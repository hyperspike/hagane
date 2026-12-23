-- name: CreatePull :exec
INSERT INTO pulls (issue_id, repo_id, head_ref, base_ref, head_sha, base_sha, draft, head_repo_id, cross_repo)
VALUES (sqlc.arg(issue_id), sqlc.arg(repo_id), sqlc.arg(head_ref), sqlc.arg(base_ref), sqlc.arg(head_sha), sqlc.arg(base_sha), sqlc.arg(draft),
  sqlc.narg(head_repo_id), sqlc.narg(head_repo_id)::uuid IS NOT NULL);

-- name: GetPull :one
SELECT * FROM pulls WHERE issue_id = sqlc.arg(issue_id);

-- name: PullsByIssue :many
SELECT * FROM pulls WHERE issue_id = ANY(sqlc.arg(ids)::uuid[]);

-- name: OpenPullFor :one
-- The open pull request from head into base, if any. One imported from
-- another repo has no head repo here, and is no other's double.
SELECT i.number FROM pulls p JOIN issues i ON i.id = p.issue_id
WHERE p.repo_id = sqlc.arg(repo_id) AND p.head_ref = sqlc.arg(head_ref) AND p.base_ref = sqlc.arg(base_ref)
  AND CASE WHEN sqlc.arg(cross_repo)::boolean THEN p.head_repo_id = sqlc.narg(head_repo_id)::uuid ELSE NOT p.cross_repo END
  AND i.state = 'open' AND i.deleted_at IS NULL
LIMIT 1;

-- name: ListPulls :many
-- One page of the repo's pull requests, newest first, or the last updated; offset paging.
SELECT i.* FROM issues i JOIN pulls p ON p.issue_id = i.id
WHERE i.repo_id = sqlc.arg(repo_id) AND i.kind = 'pull' AND i.deleted_at IS NULL
  AND CASE sqlc.arg(state)::text
    WHEN 'open' THEN i.state = 'open'
    WHEN 'closed' THEN i.state = 'closed'
    WHEN 'merged' THEN p.merged_at IS NOT NULL
    ELSE true END
  AND (sqlc.arg(base)::text = '' OR p.base_ref = sqlc.arg(base)::text)
  AND (sqlc.arg(head)::text = '' OR p.head_ref = sqlc.arg(head)::text)
  AND (sqlc.narg(author_id)::uuid IS NULL OR i.author_id = sqlc.narg(author_id)::uuid)
  AND (sqlc.narg(draft)::boolean IS NULL OR p.draft = sqlc.narg(draft)::boolean)
ORDER BY CASE WHEN sqlc.arg(sort)::text = 'updated' THEN i.updated_at END DESC, i.number DESC
LIMIT sqlc.arg(lim) OFFSET sqlc.arg(off);

-- name: UpdatePull :exec
UPDATE pulls SET base_ref = coalesce(sqlc.narg(base_ref), base_ref), base_sha = coalesce(sqlc.narg(base_sha), base_sha),
  head_sha = coalesce(sqlc.narg(head_sha), head_sha), draft = coalesce(sqlc.narg(draft), draft)
WHERE issue_id = sqlc.arg(issue_id);

-- name: MarkPullMerged :exec
UPDATE pulls SET merged_at = sqlc.arg(at)::timestamptz, merged_by = sqlc.narg(merged_by), merge_commit_sha = sqlc.arg(sha)::text,
  merge_method = sqlc.arg(method)::text, head_sha = sqlc.arg(head_sha), base_sha = sqlc.arg(base_sha)
WHERE issue_id = sqlc.arg(issue_id) AND merged_at IS NULL;

-- name: RenamePullRefs :exec
SELECT hagane_rename_pull_refs(sqlc.arg(repo_id)::uuid, sqlc.arg(old_name)::text, sqlc.arg(new_name)::text);

-- name: CreatePullReview :one
INSERT INTO pull_reviews (issue_id, repo_id, author_id, on_behalf_of, state, body, commit_sha, submitted_at)
VALUES (sqlc.arg(issue_id), sqlc.arg(repo_id), sqlc.narg(author_id), sqlc.narg(on_behalf_of), sqlc.arg(state), sqlc.arg(body),
  sqlc.arg(commit_sha), sqlc.arg(at))
RETURNING *;

-- name: ListPullReviews :many
SELECT * FROM pull_reviews WHERE issue_id = sqlc.arg(issue_id) ORDER BY submitted_at, pos;

-- name: ReviewsByPull :many
SELECT * FROM pull_reviews WHERE issue_id = ANY(sqlc.arg(ids)::uuid[]) ORDER BY submitted_at, pos;

-- name: GetPullReview :one
SELECT * FROM pull_reviews WHERE id = sqlc.arg(id) AND issue_id = sqlc.arg(issue_id);

-- name: DismissPullReview :one
UPDATE pull_reviews SET dismissed_at = sqlc.arg(at)::timestamptz, dismissed_by = sqlc.narg(by), dismiss_message = sqlc.arg(message)
WHERE id = sqlc.arg(id) AND issue_id = sqlc.arg(issue_id) AND dismissed_at IS NULL
RETURNING *;

-- name: CreateReviewComment :one
INSERT INTO pull_review_comments (issue_id, repo_id, review_id, in_reply_to, author_id, on_behalf_of, path, line, start_line, side,
  commit_sha, body, created_at, updated_at, pending)
VALUES (sqlc.arg(issue_id), sqlc.arg(repo_id), sqlc.narg(review_id), sqlc.narg(in_reply_to), sqlc.narg(author_id),
  sqlc.narg(on_behalf_of), sqlc.arg(path), sqlc.arg(line), sqlc.narg(start_line), sqlc.arg(side), sqlc.arg(commit_sha), sqlc.arg(body),
  sqlc.arg(at), sqlc.arg(at), sqlc.arg(pending))
RETURNING *;

-- name: GetReviewComment :one
SELECT * FROM pull_review_comments WHERE id = sqlc.arg(id) AND issue_id = sqlc.arg(issue_id) AND deleted_at IS NULL;

-- name: ListReviewComments :many
SELECT * FROM pull_review_comments WHERE issue_id = sqlc.arg(issue_id) AND deleted_at IS NULL
ORDER BY pos LIMIT sqlc.arg(lim) OFFSET sqlc.arg(off);

-- name: UpdateReviewComment :one
UPDATE pull_review_comments SET body = sqlc.arg(body), edited_at = sqlc.arg(at)::timestamptz, updated_at = sqlc.arg(at)::timestamptz
WHERE id = sqlc.arg(id) AND deleted_at IS NULL
RETURNING *;

-- name: DeleteReviewComment :exec
UPDATE pull_review_comments SET deleted_at = sqlc.arg(at)::timestamptz, updated_at = sqlc.arg(at)::timestamptz
WHERE id = sqlc.arg(id) AND deleted_at IS NULL;

-- name: ResolveReviewThread :one
UPDATE pull_review_comments SET resolved_at = sqlc.narg(at)::timestamptz, resolved_by = sqlc.narg(by)::uuid, import_resolved_by = NULL
WHERE id = sqlc.arg(id) AND in_reply_to IS NULL AND deleted_at IS NULL
RETURNING *;

-- name: PullReviewer :one
-- '' when they can't be asked.
SELECT coalesce(hagane_pull_reviewer(sqlc.arg(repo_id)::uuid, sqlc.arg(login)::text)::text, '')::text AS id;

-- name: RequestReview :execrows
INSERT INTO pull_review_requests (issue_id, principal_id, requested_by, at)
VALUES (sqlc.arg(issue_id), sqlc.arg(principal_id), sqlc.narg(requested_by), sqlc.arg(at))
ON CONFLICT DO NOTHING;

-- name: RemoveReviewRequest :execrows
DELETE FROM pull_review_requests WHERE issue_id = sqlc.arg(issue_id) AND principal_id = sqlc.arg(principal_id);

-- name: ReviewRequests :many
SELECT * FROM pull_review_requests WHERE issue_id = ANY(sqlc.arg(ids)::uuid[]) ORDER BY at, principal_id;

-- name: PrincipalsWithRepoPerm :many
SELECT id::uuid AS id FROM hagane_principals_with_repo_perm(sqlc.arg(repo_id)::uuid, sqlc.arg(ids)::uuid[], sqlc.arg(perm)::text) AS id;

-- name: UnresolvedThreads :one
SELECT count(*)::int FROM pull_review_comments
WHERE issue_id = sqlc.arg(issue_id) AND in_reply_to IS NULL AND resolved_at IS NULL AND deleted_at IS NULL AND NOT pending;

-- name: MyPendingReview :one
SELECT * FROM pull_reviews WHERE issue_id = sqlc.arg(issue_id) AND author_id = sqlc.arg(author_id) AND state = 'pending';

-- name: SubmitPullReview :one
UPDATE pull_reviews SET state = sqlc.arg(state), body = sqlc.arg(body), commit_sha = sqlc.arg(commit_sha),
  submitted_at = sqlc.arg(at), pos = nextval('issue_timeline_pos')
WHERE id = sqlc.arg(id) AND state = 'pending'
RETURNING *;

-- name: PublishReviewComments :execrows
UPDATE pull_review_comments SET pending = false, created_at = sqlc.arg(at), updated_at = sqlc.arg(at)
WHERE review_id = sqlc.arg(review_id) AND pending;

-- name: ReviewCommentBodies :many
SELECT id, body FROM pull_review_comments WHERE review_id = sqlc.arg(review_id)::uuid AND NOT pending AND deleted_at IS NULL ORDER BY pos;

-- name: DeletePendingReview :execrows
DELETE FROM pull_reviews WHERE id = sqlc.arg(id) AND state = 'pending';

-- name: ApplySuggestion :exec
UPDATE pull_review_comments SET applied_sha = sqlc.arg(sha), applied_by = sqlc.narg(by), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id);

-- name: RepoTeam :one
-- '' when there is none.
SELECT coalesce(hagane_repo_team(sqlc.arg(repo_id)::uuid, sqlc.arg(slug)::text)::text, '')::text AS id;

-- name: RepoTeamMembers :many
SELECT id::uuid AS id FROM hagane_repo_team_members(sqlc.arg(repo_id)::uuid, sqlc.arg(team_id)::uuid) AS id;

-- name: TeamRefs :many
SELECT t.id::uuid AS id, t.slug::text AS slug, t.name::text AS name FROM hagane_team_refs(sqlc.arg(repo_id)::uuid, sqlc.arg(ids)::uuid[]) AS t;

-- name: RequestTeamReview :execrows
INSERT INTO pull_review_team_requests (issue_id, team_id, requested_by, at)
VALUES (sqlc.arg(issue_id), sqlc.arg(team_id), sqlc.narg(requested_by), sqlc.arg(at))
ON CONFLICT DO NOTHING;

-- name: RemoveTeamReviewRequest :execrows
DELETE FROM pull_review_team_requests WHERE issue_id = sqlc.arg(issue_id) AND team_id = sqlc.arg(team_id);

-- name: TeamReviewRequests :many
SELECT * FROM pull_review_team_requests WHERE issue_id = ANY(sqlc.arg(ids)::uuid[]) ORDER BY at, team_id;

-- name: PullHeadRepos :many
SELECT h.issue_id::uuid AS issue_id, h.repo_id::uuid AS repo_id, h.owner_login::text AS owner_login, h.name::text AS name,
  h.gitdb_id::bigint AS gitdb_id, h.default_branch::text AS default_branch
FROM hagane_pull_head_repos(sqlc.arg(ids)::uuid[]) AS h;

-- name: ImportPullReviewers :many
SELECT r.issue_id::uuid AS issue_id, r.identity_id::uuid AS identity_id FROM hagane_import_pull_reviewers(sqlc.arg(ids)::uuid[]) AS r;

-- name: CountPulls :one
-- How many ListPulls has in all.
SELECT count(*)::int FROM issues i JOIN pulls p ON p.issue_id = i.id
WHERE i.repo_id = sqlc.arg(repo_id) AND i.kind = 'pull' AND i.deleted_at IS NULL
  AND CASE sqlc.arg(state)::text
    WHEN 'open' THEN i.state = 'open'
    WHEN 'closed' THEN i.state = 'closed'
    WHEN 'merged' THEN p.merged_at IS NOT NULL
    ELSE true END
  AND (sqlc.arg(base)::text = '' OR p.base_ref = sqlc.arg(base)::text)
  AND (sqlc.arg(head)::text = '' OR p.head_ref = sqlc.arg(head)::text)
  AND (sqlc.narg(author_id)::uuid IS NULL OR i.author_id = sqlc.narg(author_id)::uuid)
  AND (sqlc.narg(draft)::boolean IS NULL OR p.draft = sqlc.narg(draft)::boolean);
