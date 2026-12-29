-- name: NextIssueNumber :one
SELECT hagane_next_issue_number(sqlc.arg(repo_id)::uuid, sqlc.arg(kind)::text)::bigint AS number;

-- name: CreateIssue :one
INSERT INTO issues (repo_id, number, kind, title, body, author_id, on_behalf_of, milestone_id, confidential, type_id, created_at, updated_at)
VALUES (sqlc.arg(repo_id), sqlc.arg(number), sqlc.arg(kind)::text, sqlc.arg(title), sqlc.arg(body), sqlc.narg(author_id),
  sqlc.narg(on_behalf_of), sqlc.narg(milestone_id), sqlc.arg(confidential), sqlc.narg(type_id), sqlc.arg(at), sqlc.arg(at))
RETURNING *;

-- name: SeesConfidential :one
-- Whether the caller sees this issue when it's confidential. One not
-- written yet has no id.
SELECT hagane_request_sees_confidential(sqlc.arg(repo_id)::uuid, sqlc.narg(id)::uuid, sqlc.narg(author_id)::uuid, sqlc.narg(on_behalf_of)::uuid)::boolean AS sees;

-- name: SeesConfidentialComment :one
-- Whether the caller would see a confidential comment they write.
SELECT hagane_request_sees_confidential_comment(sqlc.arg(repo_id)::uuid, sqlc.narg(author_id)::uuid, sqlc.narg(on_behalf_of)::uuid)::boolean AS sees;

-- name: HideIssueEvents :exec
SELECT hagane_hide_issue_events(sqlc.arg(id)::uuid);

-- name: GetIssue :one
-- An issue or a pull request: the conversation is the same.
SELECT * FROM issues WHERE repo_id = sqlc.arg(repo_id) AND number = sqlc.arg(number) AND deleted_at IS NULL;

