-- Forge-wide search (internal/search, docs/design/search.md). RLS decides
-- what each search can see, as for any read: an issue needs
-- repo.issues.read on its repo, a pull request repo.pulls.read too (its
-- pulls row is hidden otherwise), a repo repo.metadata.read, an org
-- org.read. `fragment` is the text lowercased with LIKE's wildcards escaped,
-- for matching fragments of names. A search gives ids; the *ByID queries
-- read what a page shows, under RLS again.

-- name: SearchIssues :many
-- A page of the issues and pull requests that match: their text (title
-- and body) or a comment's, and every filter given. total is how many
-- match in all.
WITH q AS (SELECT websearch_to_tsquery('simple', sqlc.arg(text)::text) AS tsq),
matched AS (
  SELECT i.id FROM issues i, q
  WHERE i.deleted_at IS NULL AND hagane_issue_search(i.title, i.body) @@ q.tsq
  UNION
  SELECT c.issue_id FROM issue_comments c, q
  WHERE c.deleted_at IS NULL AND hagane_comment_search(c.body) @@ q.tsq
)
SELECT i.id, ts_rank(hagane_issue_search(i.title, i.body), (SELECT tsq FROM q))::float8 AS score,
       count(*) OVER ()::integer AS total
FROM issues i
JOIN repos r ON r.id = i.repo_id AND r.deleted_at IS NULL
JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
LEFT JOIN pulls p ON p.issue_id = i.id
WHERE i.deleted_at IS NULL
  AND (sqlc.arg(text)::text = '' OR i.id IN (SELECT id FROM matched))
  AND (i.kind = 'issue' OR p.issue_id IS NOT NULL)
  AND (sqlc.arg(kind)::text = '' OR i.kind = sqlc.arg(kind)::text)
  AND (sqlc.arg(state)::text = '' OR i.state = sqlc.arg(state)::text)
  AND (sqlc.narg(merged)::boolean IS NULL OR (p.merged_at IS NOT NULL) = sqlc.narg(merged)::boolean)
  AND (sqlc.narg(draft)::boolean IS NULL OR p.draft = sqlc.narg(draft)::boolean)
  AND (cardinality(sqlc.arg(repos)::text[]) = 0 OR lower(o.login) || '/' || lower(r.name) = ANY(sqlc.arg(repos)::text[]))
  AND (cardinality(sqlc.arg(orgs)::text[]) = 0 OR lower(o.login) = ANY(sqlc.arg(orgs)::text[]))
  AND (sqlc.narg(author_id)::uuid IS NULL OR i.author_id = sqlc.narg(author_id)::uuid)
  AND (sqlc.narg(assignee_id)::uuid IS NULL
    OR EXISTS (SELECT 1 FROM issue_assignees a WHERE a.issue_id = i.id AND a.principal_id = sqlc.narg(assignee_id)::uuid))
  AND (cardinality(sqlc.arg(labels)::text[]) = 0 OR (
    SELECT count(DISTINCT lower(l.name)) FROM issue_labels il JOIN labels l ON l.id = il.label_id
    WHERE il.issue_id = i.id AND lower(l.name) = ANY(sqlc.arg(labels)::text[])) = cardinality(sqlc.arg(labels)::text[]))
ORDER BY
  CASE WHEN sqlc.arg(sort)::text = 'best-match' THEN ts_rank(hagane_issue_search(i.title, i.body), (SELECT tsq FROM q)) END DESC,
  CASE WHEN sqlc.arg(sort)::text = 'created' AND sqlc.arg(descending)::boolean THEN i.created_at END DESC,
  CASE WHEN sqlc.arg(sort)::text = 'created' AND NOT sqlc.arg(descending)::boolean THEN i.created_at END ASC,
  CASE WHEN sqlc.arg(sort)::text = 'updated' AND sqlc.arg(descending)::boolean THEN i.updated_at END DESC,
  CASE WHEN sqlc.arg(sort)::text = 'updated' AND NOT sqlc.arg(descending)::boolean THEN i.updated_at END ASC,
  CASE WHEN sqlc.arg(sort)::text = 'comments' AND sqlc.arg(descending)::boolean THEN i.comments END DESC,
  CASE WHEN sqlc.arg(sort)::text = 'comments' AND NOT sqlc.arg(descending)::boolean THEN i.comments END ASC,
  i.created_at DESC, i.number DESC, lower(o.login), lower(r.name)
LIMIT sqlc.arg(lim) OFFSET sqlc.arg(off);

-- name: SearchRepos :many
-- A page of the repos that match: words in the name, topics or
-- description, or a fragment of the name. An exact name ranks first, then
-- a name the text starts.
WITH q AS (SELECT websearch_to_tsquery('simple', sqlc.arg(text)::text) AS tsq)
SELECT r.id,
       (CASE WHEN sqlc.arg(text)::text = '' THEN 0
             ELSE CASE WHEN lower(r.name) = lower(sqlc.arg(text)::text) THEN 3
                       WHEN lower(r.name) LIKE sqlc.arg(fragment)::text || '%' THEN 2
                       WHEN lower(r.name) LIKE '%' || sqlc.arg(fragment)::text || '%' THEN 1
                       ELSE 0 END
                  + ts_rank(hagane_repo_search(r.name, r.topics, r.description), (SELECT tsq FROM q)) END)::float8 AS score,
       count(*) OVER ()::integer AS total
