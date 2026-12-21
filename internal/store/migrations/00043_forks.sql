-- +goose Up
-- Forks. A fork is a repo with fork_of, its source, and fork_root, the
-- network's first repo; gitdb keeps the network's objects in one pool.
-- A pull request may take its head from another repo of the base's
-- network (head_repo_id): Hagane mirrors that head into the base as
-- refs/pull/N/head, where compare, review and merge read it.
ALTER TABLE repos
  ADD COLUMN fork_of uuid REFERENCES repos(id) ON DELETE SET NULL,
  ADD COLUMN fork_root uuid REFERENCES repos(id) ON DELETE SET NULL;
CREATE INDEX repos_fork_of ON repos (fork_of) WHERE fork_of IS NOT NULL;

-- cross_repo stays true if the head's repo goes, so the pull request
-- doesn't become one from a branch of the base.
ALTER TABLE pulls
  ADD COLUMN head_repo_id uuid REFERENCES repos(id) ON DELETE SET NULL,
  ADD COLUMN cross_repo boolean NOT NULL DEFAULT false,
  ADD CONSTRAINT pulls_head_repo CHECK (head_repo_id IS NULL OR cross_repo);
-- +goose StatementBegin
DO $$
DECLARE c text;
BEGIN
  SELECT conname INTO c FROM pg_constraint
  WHERE conrelid = 'pulls'::regclass AND contype = 'c' AND pg_get_constraintdef(oid) LIKE '%head_ref <> base_ref%';
  EXECUTE format('ALTER TABLE pulls DROP CONSTRAINT %I', c);
END $$;
-- +goose StatementEnd
ALTER TABLE pulls ADD CONSTRAINT pulls_distinct_refs CHECK (cross_repo OR head_ref <> base_ref);

-- Renaming a branch takes open pull requests with it: those based on it
-- in rid, and those whose head it is, in rid or from rid into another repo.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_rename_pull_refs(rid uuid, old_name text, new_name text) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE pulls p SET
    base_ref = CASE WHEN p.repo_id = rid AND p.base_ref = old_name THEN new_name ELSE p.base_ref END,
    head_ref = CASE WHEN p.head_ref = old_name AND rid = CASE WHEN p.cross_repo THEN p.head_repo_id ELSE p.repo_id END
               THEN new_name ELSE p.head_ref END
  FROM issues i
  WHERE i.id = p.issue_id AND i.state = 'open'
    AND ((p.repo_id = rid AND p.base_ref = old_name)
      OR (p.head_ref = old_name AND rid = CASE WHEN p.cross_repo THEN p.head_repo_id ELSE p.repo_id END))
    AND 'repo.branches.write' = ANY(hagane_request_repo_perms(rid))
$$;

-- The repos pull requests come from, for those who can read the pull
-- requests: a private fork's name shows on its pull request.
CREATE FUNCTION hagane_pull_head_repos(ids uuid[])
RETURNS TABLE (issue_id uuid, repo_id uuid, owner_login text, name text, gitdb_id bigint, default_branch text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.issue_id, r.id, o.login, r.name, r.gitdb_id, r.default_branch
  FROM pulls p JOIN repos r ON r.id = p.head_repo_id JOIN orgs o ON o.id = r.org_id
  WHERE p.issue_id = ANY(ids) AND r.deleted_at IS NULL
    AND 'repo.pulls.read' = ANY(hagane_request_repo_perms(p.repo_id))
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_pull_head_repos(uuid[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_pull_head_repos(uuid[]) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_pull_head_repos(uuid[]);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_rename_pull_refs(rid uuid, old_name text, new_name text) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE pulls p SET base_ref = CASE WHEN p.base_ref = old_name THEN new_name ELSE p.base_ref END,
    head_ref = CASE WHEN p.head_ref = old_name THEN new_name ELSE p.head_ref END
  FROM issues i
  WHERE i.id = p.issue_id AND i.state = 'open' AND p.repo_id = rid
    AND (p.base_ref = old_name OR p.head_ref = old_name)
    AND 'repo.branches.write' = ANY(hagane_request_repo_perms(rid))
$$;
-- +goose StatementEnd
DELETE FROM pulls WHERE cross_repo;
ALTER TABLE pulls DROP CONSTRAINT pulls_distinct_refs;
ALTER TABLE pulls ADD CHECK (head_ref <> base_ref);
ALTER TABLE pulls DROP CONSTRAINT pulls_head_repo, DROP COLUMN cross_repo, DROP COLUMN head_repo_id;
DROP INDEX repos_fork_of;
ALTER TABLE repos DROP COLUMN fork_root, DROP COLUMN fork_of;
