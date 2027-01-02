-- Projects (00156). Every read here is under the policies: a project needs
-- project.read, and an item also its issue's read (hagane_reads_project_issue).

-- name: AuthorizeProject :one
SELECT project_id::uuid AS project_id, org_id::uuid AS org_id, effective::text[] AS effective, held::text[] AS held, sso::text AS sso
FROM hagane_authorize_project(sqlc.arg(owner)::text, sqlc.arg(number)::bigint);

-- name: GetProject :one
SELECT j.*, o.login AS owner_login, (o.personal_principal_id IS NOT NULL)::boolean AS personal, o.enterprise_id
FROM projects j JOIN orgs o ON o.id = j.org_id
WHERE j.id = sqlc.arg(id);

-- name: ProjectsByID :many
SELECT j.*, o.login AS owner_login, (o.personal_principal_id IS NOT NULL)::boolean AS personal, o.enterprise_id
FROM projects j JOIN orgs o ON o.id = j.org_id
WHERE j.id = ANY(sqlc.arg(ids)::uuid[]);

-- name: ProjectPermsOf :many
-- What the request may do on each of the projects.
SELECT x.project_id::uuid AS project_id, x.perms::text[] AS perms FROM hagane_request_projects_perms(sqlc.arg(ids)::uuid[]) x;

-- name: ListOwnerProjects :many
-- An owner's projects that the request reads, newest first, after the
-- number before (0 for the first page).
SELECT j.*, o.login AS owner_login, (o.personal_principal_id IS NOT NULL)::boolean AS personal, o.enterprise_id
FROM projects j JOIN orgs o ON o.id = j.org_id
WHERE j.org_id = sqlc.arg(org_id)
  AND (sqlc.arg(state)::text = 'all' OR (j.closed_at IS NULL) = (sqlc.arg(state)::text = 'open'))
  AND (sqlc.arg(before)::bigint = 0 OR j.number < sqlc.arg(before)::bigint)
ORDER BY j.number DESC
LIMIT sqlc.arg(lim);

-- name: ListRepoProjects :many
-- A repo's linked projects that the request reads (00173), newest first,
-- after the number before (0 for the first page).
SELECT j.*, o.login AS owner_login, (o.personal_principal_id IS NOT NULL)::boolean AS personal, o.enterprise_id
FROM project_repos l JOIN projects j ON j.id = l.project_id JOIN orgs o ON o.id = j.org_id
WHERE l.repo_id = sqlc.arg(repo_id)
  AND (sqlc.arg(state)::text = 'all' OR (j.closed_at IS NULL) = (sqlc.arg(state)::text = 'open'))
  AND (sqlc.arg(before)::bigint = 0 OR j.number < sqlc.arg(before)::bigint)
ORDER BY j.number DESC
LIMIT sqlc.arg(lim);

-- name: ListProjectRepos :many
-- A project's linked repos that the request reads, by name.
SELECT r.*, o.login AS owner_login, o.gitdb_org, o.personal_principal_id AS owner_user
FROM project_repos l JOIN repos r ON r.id = l.repo_id JOIN orgs o ON o.id = r.org_id
WHERE l.project_id = sqlc.arg(project_id) AND r.deleted_at IS NULL AND r.name COLLATE "C" > sqlc.arg(after)::text
ORDER BY r.name COLLATE "C"
LIMIT sqlc.arg(lim);

-- name: LinkProjectRepo :execrows
INSERT INTO project_repos (project_id, repo_id, linked_by, linked_at)
VALUES (sqlc.arg(project_id), sqlc.arg(repo_id), sqlc.arg(linked_by), sqlc.arg(at))
ON CONFLICT (project_id, repo_id) DO NOTHING;

-- name: UnlinkProjectRepo :one
-- By either side, past the policies (00173): the repo's name, or '' when
-- nothing went or the request may not.
SELECT coalesce(hagane_project_repo_unlink(sqlc.arg(project_id)::uuid, sqlc.arg(repo_id)::uuid), '')::text AS repo_name;