-- name: IssueKind :one
-- Whether {number} is an issue or a pull request, as far as the request
-- reads it (authorize's x-permission-pull).
SELECT kind FROM issues WHERE repo_id = sqlc.arg(repo_id) AND number = sqlc.arg(number) AND deleted_at IS NULL;

-- name: ListIssues :many
-- One page of the repo's issues, filtered; offset paging, since the order varies.
SELECT i.* FROM issues i
WHERE i.repo_id = sqlc.arg(repo_id) AND i.kind = 'issue' AND i.deleted_at IS NULL
  AND (sqlc.arg(state)::text = 'all' OR i.state = sqlc.arg(state)::text)
  AND (cardinality(sqlc.arg(labels)::text[]) = 0 OR (
    SELECT count(DISTINCT lower(l.name)) FROM issue_labels il JOIN labels l ON l.id = il.label_id
    WHERE il.issue_id = i.id AND lower(l.name) = ANY(sqlc.arg(labels)::text[])) = cardinality(sqlc.arg(labels)::text[]))
  AND CASE sqlc.arg(milestone_mode)::text
    WHEN 'none' THEN i.milestone_id IS NULL
    WHEN 'any' THEN i.milestone_id IS NOT NULL
    WHEN 'id' THEN i.milestone_id = sqlc.narg(milestone_id)::uuid
    ELSE true END
  AND CASE sqlc.arg(assignee_mode)::text
    WHEN 'none' THEN NOT EXISTS (SELECT 1 FROM issue_assignees a WHERE a.issue_id = i.id)
    WHEN 'any' THEN EXISTS (SELECT 1 FROM issue_assignees a WHERE a.issue_id = i.id)
    WHEN 'id' THEN EXISTS (SELECT 1 FROM issue_assignees a WHERE a.issue_id = i.id AND a.principal_id = sqlc.narg(assignee_id)::uuid)
    ELSE true END
  AND (sqlc.narg(author_id)::uuid IS NULL OR i.author_id = sqlc.narg(author_id)::uuid)
  AND (sqlc.narg(confidential)::boolean IS NULL OR i.confidential = sqlc.narg(confidential)::boolean)
  AND (sqlc.arg(q)::text = '' OR hagane_issue_search(i.title, i.body) @@ plainto_tsquery('simple', sqlc.arg(q)::text))
  AND CASE sqlc.arg(type_mode)::text
    WHEN 'none' THEN i.type_id IS NULL
    WHEN 'any' THEN i.type_id IS NOT NULL
    WHEN 'id' THEN i.type_id = sqlc.narg(type_id)::uuid
    ELSE true END
  AND (sqlc.narg(fields)::jsonb IS NULL OR hagane_issue_fields_match(i.id, sqlc.narg(fields)::jsonb))
ORDER BY
  CASE WHEN sqlc.arg(sort)::text = 'field' AND sqlc.arg(dir)::text = 'asc' THEN hagane_issue_field_key(i.id, sqlc.narg(sort_field)::uuid) END ASC NULLS LAST,
  CASE WHEN sqlc.arg(sort)::text = 'field' AND sqlc.arg(dir)::text = 'desc' THEN hagane_issue_field_key(i.id, sqlc.narg(sort_field)::uuid) END DESC NULLS LAST,
  CASE WHEN sqlc.arg(sort)::text = 'field' AND sqlc.arg(dir)::text = 'asc' THEN hagane_issue_field_text(i.id, sqlc.narg(sort_field)::uuid) END ASC NULLS LAST,
  CASE WHEN sqlc.arg(sort)::text = 'field' AND sqlc.arg(dir)::text = 'desc' THEN hagane_issue_field_text(i.id, sqlc.narg(sort_field)::uuid) END DESC NULLS LAST,
  CASE WHEN sqlc.arg(sort)::text = 'relevance' THEN ts_rank(hagane_issue_search(i.title, i.body), plainto_tsquery('simple', sqlc.arg(q)::text)) END DESC,
  CASE WHEN sqlc.arg(sort)::text = 'created' AND sqlc.arg(dir)::text = 'asc' THEN i.number END ASC,
  CASE WHEN sqlc.arg(sort)::text = 'updated' AND sqlc.arg(dir)::text = 'asc' THEN i.updated_at END ASC,
  CASE WHEN sqlc.arg(sort)::text = 'updated' AND sqlc.arg(dir)::text = 'desc' THEN i.updated_at END DESC,
  CASE WHEN sqlc.arg(sort)::text = 'comments' AND sqlc.arg(dir)::text = 'asc' THEN i.comments END ASC,
  CASE WHEN sqlc.arg(sort)::text = 'comments' AND sqlc.arg(dir)::text = 'desc' THEN i.comments END DESC,
  i.number DESC
LIMIT sqlc.arg(lim) OFFSET sqlc.arg(off);

-- name: UpdateIssue :one
-- Writes the issue's changeable fields as the server computed them.
UPDATE issues SET title = sqlc.arg(title), body = sqlc.arg(body), state = sqlc.arg(state),
  state_reason = sqlc.narg(state_reason), closed_at = sqlc.narg(closed_at), closed_by = sqlc.narg(closed_by),
  import_closed_by = CASE WHEN closed_at IS NOT DISTINCT FROM sqlc.narg(closed_at) THEN import_closed_by END,
  milestone_id = sqlc.narg(milestone_id), locked_at = sqlc.narg(locked_at), lock_reason = sqlc.narg(lock_reason),
  confidential = sqlc.arg(confidential), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND deleted_at IS NULL
RETURNING *;

-- name: TouchIssue :exec
UPDATE issues SET updated_at = sqlc.arg(at) WHERE id = sqlc.arg(id);

-- name: DeleteIssue :execrows
UPDATE issues SET deleted_at = sqlc.arg(at)::timestamptz, deleted_by = sqlc.narg(by)
WHERE id = sqlc.arg(id) AND deleted_at IS NULL;

-- name: IssueLabels :many
SELECT il.issue_id, l.* FROM issue_labels il JOIN labels l ON l.id = il.label_id
WHERE il.issue_id = ANY(sqlc.arg(ids)::uuid[])
ORDER BY lower(l.name);

-- name: AddIssueLabel :execrows
INSERT INTO issue_labels (issue_id, label_id) VALUES (sqlc.arg(issue_id), sqlc.arg(label_id)) ON CONFLICT DO NOTHING;

-- name: RemoveIssueLabel :execrows
DELETE FROM issue_labels WHERE issue_id = sqlc.arg(issue_id) AND label_id = sqlc.arg(label_id);

-- name: IssueAssignees :many
SELECT issue_id, principal_id FROM issue_assignees WHERE issue_id = ANY(sqlc.arg(ids)::uuid[]) ORDER BY principal_id;

-- name: AddIssueAssignee :execrows
INSERT INTO issue_assignees (issue_id, principal_id) VALUES (sqlc.arg(issue_id), sqlc.arg(principal_id)) ON CONFLICT DO NOTHING;

-- name: RemoveIssueAssignee :execrows
DELETE FROM issue_assignees WHERE issue_id = sqlc.arg(issue_id) AND principal_id = sqlc.arg(principal_id);

-- name: IssueAssignee :one
-- '' when they can't be assigned.
SELECT coalesce(hagane_issue_assignee(sqlc.arg(repo_id)::uuid, sqlc.arg(login)::text)::text, '')::text AS id;

-- name: IssueAssigneeOn :one
-- The same for an issue or pull request that exists: by its kind (00620).
SELECT coalesce(hagane_issue_assignee_on(sqlc.arg(issue_id)::uuid, sqlc.arg(login)::text)::text, '')::text AS id;

-- name: PrincipalRefs :many
SELECT r.id::uuid AS id, r.login::text AS login, r.kind::text AS kind, r.display_name::text AS display_name,
  r.on_behalf_login::text AS on_behalf_login, r.avatar_hash::text AS avatar_hash
FROM hagane_principal_refs(sqlc.arg(ids)::uuid[]) r;

-- name: ImportIdentityRefs :many
SELECT r.id::uuid AS id, r.login::text AS login, r.host::text AS host, r.url::text AS url
FROM hagane_import_identity_refs(sqlc.arg(ids)::uuid[]) r;

-- name: ImportIssueAssignees :many
SELECT a.issue_id::uuid AS issue_id, a.identity_id::uuid AS identity_id
FROM hagane_import_issue_assignees(sqlc.arg(ids)::uuid[]) a;

-- name: PrincipalByLogin :one
-- A login, for filters: the caller's enterprise's, or one whose refs show.
SELECT id FROM principals WHERE lower(login) = lower(sqlc.arg(login)) AND deleted_at IS NULL;

-- name: InsertIssueEvent :exec
INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, on_behalf_of, data, at)
VALUES (sqlc.arg(issue_id), sqlc.arg(repo_id), sqlc.arg(kind), sqlc.narg(actor_id), sqlc.narg(on_behalf_of), sqlc.arg(data), sqlc.arg(at));

