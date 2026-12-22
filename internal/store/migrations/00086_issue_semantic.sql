-- +goose Up
-- Semantic issue search (docs/design/search.md, P4).
--
-- hagane_search_issues takes only_: with it, of those ids, the issues the
-- request may read and the filters match, and no others. The matches
-- semantic search finds go through it, so they meet the same filters and
-- permissions as text matches.
DROP FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer);
-- +goose StatementBegin
CREATE FUNCTION hagane_search_issues(text_ text, kind_ text, state_ text, merged_ boolean, draft_ boolean,
  repos_ text[], orgs_ text[], author_ uuid, assignee_ uuid, labels_ text[], sort_ text, descending_ boolean,
  off_ integer, lim_ integer, only_ uuid[])
RETURNS TABLE (id uuid, score float8, total integer)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ids uuid[];
  pull_ids uuid[];
BEGIN
  SELECT coalesce(array_agg(r.id), '{}'), coalesce(array_agg(r.id) FILTER (WHERE 'repo.pulls.read' = ANY(rp.perms)), '{}')
  INTO ids, pull_ids
  FROM repos r JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
  JOIN hagane_request_repos_perms(NULL) rp ON rp.repo_id = r.id
  WHERE r.deleted_at IS NULL AND 'repo.issues.read' = ANY(rp.perms)
    AND (cardinality(repos_) = 0 OR lower(o.login) || '/' || lower(r.name) = ANY(repos_))
    AND (cardinality(orgs_) = 0 OR lower(o.login) = ANY(orgs_));
  IF cardinality(ids) = 0 THEN
    RETURN;
  END IF;
  RETURN QUERY EXECUTE $q$
  WITH q AS MATERIALIZED (SELECT websearch_to_tsquery('simple', $1) AS tsq),
  matched AS (
    SELECT i.id FROM issues i
    WHERE $1 = '' AND $15 IS NULL AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
    UNION
    SELECT i.id FROM issues i
    WHERE $1 = '' AND $15 IS NOT NULL AND i.id = ANY($15) AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
    UNION
    SELECT i.id FROM issues i
    WHERE $1 <> '' AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
      AND hagane_issue_search(i.title, i.body) @@ websearch_to_tsquery('simple', $1)
    UNION
    SELECT c.issue_id FROM issue_comments c
    WHERE $1 <> '' AND c.deleted_at IS NULL AND c.repo_id = ANY($13)
      AND hagane_comment_search(c.body) @@ websearch_to_tsquery('simple', $1)
  ),
  hits AS (
    SELECT i.id, i.number, i.created_at, i.updated_at, i.comments, lower(o.login) AS owner, lower(r.name) AS name,
           CASE WHEN $1 = '' THEN 0 ELSE ts_rank(hagane_issue_search(i.title, i.body), (SELECT tsq FROM q)) END::float8 AS score
    FROM matched m
    JOIN issues i ON i.id = m.id AND i.deleted_at IS NULL AND i.repo_id = ANY($13) AND ($15 IS NULL OR i.id = ANY($15))
    JOIN repos r ON r.id = i.repo_id
    JOIN orgs o ON o.id = r.org_id
    LEFT JOIN pulls p ON p.issue_id = i.id
    WHERE (i.kind = 'issue' OR (i.repo_id = ANY($14) AND p.issue_id IS NOT NULL))
      AND ($2 = '' OR i.kind = $2)
      AND ($3 = '' OR i.state = $3)
      AND ($4 IS NULL OR (p.merged_at IS NOT NULL) = $4)
      AND ($5 IS NULL OR p.draft = $5)
      AND ($6 IS NULL OR i.author_id = $6)
      AND ($7 IS NULL OR EXISTS (SELECT 1 FROM issue_assignees a WHERE a.issue_id = i.id AND a.principal_id = $7))
      AND (cardinality($8) = 0 OR (
        SELECT count(DISTINCT lower(l.name)) FROM issue_labels il JOIN labels l ON l.id = il.label_id
        WHERE il.issue_id = i.id AND lower(l.name) = ANY($8)) = cardinality($8))
  )
  SELECT h.id, h.score, (count(*) OVER ())::integer
  FROM hits h
  ORDER BY
    CASE WHEN $9 = 'best-match' THEN h.score END DESC,
    CASE WHEN $9 = 'created' AND $10 THEN h.created_at END DESC,
    CASE WHEN $9 = 'created' AND NOT $10 THEN h.created_at END ASC,
    CASE WHEN $9 = 'updated' AND $10 THEN h.updated_at END DESC,
    CASE WHEN $9 = 'updated' AND NOT $10 THEN h.updated_at END ASC,
    CASE WHEN $9 = 'comments' AND $10 THEN h.comments END DESC,
    CASE WHEN $9 = 'comments' AND NOT $10 THEN h.comments END ASC,
    h.created_at DESC, h.number DESC, h.owner, h.name
  LIMIT $12 OFFSET $11
  $q$ USING text_, kind_, state_, merged_, draft_, author_, assignee_, labels_, sort_, descending_, off_, lim_, ids, pull_ids, only_;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[]) TO hagane_app;