FROM repos r JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
WHERE r.deleted_at IS NULL
  AND 'repo.metadata.read' = ANY(hagane_request_repo_perms(r.id))
  AND (sqlc.arg(text)::text = ''
    OR hagane_repo_search(r.name, r.topics, r.description) @@ (SELECT tsq FROM q)
    OR lower(r.name) LIKE '%' || sqlc.arg(fragment)::text || '%')
  AND (cardinality(sqlc.arg(orgs)::text[]) = 0 OR lower(o.login) = ANY(sqlc.arg(orgs)::text[]))
  AND r.topics @> sqlc.arg(topics)::text[]
  AND (sqlc.arg(visibility)::text = '' OR r.visibility = sqlc.arg(visibility)::text)
  AND (sqlc.narg(archived)::boolean IS NULL OR r.archived = sqlc.narg(archived)::boolean)
ORDER BY
  CASE WHEN sqlc.arg(sort)::text = 'best-match' THEN
    CASE WHEN lower(r.name) = lower(sqlc.arg(text)::text) THEN 3
         WHEN lower(r.name) LIKE sqlc.arg(fragment)::text || '%' THEN 2
         WHEN lower(r.name) LIKE '%' || sqlc.arg(fragment)::text || '%' THEN 1
         ELSE 0 END
    + ts_rank(hagane_repo_search(r.name, r.topics, r.description), (SELECT tsq FROM q)) END DESC,
  CASE WHEN sqlc.arg(sort)::text = 'updated' AND sqlc.arg(descending)::boolean THEN r.updated_at END DESC,
  CASE WHEN sqlc.arg(sort)::text = 'updated' AND NOT sqlc.arg(descending)::boolean THEN r.updated_at END ASC,
  CASE WHEN sqlc.arg(sort)::text = 'name' AND sqlc.arg(descending)::boolean THEN lower(o.login) || '/' || lower(r.name) END DESC,
  lower(o.login) || '/' || lower(r.name)
LIMIT sqlc.arg(lim) OFFSET sqlc.arg(off);

-- name: ReposByID :many
-- The repos of a search's page, as getRepository gives them.
SELECT r.*, o.login AS owner_login, o.gitdb_org, o.personal_principal_id AS owner_user
FROM repos r JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
WHERE r.id = ANY(sqlc.arg(ids)::uuid[]) AND r.deleted_at IS NULL
  AND 'repo.metadata.read' = ANY(hagane_request_repo_perms(r.id));

-- name: SearchOrgs :many
-- A page of the orgs that match a fragment of their login or name. An
-- exact login ranks first, then a login
-- the text starts.
SELECT o.id,
       (CASE WHEN sqlc.arg(fragment)::text = '' THEN 0
             WHEN lower(o.login) = sqlc.arg(text)::text THEN 3
             WHEN lower(o.login) LIKE sqlc.arg(fragment)::text || '%' THEN 2
             ELSE 1 END)::float8 AS score,
       count(*) OVER ()::integer AS total
FROM orgs o, LATERAL hagane_authorize_org(o.login) a
WHERE o.deleted_at IS NULL
  AND 'org.read' = ANY(a.effective)
  AND (sqlc.arg(fragment)::text = ''
    OR lower(o.login) LIKE '%' || sqlc.arg(fragment)::text || '%'
    OR lower(o.name) LIKE '%' || sqlc.arg(fragment)::text || '%')
ORDER BY
  CASE WHEN sqlc.arg(sort)::text = 'best-match' THEN
    CASE WHEN lower(o.login) = sqlc.arg(text)::text THEN 3
         WHEN lower(o.login) LIKE sqlc.arg(fragment)::text || '%' THEN 2
         ELSE 1 END END DESC,
  CASE WHEN sqlc.arg(sort)::text = 'login' AND sqlc.arg(descending)::boolean THEN lower(o.login) END DESC,
  lower(o.login)
LIMIT sqlc.arg(lim) OFFSET sqlc.arg(off);

-- name: IssueHitsByID :many
-- The issues and pull requests of a search's page.
SELECT i.id, o.login AS owner, r.name AS repo, i.number, i.kind, i.title, i.state, i.state_reason, i.author_id,
       i.comments, i.created_at, i.updated_at, i.closed_at,
       (p.merged_at IS NOT NULL)::boolean AS merged, coalesce(p.draft, false)::boolean AS draft
FROM issues i
JOIN repos r ON r.id = i.repo_id AND r.deleted_at IS NULL
JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
LEFT JOIN pulls p ON p.issue_id = i.id
WHERE i.id = ANY(sqlc.arg(ids)::uuid[]) AND i.deleted_at IS NULL
  AND (i.kind = 'issue' OR p.issue_id IS NOT NULL);

-- name: OrgsByID :many
-- The orgs of a search's page, as getOrganization gives them.
SELECT o.id, o.login, o.name, o.created_at, a.effective::text[] AS effective,
       coalesce((SELECT hash FROM avatars WHERE org_id = o.id), '')::text AS avatar_hash
FROM orgs o, LATERAL hagane_authorize_org(o.login) a
WHERE o.id = ANY(sqlc.arg(ids)::uuid[]) AND o.deleted_at IS NULL AND 'org.read' = ANY(a.effective);
