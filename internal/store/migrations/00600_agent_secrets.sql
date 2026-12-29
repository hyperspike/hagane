-- +goose Up
-- Agent runs' secrets and variables (docs/design/agent-secrets.md). Until
-- now an agent-trust run got none (00058, 00066, 00125). Now the org's
-- Actions policy file may grant chosen ones by name: agent_secrets and
-- agent_variables, each narrowable to agents (by login), workflows (by
-- path) and environments. The trigger worker sets a run's grants as it
-- makes it, those whose workflow matches, as it sets agent_grants and
-- agent_oidc (00066). Agents and environments are checked here, as each
-- task is handed out. With no grant, an agent run still gets nothing.
--
-- A grant names a secret, not a scope: its value is whichever one the job
-- would get as a trusted run, the environment's over the repo's over the
-- org's. An environment's own are still only for its jobs, once their
-- deployment is approved, and a grant narrowed to environments holds only
-- for such a job.
--
-- And each task's delivered secrets, by name, are kept on it (secrets),
-- for the run's page, besides the audit record (actions.secrets.delivered).
ALTER TABLE workflow_runs ADD COLUMN agent_inputs jsonb NOT NULL DEFAULT '[]'
    CHECK (jsonb_typeof(agent_inputs) = 'array' AND jsonb_array_length(agent_inputs) <= 50),
  ADD CONSTRAINT workflow_runs_agent_inputs CHECK (trust = 'agent' OR agent_inputs = '[]');
COMMENT ON COLUMN workflow_runs.agent_inputs IS 'An agent run''s granted secrets and variables: [{kind, name, agents, environments}]';
ALTER TABLE job_tasks ADD COLUMN secrets text[] NOT NULL DEFAULT '{}' CHECK (cardinality(secrets) <= 1000);
COMMENT ON COLUMN job_tasks.secrets IS 'The names of the secrets the task was given';
GRANT SELECT (agent_inputs) ON workflow_runs TO hagane_app;
GRANT SELECT (secrets) ON job_tasks TO hagane_app;

