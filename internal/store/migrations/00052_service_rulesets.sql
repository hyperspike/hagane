-- +goose Up
-- The rulesets on a repo as they apply to Hagane's own service writes
-- (the forge account acting for no one), which no ruleset bypasses, with
-- the repo's name and default branch: for the policy hook, which checks
-- required_signatures on what Hagane writes, since only the written
-- commits (signed by gitdb) show whether it holds.
-- +goose StatementBegin
CREATE FUNCTION hagane_gitdb_service_rulesets(grid bigint)
RETURNS TABLE (id uuid, name text, level text, target text, enforcement text, ref_include text[], ref_exclude text[],
               repo_include text[], repo_exclude text[], rules jsonb, bypassed boolean, repo_name text, default_branch text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT x.id, x.name, x.level, x.target, x.enforcement, x.ref_include, x.ref_exclude, x.repo_include, x.repo_exclude, x.rules,
    false, r.name, r.default_branch
  FROM repos r, hagane_repo_rulesets(NULL, r.id) x
  WHERE r.gitdb_id = grid AND r.deleted_at IS NULL
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_gitdb_service_rulesets(bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_gitdb_service_rulesets(bigint) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_gitdb_service_rulesets(bigint);