-- name: CreateProject :exec
-- Without RETURNING: the policy that reads it back can't see it yet.
INSERT INTO projects (id, org_id, number, title, short_description, public, creator_id, created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(org_id), 0, sqlc.arg(title), sqlc.arg(short_description), sqlc.arg(public), sqlc.arg(creator_id), sqlc.arg(at), sqlc.arg(at));

-- name: UpdateProject :execrows
UPDATE projects SET title = sqlc.arg(title), short_description = sqlc.arg(short_description), public = sqlc.arg(public),
  closed_at = sqlc.narg(closed_at), base_role = sqlc.arg(base_role), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id);

-- name: DeleteProject :execrows
DELETE FROM projects WHERE id = sqlc.arg(id);

-- name: OwnerOrg :one
-- An org that isn't a personal one, by login.
SELECT id FROM orgs WHERE lower(login) = lower(sqlc.arg(login)) AND deleted_at IS NULL AND personal_principal_id IS NULL;

-- ---- fields ----

-- name: ListProjectFields :many
SELECT * FROM project_fields WHERE project_id = sqlc.arg(project_id) ORDER BY position, lower(name);

-- name: ListProjectsFields :many
-- The fields of many projects.
SELECT * FROM project_fields WHERE project_id = ANY(sqlc.arg(project_ids)::uuid[]) ORDER BY project_id, position, lower(name);

-- name: GetProjectField :one
SELECT * FROM project_fields WHERE project_id = sqlc.arg(project_id) AND id = sqlc.arg(id);

-- name: GetProjectFieldForUpdate :one
-- A field held while it is changed: two changes of its options can't
-- both start from the same list (PL8).
SELECT * FROM project_fields WHERE project_id = sqlc.arg(project_id) AND id = sqlc.arg(id) FOR UPDATE;

-- name: LockProjectField :one
-- A field's row, held while a value of it is written: always before the
-- value's.
SELECT * FROM project_fields WHERE project_id = sqlc.arg(project_id) AND id = sqlc.arg(id) FOR SHARE;

-- name: LockProjectFields :many
SELECT * FROM project_fields WHERE project_id = sqlc.arg(project_id) AND id = ANY(sqlc.arg(ids)::uuid[]) ORDER BY id FOR SHARE;

-- name: CreateProjectField :one
INSERT INTO project_fields (project_id, name, kind, options, iteration, position, cadence_id, created_at, updated_at)
VALUES (sqlc.arg(project_id), sqlc.arg(name), sqlc.arg(kind), sqlc.arg(options), sqlc.narg(iteration), sqlc.arg(position), sqlc.narg(cadence_id),
  sqlc.arg(at), sqlc.arg(at))
RETURNING *;

-- name: UpdateProjectField :one
UPDATE project_fields SET name = sqlc.arg(name), options = sqlc.arg(options), iteration = sqlc.narg(iteration),
  position = sqlc.arg(position), cadence_id = sqlc.narg(cadence_id), updated_at = sqlc.arg(at)
WHERE project_id = sqlc.arg(project_id) AND id = sqlc.arg(id)
RETURNING *;

-- name: DeleteProjectField :execrows
DELETE FROM project_fields WHERE project_id = sqlc.arg(project_id) AND id = sqlc.arg(id);

-- name: NextProjectFieldPosition :one
SELECT coalesce(max(position) + 1, 0)::integer FROM project_fields WHERE project_id = sqlc.arg(project_id);

-- ---- items ----

-- name: ListProjectItems :many
-- A page of the items the request reads that match every term, in the
-- order asked for (hagane_project_items_page), and how many match in all
-- when counted. The page's rows are read again under the policies.
SELECT sqlc.embed(it), coalesce(p.total, -1)::integer AS total
FROM hagane_project_items_page(sqlc.arg(project_id)::uuid, sqlc.arg(archived)::boolean, sqlc.arg(terms)::jsonb, sqlc.arg(today)::date,
  sqlc.narg(view_id)::uuid, sqlc.arg(sort_key)::text, sqlc.arg(descending)::boolean, sqlc.arg(off)::integer, sqlc.arg(lim)::integer,
  sqlc.arg(counted)::boolean) p
