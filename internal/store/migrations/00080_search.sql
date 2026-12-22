-- +goose Up
-- Forge-wide search (docs/design/search.md): issues and pull requests,
-- repos and orgs, across everything the caller can read. Postgres answers
-- it for now: these are its text indexes. Issues already have one
-- (issues_search, 00036); comments, repos and orgs get theirs here.
-- Visibility is RLS's, or (hagane_search_issues) the same permission
-- function's, applied once per repo: search adds no rules of its own.

-- pg_trgm is a trusted extension, so the migration role can create it.
CREATE EXTENSION IF NOT EXISTS pg_trgm;

-- An issue matches its comments' words too.
-- +goose StatementBegin
CREATE FUNCTION hagane_comment_search(body text) RETURNS tsvector
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
  SELECT to_tsvector('simple'::regconfig, left(body, 20000))
$$;
-- +goose StatementEnd
CREATE INDEX issue_comments_search ON issue_comments USING gin (hagane_comment_search(body)) WHERE deleted_at IS NULL;

-- A repo's name (whole, and split at - _ . so "web-site" matches "site"),
-- its topics, then its description.
-- +goose StatementBegin
CREATE FUNCTION hagane_repo_search(name text, topics text[], description text) RETURNS tsvector
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
  SELECT setweight(to_tsvector('simple'::regconfig, name || ' ' || regexp_replace(name, '[-_.]+', ' ', 'g')), 'A')
      || setweight(to_tsvector('simple'::regconfig, array_to_string(topics, ' ')), 'B')
      || setweight(to_tsvector('simple'::regconfig, left(description, 2000)), 'C')
$$;
-- +goose StatementEnd
CREATE INDEX repos_search ON repos USING gin (hagane_repo_search(name, topics, description)) WHERE deleted_at IS NULL;
-- Fragments of a name: "widg" finds widgets.
CREATE INDEX repos_name_trgm ON repos USING gin (lower(name) gin_trgm_ops) WHERE deleted_at IS NULL;
CREATE INDEX repos_topics ON repos USING gin (topics) WHERE deleted_at IS NULL;

CREATE INDEX orgs_login_trgm ON orgs USING gin (lower(login) gin_trgm_ops) WHERE deleted_at IS NULL;
CREATE INDEX orgs_name_trgm ON orgs USING gin (lower(name) gin_trgm_ops) WHERE deleted_at IS NULL;

-- The issues and pull requests a search finds, a page of their ids, with
-- each one's score and how many match in all. RLS can't serve this: text
-- matching (@@) isn't leakproof, so under RLS no text index is used and
-- the permission function runs on every row of every repo. This works out
-- the repos the request may read once (hagane_request_repos_perms, as RLS
-- does: repo.issues.read, and repo.pulls.read for pull requests), then
-- searches only those, by the indexes. It's planned on each call with
-- those repos in hand (EXECUTE): planned without them, Postgres guesses a
-- handful of repos and searches the text index once per repo. The server
-- reads the page's rows under RLS again (IssueHitsByID).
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

-- +goose Down
DROP FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer);
DROP INDEX orgs_name_trgm;
DROP INDEX orgs_login_trgm;
DROP INDEX repos_topics;
DROP INDEX repos_name_trgm;
DROP INDEX repos_search;
DROP FUNCTION hagane_repo_search(text, text[], text);
DROP INDEX issue_comments_search;
DROP FUNCTION hagane_comment_search(text);
-- pg_trgm stays: dropping an extension other things may use is not this
-- migration's to do.
