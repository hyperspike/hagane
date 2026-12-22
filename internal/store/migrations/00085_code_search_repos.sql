-- +goose Up
-- The repos a code search covers (searchCode, searchCodeSemantic): those
-- whose code the request may read (repo.contents.read), of the repos and
-- orgs named (any, when none is), by owner and name. As hagane_search_repos
-- (00083): the permission set once, where RLS on repos would check every
-- row. A text search covers every such repo, so this may list thousands.
-- +goose StatementBegin
CREATE FUNCTION hagane_code_search_repos(repos_ text[], orgs_ text[], lim_ integer) RETURNS SETOF repos
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT r.*
  FROM hagane_request_repos_perms(NULL) rp
  JOIN repos r ON r.id = rp.repo_id AND r.deleted_at IS NULL
  JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
  WHERE 'repo.contents.read' = ANY(rp.perms)
    AND (cardinality(repos_) = 0 OR lower(o.login) || '/' || lower(r.name) = ANY(repos_))
    AND (cardinality(orgs_) = 0 OR lower(o.login) = ANY(orgs_))
  ORDER BY lower(o.login), lower(r.name)
  LIMIT lim_
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_code_search_repos(text[], text[], integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_code_search_repos(text[], text[], integer) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_code_search_repos(text[], text[], integer);