JOIN project_items it ON it.id = p.item_id
ORDER BY p.ord::bigint;

-- name: ProjectItemCounts :many
-- How many of the items a list would have have each value of a field.
SELECT coalesce(c.value_id, '00000000-0000-0000-0000-000000000000')::uuid AS value_id, c.n::integer AS n
FROM hagane_project_items_counts(sqlc.arg(project_id)::uuid, sqlc.arg(archived)::boolean, sqlc.arg(terms)::jsonb, sqlc.arg(today)::date,
  sqlc.arg(field_id)::uuid) c;

-- name: GetProjectItem :one
SELECT * FROM project_items WHERE project_id = sqlc.arg(project_id) AND id = sqlc.arg(id);

-- name: ProjectItemOfIssue :one
SELECT * FROM project_items WHERE project_id = sqlc.arg(project_id) AND issue_id = sqlc.arg(issue_id);

-- name: AddProjectItem :one
INSERT INTO project_items (project_id, issue_id, draft_title, draft_body, rank, creator_id, created_at, updated_at)
VALUES (sqlc.arg(project_id), sqlc.narg(issue_id), sqlc.narg(draft_title), sqlc.narg(draft_body), NULL, sqlc.narg(creator_id), sqlc.arg(at), sqlc.arg(at))
ON CONFLICT (project_id, issue_id) WHERE issue_id IS NOT NULL DO NOTHING
RETURNING *;

-- name: UpdateProjectItem :one
UPDATE project_items SET draft_title = sqlc.narg(draft_title), draft_body = sqlc.narg(draft_body), archived_at = sqlc.narg(archived_at),
  rank = sqlc.arg(rank), updated_at = sqlc.arg(at)
WHERE project_id = sqlc.arg(project_id) AND id = sqlc.arg(id)
RETURNING *;

-- name: ConvertProjectItem :one
UPDATE project_items SET issue_id = sqlc.arg(issue_id), draft_title = NULL, draft_body = NULL, updated_at = sqlc.arg(at)
WHERE project_id = sqlc.arg(project_id) AND id = sqlc.arg(id) AND issue_id IS NULL
RETURNING *;

-- name: DeleteProjectItem :execrows
DELETE FROM project_items WHERE project_id = sqlc.arg(project_id) AND id = sqlc.arg(id);

-- name: ProjectRankAfter :one
-- The rank between item after (or the start, when null) and the next one,
-- in the project's order (view null) or a view's, where it has its own;
-- room is false when there is none between them, as after many moves into
-- one place (hagane_project_respace makes some).
WITH ranks AS (
  SELECT it.id, coalesce(vr.rank, it.rank) AS rank FROM project_items it
  LEFT JOIN project_view_ranks vr ON vr.view_id = sqlc.narg(view_id)::uuid AND vr.item_id = it.id
  WHERE it.project_id = sqlc.arg(project_id) AND it.id <> sqlc.arg(moving)::uuid
),
lo AS (SELECT rank FROM ranks WHERE id = sqlc.narg(after)::uuid),
hi AS (SELECT min(r.rank) AS rank FROM ranks r WHERE r.rank > coalesce((SELECT rank FROM lo), '-Infinity'::numeric)),
mid AS (SELECT CASE
  WHEN sqlc.narg(after)::uuid IS NOT NULL AND NOT EXISTS (SELECT 1 FROM lo) THEN NULL
  WHEN (SELECT rank FROM lo) IS NULL AND (SELECT rank FROM hi) IS NULL THEN 1024
  WHEN (SELECT rank FROM lo) IS NULL THEN (SELECT rank FROM hi) - 1024
  WHEN (SELECT rank FROM hi) IS NULL THEN (SELECT rank FROM lo) + 1024
  ELSE ((SELECT rank FROM lo) + (SELECT rank FROM hi)) / 2 END AS rank)
SELECT mid.rank::numeric AS rank,
  (mid.rank IS NULL OR ((SELECT rank FROM lo) IS NULL OR mid.rank > (SELECT rank FROM lo))
    AND ((SELECT rank FROM hi) IS NULL OR mid.rank < (SELECT rank FROM hi))
    AND NOT EXISTS (SELECT 1 FROM ranks r WHERE r.rank = (SELECT rank FROM lo) AND r.id <> sqlc.narg(after)::uuid))::boolean AS room
