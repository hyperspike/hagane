-- name: EnableAutoMerge :one
INSERT INTO pull_auto_merges (issue_id, repo_id, enabled_by, credential_id, credential_kind, method, commit_title, commit_message,
  enabled_at, next_attempt_at)
VALUES (sqlc.arg(issue_id), sqlc.arg(repo_id), sqlc.arg(enabled_by), sqlc.narg(credential_id), sqlc.arg(credential_kind),
  sqlc.arg(method), sqlc.arg(commit_title), sqlc.arg(commit_message), sqlc.arg(at), sqlc.arg(at))
ON CONFLICT (issue_id) DO UPDATE SET enabled_by = EXCLUDED.enabled_by, credential_id = EXCLUDED.credential_id,
  credential_kind = EXCLUDED.credential_kind, method = EXCLUDED.method, commit_title = EXCLUDED.commit_title,
  commit_message = EXCLUDED.commit_message, enabled_at = EXCLUDED.enabled_at, next_attempt_at = EXCLUDED.next_attempt_at,
  attempts = 0, last_error = ''
RETURNING *;

-- name: DisableAutoMerge :execrows
DELETE FROM pull_auto_merges WHERE issue_id = sqlc.arg(issue_id);

-- name: AutoMerges :many
SELECT * FROM pull_auto_merges WHERE issue_id = ANY(sqlc.arg(ids)::uuid[]);

-- name: AutoMergeDue :many
SELECT issue_id::uuid AS issue_id, repo_id::uuid AS repo_id, owner::text AS owner, repo::text AS repo, number::bigint AS number,
  open::boolean AS open, enabled_by::uuid AS enabled_by, login::text AS login, kind::text AS kind,
  enterprise_id::uuid AS enterprise_id, coalesce(on_behalf_of, '00000000-0000-0000-0000-000000000000')::uuid AS on_behalf_of, on_behalf_login::text AS on_behalf_login,
  gitdb_user::text AS gitdb_user, coalesce(credential_id, '00000000-0000-0000-0000-000000000000')::uuid AS credential_id, credential_live::boolean AS credential_live,
  method::text AS method, commit_title::text AS commit_title, commit_message::text AS commit_message, attempts::int AS attempts
FROM hagane_auto_merge_due(sqlc.arg(at)::timestamptz, sqlc.arg(lim)::int);

-- name: AutoMergeRetry :exec
SELECT hagane_auto_merge_retry(sqlc.arg(issue_id)::uuid, sqlc.arg(err)::text, sqlc.arg(next_at)::timestamptz);

-- name: AutoMergeCancel :exec
SELECT hagane_auto_merge_cancel(sqlc.arg(issue_id)::uuid, sqlc.arg(reason)::text, sqlc.arg(at)::timestamptz);

-- name: AutoMergeNudge :exec
SELECT hagane_auto_merge_nudge(sqlc.arg(repo_id)::uuid, sqlc.narg(sha)::text, sqlc.arg(at)::timestamptz);