-- name: IssueTimeline :many
-- Comments and the other entries, oldest first.
SELECT t.kind, t.id, t.at, t.actor_id, t.import_actor_id, t.data FROM (
  SELECT 'comment'::text AS kind, c.id, c.created_at AS at, c.author_id AS actor_id, c.import_author_id AS import_actor_id, '{}'::jsonb AS data, c.pos
  FROM issue_comments c WHERE c.issue_id = sqlc.arg(issue_id) AND c.deleted_at IS NULL
  UNION ALL
  SELECT e.kind, e.id, e.at, e.actor_id, e.import_actor_id, e.data, e.pos FROM issue_events e WHERE e.issue_id = sqlc.arg(issue_id)
  UNION ALL
  SELECT 'referenced'::text, f.id, f.at, f.actor_id, f.import_actor_id, f.data, f.pos FROM hagane_issue_referrers(sqlc.arg(issue_id)) f
) t
ORDER BY t.at, t.pos
LIMIT sqlc.arg(lim) OFFSET sqlc.arg(off);

-- name: CreateComment :one
INSERT INTO issue_comments (issue_id, repo_id, author_id, on_behalf_of, body, confidential, created_at, updated_at)
VALUES (sqlc.arg(issue_id), sqlc.arg(repo_id), sqlc.narg(author_id), sqlc.narg(on_behalf_of), sqlc.arg(body), sqlc.arg(confidential), sqlc.arg(at), sqlc.arg(at))
RETURNING *;

-- name: GetComment :one
SELECT * FROM issue_comments WHERE id = sqlc.arg(id) AND issue_id = sqlc.arg(issue_id) AND deleted_at IS NULL;

-- name: CommentsByID :many
SELECT * FROM issue_comments WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND deleted_at IS NULL;

-- name: ListComments :many
SELECT * FROM issue_comments WHERE issue_id = sqlc.arg(issue_id) AND deleted_at IS NULL
ORDER BY created_at, pos LIMIT sqlc.arg(lim) OFFSET sqlc.arg(off);

-- name: UpdateComment :one
UPDATE issue_comments SET body = sqlc.arg(body), edited_at = sqlc.arg(at)::timestamptz, updated_at = sqlc.arg(at)::timestamptz
WHERE id = sqlc.arg(id) AND deleted_at IS NULL
RETURNING *;