FROM mid;

-- name: RespaceProjectRanks :exec
SELECT hagane_project_respace(sqlc.arg(project_id)::uuid, sqlc.narg(view_id)::uuid);

-- name: SetProjectViewRank :exec
INSERT INTO project_view_ranks (view_id, item_id, project_id, rank) VALUES (sqlc.arg(view_id), sqlc.arg(item_id), sqlc.arg(project_id), sqlc.arg(rank))
ON CONFLICT (view_id, item_id) DO UPDATE SET rank = excluded.rank;

-- name: ProjectItemValues :many
SELECT * FROM project_item_values WHERE item_id = ANY(sqlc.arg(ids)::uuid[]);

-- name: SetProjectItemValue :exec
INSERT INTO project_item_values (item_id, field_id, project_id, text_value, number_value, date_value, option_id, iteration_id, updated_at)
VALUES (sqlc.arg(item_id), sqlc.arg(field_id), sqlc.arg(project_id), sqlc.narg(text_value), sqlc.narg(number_value), sqlc.narg(date_value),
  sqlc.narg(option_id), sqlc.narg(iteration_id), sqlc.arg(at))
ON CONFLICT (item_id, field_id) DO UPDATE SET text_value = excluded.text_value, number_value = excluded.number_value,
  date_value = excluded.date_value, option_id = excluded.option_id, iteration_id = excluded.iteration_id, updated_at = excluded.updated_at;

-- name: ClearProjectItemValue :execrows
DELETE FROM project_item_values WHERE item_id = sqlc.arg(item_id) AND field_id = sqlc.arg(field_id);

-- name: ProjectItemIssues :many
-- The issues of a page's items, as the request reads them.
SELECT sqlc.embed(i), o.login AS owner_login, r.name AS repo_name, coalesce(p.draft, false)::boolean AS pull_draft,
  (p.merged_at IS NOT NULL)::boolean AS merged, m.title AS milestone_title, y.name AS type_name, r.enterprise_id AS repo_enterprise
FROM issues i
JOIN repos r ON r.id = i.repo_id AND r.deleted_at IS NULL
JOIN orgs o ON o.id = r.org_id
LEFT JOIN pulls p ON p.issue_id = i.id
LEFT JOIN milestones m ON m.id = i.milestone_id
LEFT JOIN issue_types y ON y.id = i.type_id
WHERE i.id = ANY(sqlc.arg(ids)::uuid[]) AND i.deleted_at IS NULL;

-- name: IssueByRepoNumber :one
-- An issue or pull request by its repo's name and its number, that the
-- request reads (and a pull request's pulls row, which RLS shows only to
-- those who read pulls).
SELECT i.id, i.repo_id, i.kind, i.confidential, r.enterprise_id FROM issues i
JOIN repos r ON r.id = i.repo_id AND r.deleted_at IS NULL
JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
WHERE lower(o.login) = lower(sqlc.arg(owner)) AND lower(r.name) = lower(sqlc.arg(name)) AND i.number = sqlc.arg(number)
  AND i.deleted_at IS NULL AND hagane_reads_project_issue(i.id);

-- name: LockIssue :one
SELECT * FROM issues WHERE id = sqlc.arg(id) AND deleted_at IS NULL FOR UPDATE;

-- name: IssueItems :many
-- An issue's items, in the projects the request reads: the first lim.
SELECT * FROM project_items WHERE issue_id = sqlc.arg(issue_id) ORDER BY created_at, id LIMIT sqlc.arg(lim);

-- ---- views ----

-- name: ListProjectViews :many
SELECT * FROM project_views WHERE project_id = sqlc.arg(project_id) ORDER BY position, number;

-- name: GetProjectView :one
SELECT * FROM project_views WHERE project_id = sqlc.arg(project_id) AND number = sqlc.arg(number);