-- +goose StatementBegin
-- Sets agent run run's granted secrets and variables, before it has jobs.
CREATE FUNCTION hagane_actions_run_agent_inputs(run bigint, inputs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i jsonb;
BEGIN
  PERFORM hagane_worker_only();
  IF EXISTS (SELECT 1 FROM workflow_jobs WHERE run_id = run) THEN
    RAISE EXCEPTION 'a run''s grants are set before its jobs' USING ERRCODE = 'check_violation';
  END IF;
  IF jsonb_typeof(inputs) IS DISTINCT FROM 'array' THEN
    RAISE EXCEPTION 'grants are an array' USING ERRCODE = 'check_violation';
  END IF;
  FOR i IN SELECT x FROM jsonb_array_elements(inputs) x LOOP
    IF jsonb_typeof(i) <> 'object' OR coalesce(i->>'kind', '') NOT IN ('secret', 'variable')
       OR coalesce(i->>'name', '') !~ '^[A-Z_][A-Z0-9_]{0,254}$' OR (i->>'name') ~ '^(GITHUB|GITEA|FORGEJO)_'
       OR jsonb_typeof(coalesce(i->'agents', '[]')) <> 'array' OR jsonb_typeof(coalesce(i->'environments', '[]')) <> 'array'
       OR EXISTS (SELECT 1 FROM jsonb_array_elements(coalesce(i->'agents', '[]') || coalesce(i->'environments', '[]')) v
                  WHERE jsonb_typeof(v) <> 'string' OR v #>> '{}' <> lower(v #>> '{}')) THEN
      RAISE EXCEPTION 'not a grant: %', i USING ERRCODE = 'check_violation';
    END IF;
  END LOOP;
  UPDATE workflow_runs SET agent_inputs = inputs WHERE id = run;
END $$;

-- The (kind, name) an agent run's job may be given: its run's grants for
-- its agent (the run's actor), and for its environment (its approved
-- deployment's), or for any.
CREATE FUNCTION hagane_actions_agent_granted(w workflow_runs, environment text)
RETURNS TABLE (kind text, name text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT DISTINCT i->>'kind', i->>'name' FROM jsonb_array_elements(w.agent_inputs) i
  WHERE w.trust = 'agent'
    AND (jsonb_array_length(coalesce(i->'agents', '[]')) = 0
         OR coalesce(i->'agents', '[]') ? lower((SELECT p.login FROM principals p WHERE p.id = w.actor_id)))
    AND (jsonb_array_length(coalesce(i->'environments', '[]')) = 0
         OR environment IS NOT NULL AND coalesce(i->'environments', '[]') ? lower(environment))
$$;

-- 00125's, with an agent run's job given what its run's grants name (and
-- nothing else).
CREATE OR REPLACE FUNCTION hagane_task_inputs(runner bigint, task bigint)
RETURNS TABLE (kind text, name text, value text, scope uuid, environment boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH t AS (
    SELECT r.id AS rid, r.org_id AS oid, d.environment_id AS eid, w AS run, d.environment AS ename
    FROM job_tasks x JOIN workflow_jobs j ON j.id = x.job_id
      JOIN workflow_runs w ON w.id = j.run_id JOIN repos r ON r.id = w.repo_id
      LEFT JOIN deployments d ON d.id = j.deployment_id AND d.state IN ('approved', 'running')
    WHERE x.id = task AND x.runner_id = runner AND (x.status = 'running' OR NOT x.log_sealed) AND w.trust IN ('trusted', 'default', 'agent')
      AND hagane_current_principal() IS NULL)
  SELECT DISTINCT ON (k, n) k, n, v, sc, env FROM (
    SELECT 'secret' AS k, s.name AS n, s.sealed AS v, coalesce(s.repo_id, s.org_id) AS sc,
           CASE WHEN s.repo_id IS NOT NULL THEN 1 ELSE 0 END AS rank, false AS env
      FROM actions_secrets s, t WHERE s.org_id = t.oid AND (s.repo_id IS NULL OR s.repo_id = t.rid)
    UNION ALL
    SELECT 'variable', v.name, v.value, coalesce(v.repo_id, v.org_id), CASE WHEN v.repo_id IS NOT NULL THEN 1 ELSE 0 END, false
      FROM actions_variables v, t WHERE v.org_id = t.oid AND (v.repo_id IS NULL OR v.repo_id = t.rid)
    UNION ALL
    SELECT i.kind, i.name, i.value, i.environment_id, 2, true
      FROM environment_inputs i, t WHERE i.environment_id = t.eid
  ) x, t
  WHERE (t.run).trust IN ('trusted', 'default')
     OR EXISTS (SELECT 1 FROM hagane_actions_agent_granted(t.run, t.ename) g WHERE g.kind = x.k AND g.name = x.n)
  ORDER BY k, n, rank DESC
$$;

-- 00109's, with an agent run's granted variables: those for its agent
-- and for any environment (expressions are the run's, not a deployment's).
CREATE OR REPLACE FUNCTION hagane_actions_run_vars(run bigint) RETURNS TABLE (name text, value text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT DISTINCT ON (v.name) v.name, v.value FROM workflow_runs w JOIN repos r ON r.id = w.repo_id
    JOIN actions_variables v ON v.org_id = r.org_id AND (v.repo_id IS NULL OR v.repo_id = r.id)
  WHERE w.id = run AND (w.trust IN ('trusted', 'default')
      OR EXISTS (SELECT 1 FROM hagane_actions_agent_granted(w, NULL) g WHERE g.kind = 'variable' AND g.name = v.name))
  ORDER BY v.name, v.repo_id IS NOT NULL DESC;
END $$;

-- 00058's, keeping the names on the task too.
CREATE OR REPLACE FUNCTION hagane_actions_delivered(runner bigint, task bigint, names text[], now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t job_tasks; j workflow_jobs; c credentials; tr text;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO t FROM job_tasks WHERE id = task AND runner_id = runner;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such task' USING ERRCODE = 'no_data_found';
  END IF;
  SELECT * INTO j FROM workflow_jobs WHERE id = t.job_id;
  SELECT * INTO c FROM credentials WHERE task_id = task;
  SELECT w.trust INTO tr FROM workflow_runs w WHERE w.id = j.run_id;
  UPDATE job_tasks SET secrets = (SELECT coalesce(array_agg(DISTINCT x ORDER BY x), '{}') FROM unnest(secrets || names) x)
  WHERE id = task;
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, credential_id, resource, detail)
  SELECT r.enterprise_id, r.org_id, now_at, 'actions.secrets.delivered', 'FetchTask', p.id, p.login, p.kind, c.id,
    'task:' || task, jsonb_build_object('secrets', to_jsonb(names), 'run_id', j.run_id, 'job', j.job_key, 'job_id', j.id,
      'attempt', t.attempt, 'runner_id', runner, 'trust', tr)
  FROM repos r LEFT JOIN principals p ON p.id = c.principal_id WHERE r.id = t.repo_id;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_actions_run_agent_inputs(bigint, jsonb), hagane_actions_agent_granted(workflow_runs, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_run_agent_inputs(bigint, jsonb) TO hagane_app;

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_actions_delivered(runner bigint, task bigint, names text[], now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t job_tasks; j workflow_jobs; c credentials;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO t FROM job_tasks WHERE id = task AND runner_id = runner;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such task' USING ERRCODE = 'no_data_found';
  END IF;
  SELECT * INTO j FROM workflow_jobs WHERE id = t.job_id;
  SELECT * INTO c FROM credentials WHERE task_id = task;
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, credential_id, resource, detail)
  SELECT r.enterprise_id, r.org_id, now_at, 'actions.secrets.delivered', 'FetchTask', p.id, p.login, p.kind, c.id,
    'task:' || task, jsonb_build_object('secrets', to_jsonb(names), 'run_id', j.run_id, 'job', j.job_key, 'job_id', j.id,
      'attempt', t.attempt, 'runner_id', runner)
  FROM repos r LEFT JOIN principals p ON p.id = c.principal_id WHERE r.id = t.repo_id;
END $$;

CREATE OR REPLACE FUNCTION hagane_actions_run_vars(run bigint) RETURNS TABLE (name text, value text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT DISTINCT ON (v.name) v.name, v.value FROM workflow_runs w JOIN repos r ON r.id = w.repo_id
    JOIN actions_variables v ON v.org_id = r.org_id AND (v.repo_id IS NULL OR v.repo_id = r.id)
  WHERE w.id = run AND w.trust IN ('trusted', 'default') ORDER BY v.name, v.repo_id IS NOT NULL DESC;
END $$;

CREATE OR REPLACE FUNCTION hagane_task_inputs(runner bigint, task bigint)
RETURNS TABLE (kind text, name text, value text, scope uuid, environment boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH t AS (
    SELECT r.id AS rid, r.org_id AS oid, d.environment_id AS eid FROM job_tasks x JOIN workflow_jobs j ON j.id = x.job_id
      JOIN workflow_runs w ON w.id = j.run_id JOIN repos r ON r.id = w.repo_id
      LEFT JOIN deployments d ON d.id = j.deployment_id AND d.state IN ('approved', 'running')
    WHERE x.id = task AND x.runner_id = runner AND (x.status = 'running' OR NOT x.log_sealed) AND w.trust IN ('trusted', 'default')
      AND hagane_current_principal() IS NULL)
  SELECT DISTINCT ON (k, n) k, n, v, sc, env FROM (
    SELECT 'secret' AS k, s.name AS n, s.sealed AS v, coalesce(s.repo_id, s.org_id) AS sc,
           CASE WHEN s.repo_id IS NOT NULL THEN 1 ELSE 0 END AS rank, false AS env
      FROM actions_secrets s, t WHERE s.org_id = t.oid AND (s.repo_id IS NULL OR s.repo_id = t.rid)
    UNION ALL
    SELECT 'variable', v.name, v.value, coalesce(v.repo_id, v.org_id), CASE WHEN v.repo_id IS NOT NULL THEN 1 ELSE 0 END, false
      FROM actions_variables v, t WHERE v.org_id = t.oid AND (v.repo_id IS NULL OR v.repo_id = t.rid)
    UNION ALL
    SELECT i.kind, i.name, i.value, i.environment_id, 2, true
      FROM environment_inputs i, t WHERE i.environment_id = t.eid
  ) x ORDER BY k, n, rank DESC
$$;
-- +goose StatementEnd
DROP FUNCTION hagane_actions_agent_granted(workflow_runs, text);
DROP FUNCTION hagane_actions_run_agent_inputs(bigint, jsonb);
ALTER TABLE job_tasks DROP COLUMN secrets;
ALTER TABLE workflow_runs DROP CONSTRAINT workflow_runs_agent_inputs, DROP COLUMN agent_inputs;