-- The issue embedder reads issues changed since its cursor, by
-- (updated_at, id), deleted ones too (to drop their embeddings), up to
-- until_at: a write whose transaction commits after a later one's isn't
-- skipped, as long as it commits within the lag the embedder leaves.
CREATE INDEX issues_updated_id ON issues (updated_at, id);
-- +goose StatementBegin
CREATE FUNCTION hagane_issues_changed(after_at timestamptz, after_id uuid, until_at timestamptz, lim_ integer)
RETURNS TABLE (id uuid, repo_id uuid, pull boolean, title text, body text, deleted boolean, updated_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  SELECT i.id, i.repo_id, i.kind = 'pull', i.title, i.body,
         i.deleted_at IS NOT NULL OR r.id IS NULL OR r.deleted_at IS NOT NULL, i.updated_at
  FROM issues i LEFT JOIN repos r ON r.id = i.repo_id
  WHERE (i.updated_at, i.id) > (after_at, after_id) AND i.updated_at < until_at
  ORDER BY i.updated_at, i.id
  LIMIT lim_;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_issues_changed(timestamptz, uuid, timestamptz, integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_issues_changed(timestamptz, uuid, timestamptz, integer) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_issues_changed(timestamptz, uuid, timestamptz, integer);
DROP INDEX issues_updated_id;
DROP FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[]);
-- +goose StatementBegin
CREATE FUNCTION hagane_search_issues(text_ text, kind_ text, state_ text, merged_ boolean, draft_ boolean,
  repos_ text[], orgs_ text[], author_ uuid, assignee_ uuid, labels_ text[], sort_ text, descending_ boolean,
  off_ integer, lim_ integer)
RETURNS TABLE (id uuid, score float8, total integer)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ids uuid[];
  pull_ids uuid[];
BEGIN
  SELECT coalesce(array_agg(r.id), '{}'), coalesce(array_agg(r.id) FILTER (WHERE 'repo.pulls.read' = ANY(rp.perms)), '{}')
  INTO ids, pull_ids
  FROM repos r JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
  JOIN hagane_request_repos_perms(NULL) rp ON rp.repo_id = r.id
  WHERE r.deleted_at IS NULL AND 'repo.issues.read' = ANY(rp.perms)
    AND (cardinality(repos_) = 0 OR lower(o.login) || '/' || lower(r.name) = ANY(repos_))
    AND (cardinality(orgs_) = 0 OR lower(o.login) = ANY(orgs_));
  IF cardinality(ids) = 0 THEN
    RETURN;
  END IF;
  RETURN QUERY EXECUTE $q$
  WITH q AS MATERIALIZED (SELECT websearch_to_tsquery('simple', $1) AS tsq),
  matched AS (
    SELECT i.id FROM issues i
    WHERE $1 = '' AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
    UNION
    SELECT i.id FROM issues i
    WHERE $1 <> '' AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
      AND hagane_issue_search(i.title, i.body) @@ websearch_to_tsquery('simple', $1)
    UNION
    SELECT c.issue_id FROM issue_comments c
    WHERE $1 <> '' AND c.deleted_at IS NULL AND c.repo_id = ANY($13)
      AND hagane_comment_search(c.body) @@ websearch_to_tsquery('simple', $1)
  ),
  hits AS (
    SELECT i.id, i.number, i.created_at, i.updated_at, i.comments, lower(o.login) AS owner, lower(r.name) AS name,
           CASE WHEN $1 = '' THEN 0 ELSE ts_rank(hagane_issue_search(i.title, i.body), (SELECT tsq FROM q)) END::float8 AS score
    FROM matched m
    JOIN issues i ON i.id = m.id AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
    JOIN repos r ON r.id = i.repo_id
    JOIN orgs o ON o.id = r.org_id
    LEFT JOIN pulls p ON p.issue_id = i.id
    WHERE (i.kind = 'issue' OR (i.repo_id = ANY($14) AND p.issue_id IS NOT NULL))
      AND ($2 = '' OR i.kind = $2)
      AND ($3 = '' OR i.state = $3)
      AND ($4 IS NULL OR (p.merged_at IS NOT NULL) = $4)
      AND ($5 IS NULL OR p.draft = $5)
      AND ($6 IS NULL OR i.author_id = $6)
      AND ($7 IS NULL OR EXISTS (SELECT 1 FROM issue_assignees a WHERE a.issue_id = i.id AND a.principal_id = $7))
      AND (cardinality($8) = 0 OR (
        SELECT count(DISTINCT lower(l.name)) FROM issue_labels il JOIN labels l ON l.id = il.label_id
        WHERE il.issue_id = i.id AND lower(l.name) = ANY($8)) = cardinality($8))
  )
  SELECT h.id, h.score, (count(*) OVER ())::integer
  FROM hits h
  ORDER BY
    CASE WHEN $9 = 'best-match' THEN h.score END DESC,
    CASE WHEN $9 = 'created' AND $10 THEN h.created_at END DESC,
    CASE WHEN $9 = 'created' AND NOT $10 THEN h.created_at END ASC,
    CASE WHEN $9 = 'updated' AND $10 THEN h.updated_at END DESC,
    CASE WHEN $9 = 'updated' AND NOT $10 THEN h.updated_at END ASC,
    CASE WHEN $9 = 'comments' AND $10 THEN h.comments END DESC,
    CASE WHEN $9 = 'comments' AND NOT $10 THEN h.comments END ASC,
    h.created_at DESC, h.number DESC, h.owner, h.name
  LIMIT $12 OFFSET $11
  $q$ USING text_, kind_, state_, merged_, draft_, author_, assignee_, labels_, sort_, descending_, off_, lim_, ids, pull_ids;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer) TO hagane_app;