-- name: CreateProjectView :one
INSERT INTO project_views (project_id, number, name, layout, filter, group_by, column_field, sort_by, sort_desc, slice_by, fields, position,
  column_limits, hidden_columns, columns_field, created_at, updated_at)
VALUES (sqlc.arg(project_id), NULL, sqlc.arg(name), sqlc.arg(layout), sqlc.arg(filter), sqlc.narg(group_by), sqlc.narg(column_field),
  sqlc.narg(sort_by), sqlc.arg(sort_desc), sqlc.narg(slice_by), sqlc.arg(fields), sqlc.arg(position), sqlc.arg(column_limits)::jsonb,
  sqlc.arg(hidden_columns)::text[], sqlc.narg(columns_field)::uuid, sqlc.arg(at), sqlc.arg(at))
RETURNING *;

-- name: UpdateProjectView :one
UPDATE project_views SET name = sqlc.arg(name), layout = sqlc.arg(layout), filter = sqlc.arg(filter), group_by = sqlc.narg(group_by),
  column_field = sqlc.narg(column_field), sort_by = sqlc.narg(sort_by), sort_desc = sqlc.arg(sort_desc), slice_by = sqlc.narg(slice_by),
  fields = sqlc.arg(fields), position = sqlc.arg(position), column_limits = sqlc.arg(column_limits)::jsonb,
  hidden_columns = sqlc.arg(hidden_columns)::text[], columns_field = sqlc.narg(columns_field)::uuid, updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: DeleteProjectView :execrows
DELETE FROM project_views WHERE id = sqlc.arg(id);

-- name: CountProjectViews :one
SELECT count(*)::integer FROM project_views WHERE project_id = sqlc.arg(project_id);

-- ---- workflows ----

-- name: ListProjectWorkflows :many
SELECT * FROM project_workflows WHERE project_id = sqlc.arg(project_id)
ORDER BY array_position(ARRAY['item_added', 'item_closed', 'pull_merged', 'item_reopened', 'auto_add', 'auto_archive', 'status_closes'], kind);

-- name: GetProjectWorkflow :one
SELECT * FROM project_workflows WHERE project_id = sqlc.arg(project_id) AND kind = sqlc.arg(kind);

-- name: UpdateProjectWorkflow :one
UPDATE project_workflows SET enabled = sqlc.arg(enabled), field_id = sqlc.narg(field_id), option_id = sqlc.narg(option_id),
  option_ids = sqlc.arg(option_ids), repo_id = sqlc.narg(repo_id), filter = sqlc.arg(filter), terms = sqlc.arg(terms), updated_at = sqlc.arg(at)
WHERE project_id = sqlc.arg(project_id) AND kind = sqlc.arg(kind)
RETURNING *;

-- name: RepoNamesByID :many
SELECT r.id, o.login AS owner_login, r.name FROM repos r JOIN orgs o ON o.id = r.org_id WHERE r.id = ANY(sqlc.arg(ids)::uuid[]);

-- name: AutoArchiveProjectItems :one
SELECT a.archived::integer AS archived, coalesce(a.last_id, '00000000-0000-0000-0000-000000000000')::uuid AS last_id
FROM hagane_projects_auto_archive(sqlc.arg(now)::timestamptz, sqlc.narg(after)::uuid, sqlc.arg(lim)::integer) a;

-- ---- roles ----

-- name: ListProjectCollaborators :many
SELECT principal_id, role FROM project_collaborators WHERE project_id = sqlc.arg(project_id) ORDER BY created_at, principal_id;

-- name: ListProjectTeams :many
SELECT g.team_id, g.role, t.slug FROM project_teams g JOIN teams t ON t.id = g.team_id AND t.deleted_at IS NULL
WHERE g.project_id = sqlc.arg(project_id) ORDER BY t.slug;

-- name: SetProjectCollaborator :exec
INSERT INTO project_collaborators (project_id, principal_id, role, created_at) VALUES (sqlc.arg(project_id), sqlc.arg(principal_id), sqlc.arg(role), sqlc.arg(at))
ON CONFLICT (project_id, principal_id) DO UPDATE SET role = excluded.role;