-- name: DeleteComment :execrows
UPDATE issue_comments SET deleted_at = sqlc.arg(at)::timestamptz, deleted_by = sqlc.narg(by) WHERE id = sqlc.arg(id) AND deleted_at IS NULL;

-- name: ReactionCounts :many
-- Per issue (comment_id NULL) or comment, each content's count and whether the caller gave it.
SELECT issue_id, comment_id, content, count(*)::int AS n,
  coalesce(bool_or(principal_id = hagane_current_principal()), false)::boolean AS mine
FROM reactions
WHERE issue_id = ANY(sqlc.arg(issue_ids)::uuid[])
  AND (comment_id IS NULL OR comment_id = ANY(sqlc.arg(comment_ids)::uuid[]))
GROUP BY issue_id, comment_id, content
ORDER BY content;

-- name: AddReaction :exec
INSERT INTO reactions (repo_id, issue_id, comment_id, principal_id, content, created_at)
VALUES (sqlc.arg(repo_id), sqlc.arg(issue_id), sqlc.narg(comment_id), hagane_current_principal(), sqlc.arg(content), sqlc.arg(at))
ON CONFLICT DO NOTHING;

-- name: RemoveReaction :execrows
DELETE FROM reactions
WHERE issue_id = sqlc.arg(issue_id) AND comment_id IS NOT DISTINCT FROM sqlc.narg(comment_id)::uuid
  AND principal_id = hagane_current_principal() AND content = sqlc.arg(content);

-- name: ListLabels :many
SELECT * FROM labels WHERE repo_id = sqlc.arg(repo_id) ORDER BY lower(name) LIMIT sqlc.arg(lim) OFFSET sqlc.arg(off);

-- name: LabelsByName :many
SELECT * FROM labels WHERE repo_id = sqlc.arg(repo_id) AND lower(name) = ANY(sqlc.arg(names)::text[]);

-- name: GetLabel :one
SELECT * FROM labels WHERE repo_id = sqlc.arg(repo_id) AND id = sqlc.arg(id);

-- name: CreateLabel :one
INSERT INTO labels (repo_id, name, color, description, exclusive, created_at, updated_at)
VALUES (sqlc.arg(repo_id), sqlc.arg(name), sqlc.arg(color), sqlc.arg(description), sqlc.arg(exclusive), sqlc.arg(at), sqlc.arg(at))
RETURNING *;

-- name: UpdateLabel :one
UPDATE labels SET name = sqlc.arg(name), color = sqlc.arg(color), description = sqlc.arg(description),
  exclusive = sqlc.arg(exclusive), archived_at = sqlc.narg(archived_at), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND repo_id = sqlc.arg(repo_id)
RETURNING *;

-- name: DeleteLabel :execrows
DELETE FROM labels WHERE id = sqlc.arg(id) AND repo_id = sqlc.arg(repo_id);

-- name: ListMilestones :many
SELECT m.*,
  (SELECT count(*) FROM issues i WHERE i.milestone_id = m.id AND i.deleted_at IS NULL AND i.state = 'open')::int AS open_issues,
  (SELECT count(*) FROM issues i WHERE i.milestone_id = m.id AND i.deleted_at IS NULL AND i.state = 'closed')::int AS closed_issues
FROM milestones m
WHERE m.repo_id = sqlc.arg(repo_id) AND (sqlc.arg(state)::text = 'all' OR m.state = sqlc.arg(state)::text)
ORDER BY m.state DESC, m.due_on NULLS LAST, lower(m.title)
LIMIT sqlc.arg(lim) OFFSET sqlc.arg(off);

-- name: MilestonesByID :many
SELECT m.*,
  (SELECT count(*) FROM issues i WHERE i.milestone_id = m.id AND i.deleted_at IS NULL AND i.state = 'open')::int AS open_issues,
  (SELECT count(*) FROM issues i WHERE i.milestone_id = m.id AND i.deleted_at IS NULL AND i.state = 'closed')::int AS closed_issues
FROM milestones m WHERE m.repo_id = sqlc.arg(repo_id) AND m.id = ANY(sqlc.arg(ids)::uuid[]);

-- name: CreateMilestone :one
INSERT INTO milestones (repo_id, title, description, due_on, created_at, updated_at)
VALUES (sqlc.arg(repo_id), sqlc.arg(title), sqlc.arg(description), sqlc.narg(due_on), sqlc.arg(at), sqlc.arg(at))
RETURNING id;

