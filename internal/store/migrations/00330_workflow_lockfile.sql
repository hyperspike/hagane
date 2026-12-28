-- +goose Up
-- Workflow lockfiles (docs/design/workflow-lockfiles.md): the
-- workflow_lockfile rule is GitHub's Require lockfile policy. Its rules
-- live in rulesets.rules like any other's, so only its evaluate mode needs
-- the database: a run an evaluate-mode rule would have stopped is
-- recorded, as ruleset.evaluated, as other rules' would-be refusals are.

-- Records that ruleset rs, in evaluate mode, would have stopped run's
-- workflow, and why. The run's actor is the record's.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_lockfile_evaluated(run bigint, rs uuid, workflow_ text, why text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; r repos; pr principals;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO w FROM workflow_runs WHERE id = run;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such run' USING ERRCODE = 'no_data_found';
  END IF;
  SELECT * INTO r FROM repos WHERE id = w.repo_id;
  SELECT * INTO pr FROM principals WHERE id = w.actor_id;
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, resource, detail)
  VALUES (r.enterprise_id, r.org_id, now_at, 'ruleset.evaluated', 'workflow_run', pr.id, coalesce(pr.login, ''), coalesce(pr.kind, ''),
    'repo:' || r.id, jsonb_build_object('ruleset', rs, 'op', 'run', 'ref', w.ref, 'rule', 'workflow_lockfile', 'run_id', w.id,
      'run_number', w.number, 'workflow', workflow_, 'why', left(why, 1024)));
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_actions_lockfile_evaluated(bigint, uuid, text, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_lockfile_evaluated(bigint, uuid, text, text, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_actions_lockfile_evaluated(bigint, uuid, text, text, timestamptz);
