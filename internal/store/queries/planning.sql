-- Issue types and issue fields (00141).

-- name: MyPersonalOrgID :one
-- The caller's personal org, if they have one yet.
SELECT id FROM orgs WHERE personal_principal_id = hagane_current_principal() AND deleted_at IS NULL;

-- name: ListIssueTypes :many
SELECT * FROM issue_types WHERE org_id = sqlc.arg(org_id) ORDER BY position, lower(name);

-- name: IssueTypesByID :many
SELECT * FROM issue_types WHERE id = ANY(sqlc.arg(ids)::uuid[]);

-- name: GetIssueType :one
SELECT * FROM issue_types WHERE org_id = sqlc.arg(org_id) AND id = sqlc.arg(id);

-- name: IssueTypeByName :one
SELECT * FROM issue_types WHERE org_id = sqlc.arg(org_id) AND lower(name) = lower(sqlc.arg(name)::text);

-- name: CreateIssueType :one
INSERT INTO issue_types (org_id, name, description, color, position, archived_at, created_at, updated_at)
VALUES (sqlc.arg(org_id), sqlc.arg(name), sqlc.arg(description), sqlc.arg(color), sqlc.arg(position), sqlc.narg(archived_at),
  sqlc.arg(at), sqlc.arg(at))
RETURNING *;

-- name: UpdateIssueType :one
UPDATE issue_types SET name = sqlc.arg(name), description = sqlc.arg(description), color = sqlc.arg(color),
  position = sqlc.arg(position), archived_at = sqlc.narg(archived_at), updated_at = sqlc.arg(at)
WHERE org_id = sqlc.arg(org_id) AND id = sqlc.arg(id)
RETURNING *;

-- name: DeleteIssueType :execrows
DELETE FROM issue_types WHERE org_id = sqlc.arg(org_id) AND id = sqlc.arg(id);

-- name: NextIssueTypePosition :one
SELECT coalesce(max(position) + 1, 0)::integer FROM issue_types WHERE org_id = sqlc.arg(org_id);

-- name: ListIssueFields :many
SELECT * FROM issue_fields WHERE org_id = sqlc.arg(org_id) ORDER BY position, lower(name);

-- name: GetIssueField :one
SELECT * FROM issue_fields WHERE org_id = sqlc.arg(org_id) AND id = sqlc.arg(id);

-- name: CreateIssueField :one
INSERT INTO issue_fields (org_id, name, description, kind, options, type_ids, position, archived_at, created_at, updated_at)
VALUES (sqlc.arg(org_id), sqlc.arg(name), sqlc.arg(description), sqlc.arg(kind), sqlc.arg(options), sqlc.arg(type_ids),
  sqlc.arg(position), sqlc.narg(archived_at), sqlc.arg(at), sqlc.arg(at))
RETURNING *;

-- name: UpdateIssueField :one
UPDATE issue_fields SET name = sqlc.arg(name), description = sqlc.arg(description), options = sqlc.arg(options),
  type_ids = sqlc.arg(type_ids), position = sqlc.arg(position), archived_at = sqlc.narg(archived_at), updated_at = sqlc.arg(at)
WHERE org_id = sqlc.arg(org_id) AND id = sqlc.arg(id)
RETURNING *;

-- name: DeleteIssueField :execrows
DELETE FROM issue_fields WHERE org_id = sqlc.arg(org_id) AND id = sqlc.arg(id);

-- name: NextIssueFieldPosition :one
SELECT coalesce(max(position) + 1, 0)::integer FROM issue_fields WHERE org_id = sqlc.arg(org_id);

-- name: IssueFieldValues :many
-- The values of issues, in their fields' order.
SELECT v.* FROM issue_field_values v JOIN issue_fields f ON f.id = v.field_id
WHERE v.issue_id = ANY(sqlc.arg(ids)::uuid[])
ORDER BY v.issue_id, f.position, lower(f.name);

-- name: SetIssueFieldValue :exec
INSERT INTO issue_field_values (issue_id, field_id, repo_id, text_value, number_value, date_value, option_id, updated_at)
VALUES (sqlc.arg(issue_id), sqlc.arg(field_id), sqlc.arg(repo_id), sqlc.narg(text_value), sqlc.narg(number_value),
  sqlc.narg(date_value), sqlc.narg(option_id), sqlc.arg(at))
ON CONFLICT (issue_id, field_id) DO UPDATE SET text_value = excluded.text_value, number_value = excluded.number_value,
  date_value = excluded.date_value, option_id = excluded.option_id, updated_at = excluded.updated_at;

-- name: ClearIssueFieldValue :execrows
DELETE FROM issue_field_values WHERE issue_id = sqlc.arg(issue_id) AND field_id = sqlc.arg(field_id);

-- name: SetIssueType :one
UPDATE issues SET type_id = sqlc.narg(type_id), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND deleted_at IS NULL
RETURNING *;

-- name: IssueFieldKindsByName :many
-- The kinds of the fields of this name that the request can see, of any
-- owner: whether a search's field.<name>: value is one of them takes.
SELECT DISTINCT kind FROM issue_fields WHERE lower(name) = lower(sqlc.arg(name)::text);

-- name: OrgIsPersonal :one
SELECT (personal_principal_id IS NOT NULL)::boolean AS personal FROM orgs WHERE id = $1;

-- name: IssueFieldsByID :many
SELECT * FROM issue_fields WHERE id = ANY(sqlc.arg(ids)::uuid[]);
