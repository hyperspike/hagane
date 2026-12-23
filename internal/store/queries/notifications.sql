-- name: NotifyEvents :many
SELECT x.enterprise_id::uuid AS enterprise_id, x.seq::bigint AS seq, x.type::text AS type,
  coalesce(x.repo_id, '00000000-0000-0000-0000-000000000000')::uuid AS repo_id, coalesce(x.actor_id, '00000000-0000-0000-0000-000000000000')::uuid AS actor_id,
  coalesce(x.payload, 'null'::jsonb)::jsonb AS payload, x.at::timestamptz AS at
FROM hagane_notify_events(sqlc.arg(types)::text[], sqlc.arg(lim)::int) AS x;

-- name: NotifyAdvance :one
SELECT hagane_notify_advance(sqlc.arg(enterprise)::uuid, sqlc.arg(upto)::bigint)::boolean AS moved;

-- name: Notify :one
SELECT hagane_notify(sqlc.arg(enterprise)::uuid, sqlc.arg(seq)::bigint, sqlc.arg(repo_id)::uuid, sqlc.arg(number)::bigint,
  sqlc.narg(actor)::uuid, sqlc.arg(type)::text, sqlc.arg(part)::text, sqlc.narg(part_id)::uuid, sqlc.arg(people)::text[],
  sqlc.arg(teams)::text[], sqlc.arg(assignee)::text, sqlc.arg(reviewer)::text, sqlc.arg(review_team)::text,
  sqlc.arg(opened)::boolean, sqlc.arg(everyone)::boolean, sqlc.arg(at)::timestamptz)::int AS notified;

-- name: ListNotifications :many
-- The caller's, newest first, of threads they can still read (RLS).
SELECT n.issue_id, n.reason, n.state, n.event, n.actor_id, n.part, n.part_id, n.updated_at, i.number, i.title, i.kind,
  i.state AS issue_state, i.state_reason, o.login AS owner, r.name AS repo, coalesce(p.draft, false)::boolean AS draft,
  (p.merged_at IS NOT NULL)::boolean AS merged
FROM notifications n JOIN issues i ON i.id = n.issue_id AND i.deleted_at IS NULL
JOIN repos r ON r.id = i.repo_id AND r.deleted_at IS NULL JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
LEFT JOIN pulls p ON p.issue_id = i.id
WHERE n.principal_id = hagane_current_principal() AND n.state = ANY(sqlc.arg(states)::text[])
  AND (i.kind = 'issue' OR p.issue_id IS NOT NULL)
  AND (sqlc.narg(before_at)::timestamptz IS NULL OR (n.updated_at, n.issue_id) < (sqlc.narg(before_at), sqlc.narg(before_id)::uuid))
ORDER BY n.updated_at DESC, n.issue_id DESC LIMIT sqlc.arg(lim);

-- name: CountUnread :one
-- At most lim.
SELECT count(*) FROM (
  SELECT 1 FROM notifications n JOIN issues i ON i.id = n.issue_id AND i.deleted_at IS NULL
  JOIN repos r ON r.id = i.repo_id AND r.deleted_at IS NULL JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
  LEFT JOIN pulls p ON p.issue_id = i.id
  WHERE n.principal_id = hagane_current_principal() AND n.state = 'unread' AND (i.kind = 'issue' OR p.issue_id IS NOT NULL)
  LIMIT sqlc.arg(lim)::int) x;

-- name: MarkNotification :execrows
UPDATE notifications SET state = sqlc.arg(state) WHERE principal_id = hagane_current_principal() AND issue_id = sqlc.arg(issue_id)
  AND updated_at <= sqlc.arg(upto)::timestamptz;

-- name: MarkNotifications :execrows
UPDATE notifications SET state = sqlc.arg(state) WHERE principal_id = hagane_current_principal()
  AND state = ANY(sqlc.arg(states)::text[]) AND updated_at <= sqlc.arg(upto)::timestamptz;

-- name: IssueSubscription :one
-- '' for the default, and for no notification.
SELECT coalesce((SELECT s.level FROM issue_subscriptions s WHERE s.principal_id = hagane_current_principal() AND s.issue_id = sqlc.arg(issue_id)), '')::text AS level,
  coalesce((SELECT n.state FROM notifications n WHERE n.principal_id = hagane_current_principal() AND n.issue_id = sqlc.arg(issue_id)), '')::text AS notification,
  coalesce((SELECT n.updated_at FROM notifications n WHERE n.principal_id = hagane_current_principal() AND n.issue_id = sqlc.arg(issue_id)), 'epoch')::timestamptz AS notified_at;

-- name: SetIssueSubscription :exec
INSERT INTO issue_subscriptions (principal_id, issue_id, level, at)
VALUES (hagane_current_principal(), sqlc.arg(issue_id), sqlc.arg(level), sqlc.arg(at))
ON CONFLICT (principal_id, issue_id) DO UPDATE SET level = excluded.level, at = excluded.at;

-- name: ClearIssueSubscription :exec
DELETE FROM issue_subscriptions WHERE principal_id = hagane_current_principal() AND issue_id = sqlc.arg(issue_id);

-- name: RepoSubscription :one
SELECT coalesce((SELECT s.level FROM repo_subscriptions s WHERE s.principal_id = hagane_current_principal() AND s.repo_id = sqlc.arg(repo_id)), '')::text AS level;

-- name: SetRepoSubscription :exec
INSERT INTO repo_subscriptions (principal_id, repo_id, level, at)
VALUES (hagane_current_principal(), sqlc.arg(repo_id), sqlc.arg(level), sqlc.arg(at))
ON CONFLICT (principal_id, repo_id) DO UPDATE SET level = excluded.level, at = excluded.at;

-- name: ClearRepoSubscription :exec
DELETE FROM repo_subscriptions WHERE principal_id = hagane_current_principal() AND repo_id = sqlc.arg(repo_id);

-- name: Mentionable :many
SELECT m.login::text AS login, m.name::text AS name, m.kind::text AS kind
FROM hagane_mentionable(sqlc.arg(repo_id)::uuid, sqlc.arg(term)::text, sqlc.arg(lim)::int) AS m;

-- name: NotifyReviewTexts :many
SELECT x::text AS body FROM hagane_notify_review_texts(sqlc.arg(review)::uuid) AS x;
