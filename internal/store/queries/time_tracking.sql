-- name: IssueEstimate :one
SELECT coalesce((SELECT minutes FROM issue_estimates WHERE issue_id = sqlc.arg(issue_id)), 0)::int AS minutes;

-- name: SetIssueEstimate :exec
INSERT INTO issue_estimates (issue_id, repo_id, minutes, set_by, at)
VALUES (sqlc.arg(issue_id), sqlc.arg(repo_id), sqlc.arg(minutes), hagane_current_principal(), sqlc.arg(at))
ON CONFLICT (issue_id) DO UPDATE SET minutes = EXCLUDED.minutes, set_by = EXCLUDED.set_by, at = EXCLUDED.at;

-- name: ClearIssueEstimate :exec
DELETE FROM issue_estimates WHERE issue_id = sqlc.arg(issue_id);

-- name: IssueTimeEntries :many
SELECT id, principal_id, minutes, spent_on, note, comment_id, created_at FROM issue_time_entries
WHERE issue_id = sqlc.arg(issue_id) ORDER BY created_at, seq LIMIT 500;

-- name: IssueTimeSpent :one
SELECT coalesce(sum(minutes), 0)::bigint FROM issue_time_entries WHERE issue_id = sqlc.arg(issue_id);

-- name: AddIssueTime :one
INSERT INTO issue_time_entries (issue_id, repo_id, principal_id, minutes, spent_on, note, comment_id, created_at)
VALUES (sqlc.arg(issue_id), sqlc.arg(repo_id), hagane_current_principal(), sqlc.arg(minutes), sqlc.arg(spent_on), sqlc.arg(note),
  sqlc.narg(comment_id), sqlc.arg(at))
RETURNING id;

-- name: DeleteIssueTime :execrows
DELETE FROM issue_time_entries WHERE id = sqlc.arg(id) AND issue_id = sqlc.arg(issue_id);

-- name: MilestonesTime :many
-- Each milestone's issues' estimates and time spent, as the caller sees them.
SELECT i.milestone_id::uuid AS milestone_id, coalesce(sum(e.minutes), 0)::bigint AS estimate,
  coalesce(sum((SELECT sum(t.minutes) FROM issue_time_entries t WHERE t.issue_id = i.id)), 0)::bigint AS spent
FROM issues i LEFT JOIN issue_estimates e ON e.issue_id = i.id
WHERE i.milestone_id = ANY(sqlc.arg(ids)::uuid[]) AND i.deleted_at IS NULL
GROUP BY i.milestone_id;

-- name: OrgCadences :many
SELECT * FROM org_cadences WHERE org_id = sqlc.arg(org_id) ORDER BY lower(title), id LIMIT 100;

-- name: OrgCadence :one
SELECT * FROM org_cadences WHERE org_id = sqlc.arg(org_id) AND id = sqlc.arg(id);

-- name: CreateOrgCadence :one
INSERT INTO org_cadences (org_id, title, start_date, weeks, ahead, created_at, updated_at)
VALUES (sqlc.arg(org_id), sqlc.arg(title), sqlc.arg(start_date), sqlc.arg(weeks), sqlc.arg(ahead), sqlc.arg(at), sqlc.arg(at))
RETURNING *;

-- name: UpdateOrgCadence :one
UPDATE org_cadences SET title = sqlc.arg(title), start_date = sqlc.arg(start_date), weeks = sqlc.arg(weeks), ahead = sqlc.arg(ahead),
  updated_at = sqlc.arg(at)
WHERE org_id = sqlc.arg(org_id) AND id = sqlc.arg(id)
RETURNING *;

-- name: DeleteOrgCadence :execrows
DELETE FROM org_cadences WHERE org_id = sqlc.arg(org_id) AND id = sqlc.arg(id);

-- name: CadenceTime :many
-- Each iteration of the cadence's: the issues you can read that have it
-- in a field that follows the cadence, their estimates and time spent.
WITH its AS (
  SELECT DISTINCT pi.issue_id, v.iteration_id
  FROM project_fields f
  JOIN project_item_values v ON v.field_id = f.id
  JOIN project_items pi ON pi.id = v.item_id AND pi.issue_id IS NOT NULL
  JOIN issues i ON i.id = pi.issue_id AND i.deleted_at IS NULL
  WHERE f.cadence_id = sqlc.arg(cadence_id)
)
SELECT its.iteration_id::uuid AS iteration_id, count(*)::int AS issues,
  coalesce(sum((SELECT e.minutes FROM issue_estimates e WHERE e.issue_id = its.issue_id)), 0)::bigint AS estimate,
  coalesce(sum((SELECT sum(t.minutes) FROM issue_time_entries t WHERE t.issue_id = its.issue_id)), 0)::bigint AS spent
FROM its GROUP BY its.iteration_id;

-- name: AdvanceCadences :one
SELECT hagane_cadences_advance(sqlc.arg(today)::date)::int;

-- name: SyncCadence :exec
SELECT hagane_cadence_sync(sqlc.arg(id)::uuid, sqlc.arg(today)::date);