-- name: UpdateMilestone :execrows
UPDATE milestones SET title = sqlc.arg(title), description = sqlc.arg(description), due_on = sqlc.narg(due_on),
  state = sqlc.arg(state), closed_at = sqlc.narg(closed_at), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND repo_id = sqlc.arg(repo_id);

-- name: DeleteMilestone :execrows
DELETE FROM milestones WHERE id = sqlc.arg(id) AND repo_id = sqlc.arg(repo_id);

-- name: InsertEvent :exec
INSERT INTO events (enterprise_id, type, org_id, repo_id, perm, actor_id, actor_login, actor_kind, on_behalf_of, on_behalf_login, payload, at)
VALUES (sqlc.arg(enterprise_id), sqlc.arg(type), sqlc.narg(org_id), sqlc.narg(repo_id), sqlc.arg(perm), sqlc.narg(actor_id),
  sqlc.arg(actor_login), sqlc.arg(actor_kind), sqlc.narg(on_behalf_of), sqlc.arg(on_behalf_login), sqlc.arg(payload), sqlc.arg(at));

-- name: ChangeEvent :exec
-- A repo.*, member.* or team_member.* event, the caller's (00099).
SELECT hagane_change_event(sqlc.arg(type)::text, sqlc.arg(org_id)::uuid, sqlc.narg(repo_id)::uuid,
  sqlc.arg(payload)::jsonb, sqlc.arg(at)::timestamptz);

-- name: ListRepoEvents :many
SELECT * FROM events
WHERE repo_id = sqlc.arg(repo_id)::uuid AND enterprise_id = sqlc.arg(enterprise_id) AND seq > sqlc.arg(after)
ORDER BY seq LIMIT sqlc.arg(lim);

-- name: ApplyIssueTemplate :one
SELECT hagane_apply_issue_template(sqlc.arg(issue_id)::uuid, sqlc.arg(labels)::uuid[], sqlc.arg(assignees)::uuid[])::uuid[] AS assigned;

-- name: CountIssues :one
-- How many ListIssues has in all.
SELECT count(*)::int FROM issues i
WHERE i.repo_id = sqlc.arg(repo_id) AND i.kind = 'issue' AND i.deleted_at IS NULL
  AND (sqlc.arg(state)::text = 'all' OR i.state = sqlc.arg(state)::text)
  AND (cardinality(sqlc.arg(labels)::text[]) = 0 OR (
    SELECT count(DISTINCT lower(l.name)) FROM issue_labels il JOIN labels l ON l.id = il.label_id
    WHERE il.issue_id = i.id AND lower(l.name) = ANY(sqlc.arg(labels)::text[])) = cardinality(sqlc.arg(labels)::text[]))
  AND CASE sqlc.arg(milestone_mode)::text
    WHEN 'none' THEN i.milestone_id IS NULL
    WHEN 'any' THEN i.milestone_id IS NOT NULL
    WHEN 'id' THEN i.milestone_id = sqlc.narg(milestone_id)::uuid
    ELSE true END
  AND CASE sqlc.arg(assignee_mode)::text
    WHEN 'none' THEN NOT EXISTS (SELECT 1 FROM issue_assignees a WHERE a.issue_id = i.id)
    WHEN 'any' THEN EXISTS (SELECT 1 FROM issue_assignees a WHERE a.issue_id = i.id)
    WHEN 'id' THEN EXISTS (SELECT 1 FROM issue_assignees a WHERE a.issue_id = i.id AND a.principal_id = sqlc.narg(assignee_id)::uuid)
    ELSE true END
  AND (sqlc.narg(author_id)::uuid IS NULL OR i.author_id = sqlc.narg(author_id)::uuid)
  AND (sqlc.narg(confidential)::boolean IS NULL OR i.confidential = sqlc.narg(confidential)::boolean)
  AND (sqlc.arg(q)::text = '' OR hagane_issue_search(i.title, i.body) @@ plainto_tsquery('simple', sqlc.arg(q)::text))
  AND CASE sqlc.arg(type_mode)::text
    WHEN 'none' THEN i.type_id IS NULL
    WHEN 'any' THEN i.type_id IS NOT NULL
    WHEN 'id' THEN i.type_id = sqlc.narg(type_id)::uuid
    ELSE true END
  AND (sqlc.narg(fields)::jsonb IS NULL OR hagane_issue_fields_match(i.id, sqlc.narg(fields)::jsonb));
