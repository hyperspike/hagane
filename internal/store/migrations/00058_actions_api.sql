-- +goose Up
-- Actions A4: secrets and variables; runs, jobs and logs through the API;
-- rerun and cancel.
--
-- Secrets and variables belong to an org (every repo's) or a repo, which
-- overrides its org by name. Secrets are sealed by the server (AAD: the
-- scope and the name), write-only through the API, and unsealed only as a
-- task is handed out, for a trusted run (trust trusted or default); the
-- delivery is audited, by name. Variables are plain, and also only for
-- trusted runs. Names follow GitHub's rules, uppercased, and none may
-- start GITHUB_, GITEA_ or FORGEJO_.

CREATE TABLE actions_secrets (
  enterprise_id uuid NOT NULL,
  org_id        uuid NOT NULL,
  repo_id       uuid REFERENCES repos ON DELETE CASCADE,
  name          text NOT NULL CHECK (name ~ '^[A-Z_][A-Z0-9_]{0,254}$' AND name !~ '^(GITHUB|GITEA|FORGEJO)_'),
  sealed        text NOT NULL,
  created_at    timestamptz NOT NULL,
  updated_at    timestamptz NOT NULL,
  updated_by    uuid REFERENCES principals ON DELETE SET NULL,
  FOREIGN KEY (org_id, enterprise_id) REFERENCES orgs (id, enterprise_id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX actions_secrets_org ON actions_secrets (org_id, name) WHERE repo_id IS NULL;
CREATE UNIQUE INDEX actions_secrets_repo ON actions_secrets (repo_id, name) WHERE repo_id IS NOT NULL;

CREATE TABLE actions_variables (
  enterprise_id uuid NOT NULL,
  org_id        uuid NOT NULL,
  repo_id       uuid REFERENCES repos ON DELETE CASCADE,
  name          text NOT NULL CHECK (name ~ '^[A-Z_][A-Z0-9_]{0,254}$' AND name !~ '^(GITHUB|GITEA|FORGEJO)_'),
  value         text NOT NULL CHECK (octet_length(value) <= 49152),
  created_at    timestamptz NOT NULL,
  updated_at    timestamptz NOT NULL,
  updated_by    uuid REFERENCES principals ON DELETE SET NULL,
  FOREIGN KEY (org_id, enterprise_id) REFERENCES orgs (id, enterprise_id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX actions_variables_org ON actions_variables (org_id, name) WHERE repo_id IS NULL;
CREATE UNIQUE INDEX actions_variables_repo ON actions_variables (repo_id, name) WHERE repo_id IS NOT NULL;

-- Listing goes through RLS: who may write a scope's secrets sees their
-- names, and its variables.
ALTER TABLE actions_secrets ENABLE ROW LEVEL SECURITY;
ALTER TABLE actions_variables ENABLE ROW LEVEL SECURITY;
CREATE POLICY actions_secrets_read ON actions_secrets FOR SELECT TO hagane_app USING (
  CASE WHEN repo_id IS NOT NULL THEN 'repo.secrets.write' = ANY(hagane_request_repo_perms(repo_id))
       ELSE 'org.secrets.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), org_id)) END);
CREATE POLICY actions_variables_read ON actions_variables FOR SELECT TO hagane_app USING (
  CASE WHEN repo_id IS NOT NULL THEN 'repo.secrets.write' = ANY(hagane_request_repo_perms(repo_id))
       ELSE 'org.secrets.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), org_id)) END);
GRANT SELECT ON actions_secrets, actions_variables TO hagane_app;

-- May the caller write the scope's secrets (oid alone: the org's)?
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_scope_ok(oid uuid, rid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN rid IS NOT NULL
    THEN 'repo.secrets.write' = ANY(hagane_request_repo_perms(rid)) AND EXISTS (SELECT 1 FROM repos r WHERE r.id = rid AND r.org_id = oid)
    ELSE 'org.secrets.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), oid)) END
$$;

-- Sets a secret (kind secret: value is sealed) or variable; true when it
-- was made, false when replaced, NULL when the caller may not.
CREATE FUNCTION hagane_actions_put(kind text, oid uuid, rid uuid, name_ text, value_ text, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE eid uuid; made boolean;
BEGIN
  IF NOT hagane_actions_scope_ok(oid, rid) THEN
    RETURN NULL;
  END IF;
  SELECT enterprise_id INTO eid FROM orgs WHERE id = oid;
  IF kind = 'secret' THEN
    UPDATE actions_secrets SET sealed = value_, updated_at = now_at, updated_by = hagane_current_principal()
    WHERE org_id = oid AND repo_id IS NOT DISTINCT FROM rid AND name = name_;
    made := NOT FOUND;
    IF made THEN
      INSERT INTO actions_secrets (enterprise_id, org_id, repo_id, name, sealed, created_at, updated_at, updated_by)
      VALUES (eid, oid, rid, name_, value_, now_at, now_at, hagane_current_principal());
    END IF;
  ELSE
    UPDATE actions_variables SET value = value_, updated_at = now_at, updated_by = hagane_current_principal()
    WHERE org_id = oid AND repo_id IS NOT DISTINCT FROM rid AND name = name_;
    made := NOT FOUND;
    IF made THEN
      INSERT INTO actions_variables (enterprise_id, org_id, repo_id, name, value, created_at, updated_at, updated_by)
      VALUES (eid, oid, rid, name_, value_, now_at, now_at, hagane_current_principal());
    END IF;
  END IF;
  RETURN made;
END $$;

-- Removes one; false when there's none, NULL when the caller may not.
CREATE FUNCTION hagane_actions_delete(kind text, oid uuid, rid uuid, name_ text) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_actions_scope_ok(oid, rid) THEN
    RETURN NULL;
  END IF;
  IF kind = 'secret' THEN
    DELETE FROM actions_secrets WHERE org_id = oid AND repo_id IS NOT DISTINCT FROM rid AND name = name_;
  ELSE
    DELETE FROM actions_variables WHERE org_id = oid AND repo_id IS NOT DISTINCT FROM rid AND name = name_;
  END IF;
  RETURN FOUND;
END $$;

-- What runner's task gets: its run's secrets (sealed, with the scope they
-- were sealed under) and variables, the repo's over the org's; none for a
-- run that isn't trusted. Also after the task stops, until its log is
-- complete, so its last lines can still be masked.
CREATE FUNCTION hagane_task_inputs(runner bigint, task bigint)
RETURNS TABLE (kind text, name text, value text, scope uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH t AS (
    SELECT r.id AS rid, r.org_id AS oid FROM job_tasks x JOIN workflow_jobs j ON j.id = x.job_id
      JOIN workflow_runs w ON w.id = j.run_id JOIN repos r ON r.id = w.repo_id
    WHERE x.id = task AND x.runner_id = runner AND (x.status = 'running' OR NOT x.log_sealed) AND w.trust IN ('trusted', 'default')
      AND hagane_current_principal() IS NULL)
  SELECT DISTINCT ON (k, n) k, n, v, sc FROM (
    SELECT 'secret' AS k, s.name AS n, s.sealed AS v, coalesce(s.repo_id, s.org_id) AS sc, s.repo_id IS NOT NULL AS own
      FROM actions_secrets s, t WHERE s.org_id = t.oid AND (s.repo_id IS NULL OR s.repo_id = t.rid)
    UNION ALL
    SELECT 'variable', v.name, v.value, coalesce(v.repo_id, v.org_id), v.repo_id IS NOT NULL
      FROM actions_variables v, t WHERE v.org_id = t.oid AND (v.repo_id IS NULL OR v.repo_id = t.rid)
  ) x ORDER BY k, n, own DESC
$$;
-- +goose StatementEnd

-- Records that runner's task was given the secrets named, as its
-- Actions bot with its job token (so the record names the run).
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_delivered(runner bigint, task bigint, names text[], now_at timestamptz) RETURNS void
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
-- +goose StatementEnd

-- Runs, jobs, tasks and logs: readable with repo.actions.read.
ALTER TABLE workflow_runs ADD COLUMN attempt int NOT NULL DEFAULT 1;
CREATE POLICY workflow_runs_read ON workflow_runs FOR SELECT TO hagane_app
  USING ('repo.actions.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY workflow_jobs_read ON workflow_jobs FOR SELECT TO hagane_app
  USING ('repo.actions.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY job_tasks_read ON job_tasks FOR SELECT TO hagane_app
  USING ('repo.actions.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY job_log_lines_read ON job_log_lines FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM job_tasks t WHERE t.id = task_id AND 'repo.actions.read' = ANY(hagane_request_repo_perms(t.repo_id))));
GRANT SELECT (id, enterprise_id, repo_id, number, workflow, name, event, ref, sha, source_sha, actor_id, trust, status, created_at,
              started_at, finished_at, error, attempt) ON workflow_runs TO hagane_app;
GRANT SELECT (id, run_id, enterprise_id, repo_id, job_key, name, runs_on, class, needs, status, attempts, created_at, queued_at)
  ON workflow_jobs TO hagane_app;
GRANT SELECT (id, job_id, repo_id, attempt, runner_id, status, steps, log_lines, log_sealed, started_at, stopped_at, updated_at)
  ON job_tasks TO hagane_app;
GRANT SELECT ON job_log_lines TO hagane_app;

-- Cancels run number of repo rid: its unfinished jobs, and the tasks
-- running them (their runners see it at their next update). 'cancelled',
-- 'finished' when it had, NULL when the caller may not or there's none.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_cancel(rid uuid, number_ bigint, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; j workflow_jobs;
BEGIN
  IF NOT 'repo.actions.write' = ANY(hagane_request_repo_perms(rid)) THEN
    RETURN NULL;
  END IF;
  SELECT * INTO w FROM workflow_runs WHERE repo_id = rid AND number = number_ FOR UPDATE;
  IF NOT FOUND THEN
    RETURN NULL;
  END IF;
  IF w.status NOT IN ('queued', 'running') THEN
    RETURN 'finished';
  END IF;
  FOR j IN UPDATE workflow_jobs SET status = 'cancelled' WHERE run_id = w.id AND status IN ('blocked', 'queued', 'running')
           RETURNING * LOOP
    UPDATE job_tasks SET status = 'cancelled', stopped_at = now_at, updated_at = now_at WHERE job_id = j.id AND status = 'running';
    PERFORM hagane_actions_status(j.id, now_at);
  END LOOP;
  PERFORM hagane_actions_release(w.id, now_at);
  RETURN 'cancelled';
END $$;

-- Runs run number of repo rid again, a new attempt: every job, or only
-- (failed_only) the failed and cancelled ones and what needs them. 'rerun';
-- 'running' while it still runs, 'nothing' when there's nothing to run
-- again; NULL when the caller may not or there's none.
CREATE FUNCTION hagane_actions_rerun(rid uuid, number_ bigint, failed_only boolean, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; j workflow_jobs; keys text[]; queued boolean := false;
BEGIN
  IF NOT 'repo.actions.write' = ANY(hagane_request_repo_perms(rid)) THEN
    RETURN NULL;
  END IF;
  SELECT * INTO w FROM workflow_runs WHERE repo_id = rid AND number = number_ FOR UPDATE;
  IF NOT FOUND THEN
    RETURN NULL;
  END IF;
  IF w.status IN ('queued', 'running') THEN
    RETURN 'running';
  END IF;
  IF failed_only THEN
    WITH RECURSIVE again(k) AS (
      SELECT job_key FROM workflow_jobs WHERE run_id = w.id AND status IN ('failure', 'cancelled')
      UNION
      SELECT n.job_key FROM workflow_jobs n, again WHERE n.run_id = w.id AND again.k = ANY(n.needs))
    SELECT array_agg(DISTINCT k) INTO keys FROM again;
  ELSE
    SELECT array_agg(DISTINCT job_key) INTO keys FROM workflow_jobs WHERE run_id = w.id;
  END IF;
  IF keys IS NULL THEN
    RETURN 'nothing';
  END IF;
  UPDATE workflow_runs SET status = 'queued', attempt = attempt + 1, finished_at = NULL WHERE id = w.id;
  FOR j IN UPDATE workflow_jobs SET status = CASE WHEN cardinality(needs) = 0 THEN 'queued' ELSE 'blocked' END,
             outputs = '{}', queued_at = CASE WHEN cardinality(needs) = 0 THEN now_at END
           WHERE run_id = w.id AND job_key = ANY(keys) RETURNING * LOOP
    queued := queued OR j.status = 'queued';
    PERFORM hagane_actions_status(j.id, now_at);
  END LOOP;
  PERFORM hagane_actions_release(w.id, now_at);
  IF queued THEN
    PERFORM hagane_actions_bump(w.enterprise_id);
  END IF;
  RETURN 'rerun';
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_actions_scope_ok(uuid, uuid), hagane_actions_put(text, uuid, uuid, text, text, timestamptz),
  hagane_actions_delete(text, uuid, uuid, text), hagane_task_inputs(bigint, bigint),
  hagane_actions_delivered(bigint, bigint, text[], timestamptz), hagane_actions_cancel(uuid, bigint, timestamptz), hagane_actions_rerun(uuid, bigint, boolean, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_put(text, uuid, uuid, text, text, timestamptz), hagane_actions_delete(text, uuid, uuid, text),
  hagane_task_inputs(bigint, bigint), hagane_actions_delivered(bigint, bigint, text[], timestamptz),
  hagane_actions_cancel(uuid, bigint, timestamptz), hagane_actions_rerun(uuid, bigint, boolean, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_actions_rerun(uuid, bigint, boolean, timestamptz);
DROP FUNCTION hagane_actions_cancel(uuid, bigint, timestamptz);
REVOKE SELECT ON job_log_lines FROM hagane_app;
REVOKE SELECT ON job_tasks FROM hagane_app;
REVOKE SELECT ON workflow_jobs FROM hagane_app;
REVOKE SELECT ON workflow_runs FROM hagane_app;
DROP POLICY job_log_lines_read ON job_log_lines;
DROP POLICY job_tasks_read ON job_tasks;
DROP POLICY workflow_jobs_read ON workflow_jobs;
DROP POLICY workflow_runs_read ON workflow_runs;
ALTER TABLE workflow_runs DROP COLUMN attempt;
DROP FUNCTION hagane_actions_delivered(bigint, bigint, text[], timestamptz);
DROP FUNCTION hagane_task_inputs(bigint, bigint);
DROP FUNCTION hagane_actions_delete(text, uuid, uuid, text);
DROP FUNCTION hagane_actions_put(text, uuid, uuid, text, text, timestamptz);
DROP FUNCTION hagane_actions_scope_ok(uuid, uuid);
DROP TABLE actions_variables;
DROP TABLE actions_secrets;
