-- Sub-issues and links between issues (00140). Every read is under RLS: an
-- issue the request can't read is absent, and so is a link to one.

-- name: IssueByID :one
SELECT * FROM issues WHERE id = sqlc.arg(id) AND deleted_at IS NULL;

-- name: RelatedIssues :many
-- Issues by id, with their repos' names, as the request reads them.
SELECT i.id, i.repo_id, i.number, i.title, i.state, i.state_reason, i.confidential, i.closed_at, i.kind,
  o.login::text AS owner_login, r.name::text AS repo_name
FROM issues i JOIN repos r ON r.id = i.repo_id JOIN orgs o ON o.id = r.org_id
WHERE i.id = ANY(sqlc.arg(ids)::uuid[]) AND i.deleted_at IS NULL;

-- name: SubIssues :many
-- A parent's sub-issues the request reads, in the parent's order.
SELECT i.id, i.repo_id, i.number, i.title, i.state, i.state_reason, i.confidential, i.closed_at, i.kind,
  o.login::text AS owner_login, r.name::text AS repo_name, i.sub_issue_rank
FROM issues i JOIN repos r ON r.id = i.repo_id JOIN orgs o ON o.id = r.org_id
WHERE i.parent_id = sqlc.arg(parent_id) AND i.deleted_at IS NULL
ORDER BY i.sub_issue_rank, i.created_at, i.id;

-- name: SetIssueParent :one
-- hagane_issues_nest checks the tree and puts a new child last.
UPDATE issues SET parent_id = sqlc.narg(parent_id)::uuid, updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND deleted_at IS NULL
RETURNING *;

-- name: RankSubIssue :one
SELECT hagane_rank_sub_issue(sqlc.arg(parent_id)::uuid, sqlc.arg(child_id)::uuid, sqlc.arg(rank)::float8)::boolean AS moved;

-- name: IssueLinksOf :many
-- An issue's links of kind that the request reads, with the other issue:
-- outward (it is the source) or inward (the target).
SELECT l.source_id, l.target_id, i.id, i.repo_id, i.number, i.title, i.state, i.state_reason, i.confidential, i.closed_at,
  o.login::text AS owner_login, r.name::text AS repo_name
FROM issue_links l
JOIN issues i ON i.id = CASE WHEN l.source_id = sqlc.arg(id) THEN l.target_id ELSE l.source_id END
JOIN repos r ON r.id = i.repo_id JOIN orgs o ON o.id = r.org_id
WHERE l.kind = sqlc.arg(kind)::text AND i.deleted_at IS NULL
  AND ((sqlc.arg(outward)::boolean AND l.source_id = sqlc.arg(id)) OR (sqlc.arg(inward)::boolean AND l.target_id = sqlc.arg(id)))
ORDER BY l.created_at, i.id;

-- name: AddIssueLink :execrows
INSERT INTO issue_links (source_id, target_id, kind, created_at, created_by)
VALUES (sqlc.arg(source_id), sqlc.arg(target_id), sqlc.arg(kind)::text, sqlc.arg(at), hagane_current_principal())
ON CONFLICT DO NOTHING;

-- name: RemoveIssueLink :execrows
DELETE FROM issue_links WHERE source_id = sqlc.arg(source_id) AND target_id = sqlc.arg(target_id) AND kind = sqlc.arg(kind)::text;

-- name: IssueRelationCounts :many
-- For each issue: the sub-issues the request reads and how many are
-- closed; the issues it reads that block it and that it blocks, and how
-- many of those are open.
SELECT x.id::uuid AS id,
  (SELECT count(*) FROM issues c WHERE c.parent_id = x.id AND c.deleted_at IS NULL)::int AS sub_total,
  (SELECT count(*) FROM issues c WHERE c.parent_id = x.id AND c.deleted_at IS NULL AND c.state = 'closed')::int AS sub_closed,
  (SELECT count(*) FROM issue_links l JOIN issues b ON b.id = l.source_id
   WHERE l.target_id = x.id AND l.kind = 'blocks' AND b.deleted_at IS NULL)::int AS blocked_by,
  (SELECT count(*) FROM issue_links l JOIN issues b ON b.id = l.source_id
   WHERE l.target_id = x.id AND l.kind = 'blocks' AND b.deleted_at IS NULL AND b.state = 'open')::int AS blocked_by_open,
  (SELECT count(*) FROM issue_links l JOIN issues b ON b.id = l.target_id
   WHERE l.source_id = x.id AND l.kind = 'blocks' AND b.deleted_at IS NULL)::int AS blocking,
  (SELECT count(*) FROM issue_links l JOIN issues b ON b.id = l.target_id
   WHERE l.source_id = x.id AND l.kind = 'blocks' AND b.deleted_at IS NULL AND b.state = 'open')::int AS blocking_open
FROM unnest(sqlc.arg(ids)::uuid[]) AS x(id);

-- name: LockIssueRelations :exec
-- Before a change to sub-issues or links: the locks the triggers take, in
-- their order, before any issue's row is locked.
SELECT hagane_lock_issue_relations(sqlc.arg(a)::uuid, sqlc.arg(b)::uuid);

-- name: SubIssuesClosed :one
SELECT hagane_sub_issues_closed(sqlc.arg(parent)::uuid)::boolean;
