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
-- match in all. See hagane_search_issues for why it isn't a query here.
SELECT s.id::uuid AS id, s.score::float8 AS score, s.total::integer AS total FROM hagane_search_issues(sqlc.arg(text)::text, sqlc.arg(kind)::text, sqlc.arg(state)::text,
  sqlc.narg(merged)::boolean, sqlc.narg(draft)::boolean, sqlc.arg(repos)::text[], sqlc.arg(orgs)::text[],
  sqlc.narg(author_id)::uuid, sqlc.narg(assignee_id)::uuid, sqlc.arg(labels)::text[], sqlc.arg(sort)::text,
  sqlc.arg(descending)::boolean, sqlc.arg(off)::integer, sqlc.arg(lim)::integer) s;

-- name: SearchRepos :many
-- A page of the repos that match: words in the name, topics or
-- description, or a fragment of the name. An exact name ranks first, then
-- a name the text starts.
SELECT r.id,
       (CASE WHEN sqlc.arg(text)::text = '' THEN 0
             ELSE CASE WHEN lower(r.name) = lower(sqlc.arg(text)::text) THEN 3
                       WHEN lower(r.name) LIKE sqlc.arg(fragment)::text || '%' THEN 2
                       WHEN lower(r.name) LIKE '%' || sqlc.arg(fragment)::text || '%' THEN 1
                       ELSE 0 END
                  + ts_rank(hagane_repo_search(r.name, r.topics, r.description), websearch_to_tsquery('simple', sqlc.arg(text)::text)) END)::float8 AS score,
       count(*) OVER ()::integer AS total
FROM repos r JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
JOIN hagane_request_repos_perms(NULL) rp ON rp.repo_id = r.id
WHERE r.deleted_at IS NULL
  AND 'repo.metadata.read' = ANY(rp.perms)
  AND (sqlc.arg(text)::text = ''
    OR hagane_repo_search(r.name, r.topics, r.description) @@ websearch_to_tsquery('simple', sqlc.arg(text)::text)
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
    + ts_rank(hagane_repo_search(r.name, r.topics, r.description), websearch_to_tsquery('simple', sqlc.arg(text)::text)) END DESC,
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

-- name: CodeSearchRepos :many
-- The repos a code search fans out over: those whose code the request may
-- read, of the repos and orgs named (any, when none is), by owner and name.
SELECT r.*, o.login AS owner_login, o.gitdb_org, o.personal_principal_id AS owner_user
FROM repos r JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
WHERE r.deleted_at IS NULL
  AND 'repo.contents.read' = ANY(hagane_request_repo_perms(r.id))
  AND (cardinality(sqlc.arg(repos)::text[]) = 0 OR lower(o.login) || '/' || lower(r.name) = ANY(sqlc.arg(repos)::text[]))
  AND (cardinality(sqlc.arg(orgs)::text[]) = 0 OR lower(o.login) = ANY(sqlc.arg(orgs)::text[]))
ORDER BY lower(o.login), lower(r.name)
LIMIT sqlc.arg(lim);