-- name: RemoveProjectCollaborator :execrows
DELETE FROM project_collaborators WHERE project_id = sqlc.arg(project_id) AND principal_id = sqlc.arg(principal_id);

-- name: SetProjectTeam :exec
INSERT INTO project_teams (project_id, team_id, role, created_at) VALUES (sqlc.arg(project_id), sqlc.arg(team_id), sqlc.arg(role), sqlc.arg(at))
ON CONFLICT (project_id, team_id) DO UPDATE SET role = excluded.role;

-- name: RemoveProjectTeam :execrows
DELETE FROM project_teams WHERE project_id = sqlc.arg(project_id) AND team_id = sqlc.arg(team_id);

-- name: TeamOfOrg :one
SELECT id FROM teams WHERE org_id = sqlc.arg(org_id) AND slug = sqlc.arg(slug) AND deleted_at IS NULL;

-- name: PrincipalOfEnterprise :one
SELECT id FROM principals WHERE lower(login) = lower(sqlc.arg(login)) AND enterprise_id = sqlc.arg(enterprise_id) AND deleted_at IS NULL;

-- ---- events and timeline ----

-- name: InsertProjectEvent :exec
-- An event about a project (project_id): about one of its issue's items
-- when repo_id is set, read with perm there and project.read; about the
-- project itself or a draft otherwise, read with project.read.
INSERT INTO events (enterprise_id, type, org_id, repo_id, project_id, perm, actor_id, actor_login, actor_kind, on_behalf_of, on_behalf_login,
  payload, at)
VALUES (sqlc.arg(enterprise_id), sqlc.arg(type), sqlc.arg(org_id), sqlc.narg(repo_id), sqlc.arg(project_id), sqlc.arg(perm), sqlc.narg(actor_id),
  sqlc.arg(actor_login), sqlc.arg(actor_kind), sqlc.narg(on_behalf_of), sqlc.arg(on_behalf_login), sqlc.arg(payload), sqlc.arg(at));

-- name: InsertProjectTimeline :exec
INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, on_behalf_of, data, at, project_id)
VALUES (sqlc.arg(issue_id), sqlc.arg(repo_id), sqlc.arg(kind), sqlc.narg(actor_id), sqlc.narg(on_behalf_of), sqlc.arg(data), sqlc.arg(at),
  sqlc.arg(project_id));

-- name: ForgetProjectField :exec
-- A field deleted: the views that showed, grouped, sorted or sliced by it
-- don't, and its options' and iterations' (gone) column limits and hidden
-- columns go; a view whose columns it was loses its none's too.
UPDATE project_views SET fields = array_remove(fields, sqlc.arg(key)::text),
  group_by = NULLIF(group_by, sqlc.arg(key)::text), column_field = NULLIF(column_field, sqlc.arg(key)::text),
  sort_by = NULLIF(sort_by, sqlc.arg(key)::text), slice_by = NULLIF(slice_by, sqlc.arg(key)::text),
  column_limits = column_limits - sqlc.arg(gone)::text[]
    - CASE WHEN column_field = sqlc.arg(key)::text THEN ARRAY['none'] ELSE '{}'::text[] END,
  hidden_columns = ARRAY(SELECT h FROM unnest(hidden_columns) h WHERE h <> ALL(sqlc.arg(gone)::text[])
    AND NOT (h = 'none' AND column_field IS NOT DISTINCT FROM sqlc.arg(key)::text))
WHERE project_id = sqlc.arg(project_id);

-- name: ProjectsReadable :many
-- Of ids, the projects the caller reads: the sync hub's follows (LD1).
SELECT x::uuid AS id FROM unnest(sqlc.arg(ids)::uuid[]) AS x WHERE 'project.read' = ANY(hagane_request_project_perms(x));

-- name: CountProjectColumn :one
-- A board column's items, for its hard limit: every unarchived item of
-- the project with that value (col an option or iteration id, or none),
-- under a lock on the field's columns held to the commit.
SELECT hagane_project_column_count(sqlc.arg(project_id)::uuid, sqlc.arg(field_id)::uuid, sqlc.arg(col)::text)::bigint AS n;
