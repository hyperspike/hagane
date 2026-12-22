-- +goose Up
-- Repo search as issue search is (00080): RLS on repos runs the permission
-- function once a row, and text matching (@@, LIKE) isn't leakproof, so
-- no index is used before it. hagane_search_repos works out the repos the
-- request may see once (hagane_request_repos_perms: repo.metadata.read,
-- as RLS asks), then matches and ranks only those. The server reads the
-- page's rows under RLS again (ReposByID).
-- +goose StatementBegin
CREATE FUNCTION hagane_search_repos(text_ text, fragment_ text, orgs_ text[], topics_ text[], visibility_ text,
  archived_ boolean, sort_ text, descending_ boolean, off_ integer, lim_ integer)
RETURNS TABLE (id uuid, score float8, total integer)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ids uuid[];
BEGIN
  SELECT coalesce(array_agg(rp.repo_id), '{}') INTO ids
  FROM hagane_request_repos_perms(NULL) rp
  WHERE 'repo.metadata.read' = ANY(rp.perms);
  IF cardinality(ids) = 0 THEN
    RETURN;
  END IF;
  RETURN QUERY
  WITH q AS MATERIALIZED (SELECT websearch_to_tsquery('simple', text_) AS tsq),
  hits AS (
    SELECT r.id, r.updated_at, lower(o.login) || '/' || lower(r.name) AS full_name,
           (CASE WHEN text_ = '' THEN 0
                 ELSE CASE WHEN lower(r.name) = lower(text_) THEN 3
                           WHEN lower(r.name) LIKE fragment_ || '%' THEN 2
                           WHEN lower(r.name) LIKE '%' || fragment_ || '%' THEN 1
                           ELSE 0 END
                      + ts_rank(hagane_repo_search(r.name, r.topics, r.description), (SELECT tsq FROM q)) END)::float8 AS score
    FROM repos r JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
    WHERE r.id = ANY(ids) AND r.deleted_at IS NULL
      AND (text_ = ''
        OR hagane_repo_search(r.name, r.topics, r.description) @@ (SELECT tsq FROM q)
        OR lower(r.name) LIKE '%' || fragment_ || '%')
      AND (cardinality(orgs_) = 0 OR lower(o.login) = ANY(orgs_))
      AND r.topics @> topics_
      AND (visibility_ = '' OR r.visibility = visibility_)
      AND (archived_ IS NULL OR r.archived = archived_)
  )
  SELECT h.id, h.score, (count(*) OVER ())::integer
  FROM hits h
  ORDER BY
    CASE WHEN sort_ = 'best-match' THEN h.score END DESC,
    CASE WHEN sort_ = 'updated' AND descending_ THEN h.updated_at END DESC,
    CASE WHEN sort_ = 'updated' AND NOT descending_ THEN h.updated_at END ASC,
    CASE WHEN sort_ = 'name' AND descending_ THEN h.full_name END DESC,
    h.full_name
  LIMIT lim_ OFFSET off_;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_search_repos(text, text, text[], text[], text, boolean, text, boolean, integer, integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_search_repos(text, text, text[], text[], text, boolean, text, boolean, integer, integer) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_search_repos(text, text, text[], text[], text, boolean, text, boolean, integer, integer);
