-- +goose Up
-- An org's Actions policy repo (S4 A8): what loosens Actions' defaults for
-- the org's repos (agent write tokens, agent OIDC, first_time fork
-- approval) counts only from its .hagane/actions-policy.yml on its default
-- branch, and only while that branch is protected (a pull_request rule
-- with approvals and code owner review, and CODEOWNERS owning the file).
-- So loosening goes through a reviewed pull request, as a GitLab security
-- policy project's does; workflow_policy rulesets can only tighten.
ALTER TABLE orgs ADD COLUMN actions_policy_repo uuid REFERENCES repos(id) ON DELETE SET NULL;

-- Sets org oid's policy repo (NULL for none): one of its own repos. true
-- when set; false when rid isn't the org's; NULL when the caller may not.
-- +goose StatementBegin
CREATE FUNCTION hagane_org_policy_repo_set(oid uuid, rid uuid) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT 'org.rulesets.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), oid)) THEN
    RETURN NULL;
  END IF;
  IF rid IS NOT NULL AND NOT EXISTS (SELECT 1 FROM repos r WHERE r.id = rid AND r.org_id = oid AND r.deleted_at IS NULL) THEN
    RETURN false;
  END IF;
  UPDATE orgs SET actions_policy_repo = rid WHERE id = oid;
  RETURN true;
END $$;

-- Repo rid's org's policy repo, for the trigger worker. Nothing when the
-- org has none.
CREATE FUNCTION hagane_actions_policy_repo(rid uuid)
RETURNS TABLE (id uuid, gitdb_id bigint, name text, default_branch text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT p.id, coalesce(p.gitdb_id, 0)::bigint, p.name, p.default_branch
    FROM repos t JOIN orgs o ON o.id = t.org_id JOIN repos p ON p.id = o.actions_policy_repo AND p.deleted_at IS NULL
    WHERE t.id = rid;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_org_policy_repo_set(uuid, uuid), hagane_actions_policy_repo(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_policy_repo_set(uuid, uuid), hagane_actions_policy_repo(uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_actions_policy_repo(uuid);
DROP FUNCTION hagane_org_policy_repo_set(uuid, uuid);
ALTER TABLE orgs DROP COLUMN actions_policy_repo;
