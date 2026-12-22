-- +goose Up
-- The required_workflows rule (S4 A8): a ruleset names workflows, each
-- {repository, path, ref} with the ref pinned to a sha or a tag. Every
-- push to a matching branch, and every pull request into one, runs each,
-- read from its own repository at that ref, whatever the target repo's
-- files say, with the target's trust. Its run's workflow is
-- OWNER/REPO/PATH@REF, which no file of the target can be, and a pull
-- request merges only once that run at its head has succeeded (statuses
-- aren't enough: the target's own workflow could post the same context).

-- A required workflow's repository, for the trigger worker: in the same
-- enterprise as repo rid, not deleted. Nothing when there's none.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_required_source(rid uuid, owner_ text, name_ text)
RETURNS TABLE (id uuid, gitdb_id bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT r.id, coalesce(r.gitdb_id, 0)::bigint FROM repos r JOIN orgs o ON o.id = r.org_id
    WHERE lower(o.login) = lower(owner_) AND lower(r.name) = lower(name_) AND r.deleted_at IS NULL
      AND r.enterprise_id = (SELECT t.enterprise_id FROM repos t WHERE t.id = rid);
END $$;

-- The latest run of each of workflows at sha in repo rid (push or pull
-- request), for merge checks: to anyone who can see the repo, as its
-- merge blockers are.
CREATE FUNCTION hagane_actions_required_state(rid uuid, sha_ text, workflows text[])
RETURNS TABLE (workflow text, status text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF cardinality(hagane_request_repo_perms(rid)) = 0 THEN
    RETURN;
  END IF;
  RETURN QUERY SELECT DISTINCT ON (w.workflow) w.workflow, w.status FROM workflow_runs w
    WHERE w.repo_id = rid AND w.sha = sha_ AND w.workflow = ANY(workflows) AND w.event IN ('push', 'pull_request')
    ORDER BY w.workflow, w.number DESC;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_actions_required_source(uuid, text, text), hagane_actions_required_state(uuid, text, text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_required_source(uuid, text, text), hagane_actions_required_state(uuid, text, text[]) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_actions_required_state(uuid, text, text[]);
DROP FUNCTION hagane_actions_required_source(uuid, text, text);
