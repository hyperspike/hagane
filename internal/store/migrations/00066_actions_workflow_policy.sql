-- +goose Up
-- The workflow_policy rule (S4 A8): what the rulesets that apply to a
-- run's ref let an agent's run do, set on the run when it's made, so the
-- database checks what the trigger worker planned against it.
--
--   policy_approval: the run waits for approval (repo.actions.approve),
--     like an untrusted fork's; reruns wait again unless it was approved.
--   agent_grants: the write permissions an agent run's jobs may hold.
--   agent_oidc: an agent run's jobs may ask for OIDC tokens; their
--     subject is repo:o/r:agent:..., so no policy written for CI takes it.
--
-- Agents still never get secrets, and "approve always" isn't for agent
-- runs: the policy, not a standing grant, says which wait.
ALTER TABLE workflow_runs ADD COLUMN policy_approval boolean NOT NULL DEFAULT false,
  ADD COLUMN agent_grants text[] NOT NULL DEFAULT '{}' CHECK (cardinality(agent_grants) <= 64),
  ADD COLUMN agent_oidc boolean NOT NULL DEFAULT false,
  ADD CONSTRAINT workflow_runs_agent_policy CHECK (trust = 'agent' OR NOT policy_approval AND NOT agent_oidc
    AND cardinality(agent_grants) = 0);
GRANT SELECT (policy_approval, agent_grants, agent_oidc) ON workflow_runs TO hagane_app;

-- +goose StatementBegin
CREATE FUNCTION hagane_actions_may_oidc(w workflow_runs) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT w.trust IN ('trusted', 'default') OR w.trust = 'agent' AND w.agent_oidc
$$;

-- Sets agent run run's policy, before it has jobs: approval_ holds it.
CREATE FUNCTION hagane_actions_run_policy(run bigint, approval_ boolean, grants text[], oidc boolean) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  IF EXISTS (SELECT 1 FROM workflow_jobs WHERE run_id = run) THEN
    RAISE EXCEPTION 'a run''s policy is set before its jobs' USING ERRCODE = 'check_violation';
  END IF;
  UPDATE workflow_runs SET policy_approval = approval_, agent_grants = grants, agent_oidc = oidc,
    status = CASE WHEN approval_ AND status = 'queued' THEN 'waiting' ELSE status END
  WHERE id = run;
END $$;

-- Repo rid's name, for the conditions of the rulesets that apply to its
-- runs.
CREATE FUNCTION hagane_actions_repo_name(rid uuid) RETURNS text
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN (SELECT r.name FROM repos r WHERE r.id = rid);
END $$;

-- Says actor has had a pull request merged into repo rid: no longer a
-- first-time contributor, for workflow_policy's fork_approval.
CREATE FUNCTION hagane_actions_contributed(rid uuid, actor uuid) RETURNS boolean
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN EXISTS (SELECT 1 FROM pulls p JOIN issues i ON i.id = p.issue_id
    WHERE i.repo_id = rid AND p.merged_at IS NOT NULL AND (i.author_id = actor OR i.on_behalf_of = actor));
END $$;

CREATE OR REPLACE FUNCTION hagane_actions_add_job(run bigint, key_ text, name_ text, payload_ bytea, runs_on_ text[], class_ text,
                                       needs_ text[], if_ text, perms text[], id_token_ boolean, now_at timestamptz)
RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; jid bigint; ready boolean;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO w FROM workflow_runs WHERE id = run;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such run' USING ERRCODE = 'no_data_found';
  END IF;
  IF w.trust = 'agent' AND class_ <> 'agent' THEN
    RAISE EXCEPTION 'an agent run''s jobs run on agent runners' USING ERRCODE = 'check_violation';
  END IF;
  IF w.trust NOT IN ('trusted', 'default') AND EXISTS (SELECT 1 FROM unnest(perms) x WHERE x NOT LIKE '%.read'
       AND NOT (w.trust = 'agent' AND x = ANY(w.agent_grants))) THEN
    RAISE EXCEPTION 'only a trusted run''s jobs may write (an agent run''s, what its workflow_policy grants)' USING ERRCODE = 'check_violation';
  END IF;
  IF id_token_ AND NOT hagane_actions_may_oidc(w) THEN
    RAISE EXCEPTION 'only a trusted run''s jobs get OIDC tokens' USING ERRCODE = 'check_violation';
  END IF;
  ready := cardinality(needs_) = 0 AND w.status <> 'waiting';
  INSERT INTO workflow_jobs (run_id, enterprise_id, repo_id, job_key, name, payload, runs_on, class, needs, if_expr, permissions,
                             id_token, status, created_at, queued_at)
  VALUES (run, w.enterprise_id, w.repo_id, key_, name_, payload_, runs_on_, class_, needs_, left(if_, 4096), perms, id_token_,
          CASE WHEN w.status = 'waiting' THEN 'waiting' WHEN ready THEN 'queued' ELSE 'blocked' END, now_at,
          CASE WHEN ready THEN now_at END)
  RETURNING id INTO jid;
  PERFORM hagane_actions_status(jid, now_at);
  IF ready THEN
    PERFORM hagane_actions_bump(w.enterprise_id);
  END IF;
  RETURN jid;
END $$;

CREATE OR REPLACE FUNCTION hagane_task_id_token(runner bigint, task bigint) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT j.id_token AND hagane_actions_may_oidc(w)
    FROM job_tasks t JOIN workflow_jobs j ON j.id = t.job_id JOIN workflow_runs w ON w.id = j.run_id
    WHERE t.id = task AND t.runner_id = runner AND t.status = 'running'), false)
$$;

CREATE OR REPLACE FUNCTION hagane_actions_oidc(secret bytea, run bigint, audience text, now_at timestamptz)
RETURNS TABLE (sub text, repository text, repository_owner text, repository_id uuid, repository_owner_id uuid,
               repository_visibility text, run_id bigint, run_number bigint, run_attempt int, workflow text, workflow_path text,
               event_name text, ref text, sha text, source_sha text, actor text, actor_id uuid, job text, trust text,
               default_branch text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c credentials; t job_tasks; j workflow_jobs; w workflow_runs; r repos; o orgs; a principals; b principals; s text;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO c FROM credentials x WHERE x.secret_hash = secret AND x.task_id IS NOT NULL AND x.revoked_at IS NULL
    AND x.expires_at > now_at;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  SELECT * INTO t FROM job_tasks x WHERE x.id = c.task_id AND x.status = 'running';
  SELECT * INTO j FROM workflow_jobs x WHERE x.id = t.job_id;
  SELECT * INTO w FROM workflow_runs x WHERE x.id = j.run_id;
  IF t.id IS NULL OR NOT j.id_token OR NOT hagane_actions_may_oidc(w) OR w.id <> run THEN
    RETURN;
  END IF;
  SELECT * INTO r FROM repos x WHERE x.id = w.repo_id AND x.deleted_at IS NULL;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  SELECT * INTO o FROM orgs x WHERE x.id = r.org_id;
  SELECT * INTO a FROM principals x WHERE x.id = w.actor_id;
  SELECT * INTO b FROM principals x WHERE x.id = c.principal_id;
  -- An agent run's subject says so, so a cloud trust policy written for
  -- CI (repo:o/r:ref:refs/heads/main) doesn't take an agent's token too.
  s := 'repo:' || o.login || '/' || r.name || ':' || CASE WHEN w.trust = 'agent' THEN 'agent:' ELSE '' END ||
    CASE WHEN w.event IN ('pull_request', 'pull_request_target') THEN 'pull_request' ELSE 'ref:' || w.ref END;
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, credential_id, resource, detail)
  VALUES (r.enterprise_id, r.org_id, now_at, 'actions.oidc.issued', 'IDToken', b.id, b.login, b.kind, c.id, 'task:' || t.id,
    jsonb_build_object('audience', audience, 'sub', s, 'run_id', w.id, 'job', j.job_key, 'job_id', j.id, 'attempt', t.attempt));
  RETURN QUERY SELECT s, o.login || '/' || r.name, o.login, r.id, o.id, r.visibility, w.id, w.number, w.attempt, coalesce(nullif(w.name, ''), w.workflow),
    w.workflow, w.event, w.ref, w.sha, w.source_sha, coalesce(a.login, ''), a.id, j.job_key, w.trust, r.default_branch;
END $$;

CREATE OR REPLACE FUNCTION hagane_actions_rerun(rid uuid, number_ bigint, failed_only boolean, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; j workflow_jobs; keys text[]; queued boolean := false; waits boolean;
BEGIN
  IF NOT 'repo.actions.write' = ANY(hagane_request_repo_perms(rid)) THEN
    RETURN NULL;
  END IF;
  SELECT * INTO w FROM workflow_runs WHERE repo_id = rid AND number = number_ FOR UPDATE;
  IF NOT FOUND THEN
    RETURN NULL;
  END IF;
  IF w.status IN ('waiting', 'queued', 'running') THEN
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
  waits := (w.trust = 'untrusted' OR w.policy_approval) AND w.approval <> 'approved';
  UPDATE workflow_runs SET status = CASE WHEN waits THEN 'waiting' ELSE 'queued' END, attempt = attempt + 1, finished_at = NULL,
    approval = CASE WHEN waits THEN '' ELSE approval END, approval_by = CASE WHEN waits THEN NULL ELSE approval_by END,
    approval_at = CASE WHEN waits THEN NULL ELSE approval_at END WHERE id = w.id;
  FOR j IN UPDATE workflow_jobs SET status = CASE WHEN waits THEN 'waiting' WHEN cardinality(needs) = 0 THEN 'queued' ELSE 'blocked' END,
             outputs = '{}', queued_at = CASE WHEN NOT waits AND cardinality(needs) = 0 THEN now_at END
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

CREATE OR REPLACE FUNCTION hagane_actions_approve(rid uuid, number_ bigint, always boolean, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; j workflow_jobs; me uuid := hagane_current_principal(); r bigint; queued boolean := false;
BEGIN
  IF NOT 'repo.actions.approve' = ANY(hagane_request_repo_perms(rid)) THEN
    RETURN NULL;
  END IF;
  SELECT * INTO w FROM workflow_runs WHERE repo_id = rid AND number = number_ FOR UPDATE;
  IF NOT FOUND THEN
    RETURN NULL;
  END IF;
  IF w.status <> 'waiting' THEN
    RETURN 'not_waiting';
  END IF;
  IF always AND w.trust = 'agent' THEN
    RETURN 'agent'; -- the workflow_policy decides which agent runs wait, not a standing grant
  END IF;
  IF always THEN
    IF w.actor_id IS NULL THEN
      RETURN 'no_actor';
    END IF;
    INSERT INTO actions_trust (repo_id, principal_id, granted_by, created_at) VALUES (rid, w.actor_id, me, now_at)
    ON CONFLICT DO NOTHING;
  END IF;
  FOR r IN SELECT x.id FROM workflow_runs x WHERE x.repo_id = rid AND x.status = 'waiting'
             AND (x.id = w.id OR always AND x.actor_id = w.actor_id) ORDER BY x.id FOR UPDATE LOOP
    UPDATE workflow_runs SET status = 'queued', approval = 'approved', approval_by = me, approval_at = now_at WHERE id = r;
    FOR j IN UPDATE workflow_jobs SET status = CASE WHEN cardinality(needs) = 0 THEN 'queued' ELSE 'blocked' END,
               queued_at = CASE WHEN cardinality(needs) = 0 THEN now_at END
             WHERE run_id = r AND status = 'waiting' RETURNING * LOOP
      queued := queued OR j.status = 'queued';
      PERFORM hagane_actions_status(j.id, now_at);
    END LOOP;
  END LOOP;
  IF queued THEN
    PERFORM hagane_actions_bump(w.enterprise_id);
  END IF;
  RETURN 'approved';
END $$;

CREATE OR REPLACE FUNCTION hagane_actions_run_changed() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE action text;
BEGIN
  IF TG_OP = 'UPDATE' AND (NEW.status = OLD.status OR NEW.attempt = OLD.attempt
       AND NEW.status IN ('waiting', 'queued') AND OLD.status IN ('waiting', 'queued')) THEN
    RETURN NULL; -- held for approval, or approved: still requested
  END IF;
  action := CASE
    WHEN NEW.status IN ('waiting', 'queued') THEN 'requested' -- made, or run again
    WHEN NEW.status = 'running' THEN 'in_progress'
    ELSE 'completed' END;
  -- A run made finished (a workflow that doesn't parse) is requested,
  -- then completed, as on GitHub.
  IF TG_OP = 'INSERT' AND action = 'completed' THEN
    PERFORM hagane_actions_event(NEW.repo_id, 'workflow_run.requested', 'repo.actions.read',
      jsonb_build_object('action', 'requested', 'workflow_run',
        hagane_actions_run_json(NEW) || jsonb_build_object('status', 'requested', 'conclusion', NULL)),
      NEW.created_at);
  END IF;
  PERFORM hagane_actions_event(NEW.repo_id, 'workflow_run.' || action, 'repo.actions.read',
    jsonb_build_object('action', action, 'workflow_run', hagane_actions_run_json(NEW)),
    CASE action WHEN 'completed' THEN coalesce(NEW.finished_at, statement_timestamp())
      WHEN 'in_progress' THEN coalesce(NEW.started_at, statement_timestamp())
      ELSE CASE WHEN TG_OP = 'INSERT' THEN NEW.created_at ELSE statement_timestamp() END END);
  RETURN NULL;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_actions_run_policy(bigint, boolean, text[], boolean), hagane_actions_contributed(uuid, uuid),
  hagane_actions_repo_name(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_run_policy(bigint, boolean, text[], boolean), hagane_actions_contributed(uuid, uuid),
  hagane_actions_repo_name(uuid) TO hagane_app;

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_actions_add_job(run bigint, key_ text, name_ text, payload_ bytea, runs_on_ text[], class_ text,
                                       needs_ text[], if_ text, perms text[], id_token_ boolean, now_at timestamptz)
RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; jid bigint; ready boolean;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO w FROM workflow_runs WHERE id = run;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such run' USING ERRCODE = 'no_data_found';
  END IF;
  IF w.trust = 'agent' AND class_ <> 'agent' THEN
    RAISE EXCEPTION 'an agent run''s jobs run on agent runners' USING ERRCODE = 'check_violation';
  END IF;
  IF w.trust NOT IN ('trusted', 'default') AND EXISTS (SELECT 1 FROM unnest(perms) x WHERE x NOT LIKE '%.read') THEN
    RAISE EXCEPTION 'only a trusted run''s jobs may write' USING ERRCODE = 'check_violation';
  END IF;
  IF id_token_ AND w.trust NOT IN ('trusted', 'default') THEN
    RAISE EXCEPTION 'only a trusted run''s jobs get OIDC tokens' USING ERRCODE = 'check_violation';
  END IF;
  ready := cardinality(needs_) = 0 AND w.status <> 'waiting';
  INSERT INTO workflow_jobs (run_id, enterprise_id, repo_id, job_key, name, payload, runs_on, class, needs, if_expr, permissions,
                             id_token, status, created_at, queued_at)
  VALUES (run, w.enterprise_id, w.repo_id, key_, name_, payload_, runs_on_, class_, needs_, left(if_, 4096), perms, id_token_,
          CASE WHEN w.status = 'waiting' THEN 'waiting' WHEN ready THEN 'queued' ELSE 'blocked' END, now_at,
          CASE WHEN ready THEN now_at END)
  RETURNING id INTO jid;
  PERFORM hagane_actions_status(jid, now_at);
  IF ready THEN
    PERFORM hagane_actions_bump(w.enterprise_id);
  END IF;
  RETURN jid;
END $$;

CREATE OR REPLACE FUNCTION hagane_task_id_token(runner bigint, task bigint) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT j.id_token AND w.trust IN ('trusted', 'default')
    FROM job_tasks t JOIN workflow_jobs j ON j.id = t.job_id JOIN workflow_runs w ON w.id = j.run_id
    WHERE t.id = task AND t.runner_id = runner AND t.status = 'running'), false)
$$;

CREATE OR REPLACE FUNCTION hagane_actions_oidc(secret bytea, run bigint, audience text, now_at timestamptz)
RETURNS TABLE (sub text, repository text, repository_owner text, repository_id uuid, repository_owner_id uuid,
               repository_visibility text, run_id bigint, run_number bigint, run_attempt int, workflow text, workflow_path text,
               event_name text, ref text, sha text, source_sha text, actor text, actor_id uuid, job text, trust text,
               default_branch text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c credentials; t job_tasks; j workflow_jobs; w workflow_runs; r repos; o orgs; a principals; b principals; s text;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO c FROM credentials x WHERE x.secret_hash = secret AND x.task_id IS NOT NULL AND x.revoked_at IS NULL
    AND x.expires_at > now_at;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  SELECT * INTO t FROM job_tasks x WHERE x.id = c.task_id AND x.status = 'running';
  SELECT * INTO j FROM workflow_jobs x WHERE x.id = t.job_id;
  SELECT * INTO w FROM workflow_runs x WHERE x.id = j.run_id;
  IF t.id IS NULL OR NOT j.id_token OR w.trust NOT IN ('trusted', 'default') OR w.id <> run THEN
    RETURN;
  END IF;
  SELECT * INTO r FROM repos x WHERE x.id = w.repo_id AND x.deleted_at IS NULL;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  SELECT * INTO o FROM orgs x WHERE x.id = r.org_id;
  SELECT * INTO a FROM principals x WHERE x.id = w.actor_id;
  SELECT * INTO b FROM principals x WHERE x.id = c.principal_id;
  s := 'repo:' || o.login || '/' || r.name || ':' ||
    CASE WHEN w.event IN ('pull_request', 'pull_request_target') THEN 'pull_request' ELSE 'ref:' || w.ref END;
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, credential_id, resource, detail)
  VALUES (r.enterprise_id, r.org_id, now_at, 'actions.oidc.issued', 'IDToken', b.id, b.login, b.kind, c.id, 'task:' || t.id,
    jsonb_build_object('audience', audience, 'sub', s, 'run_id', w.id, 'job', j.job_key, 'job_id', j.id, 'attempt', t.attempt));
  RETURN QUERY SELECT s, o.login || '/' || r.name, o.login, r.id, o.id, r.visibility, w.id, w.number, w.attempt, coalesce(nullif(w.name, ''), w.workflow),
    w.workflow, w.event, w.ref, w.sha, w.source_sha, coalesce(a.login, ''), a.id, j.job_key, w.trust, r.default_branch;
END $$;

CREATE OR REPLACE FUNCTION hagane_actions_rerun(rid uuid, number_ bigint, failed_only boolean, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; j workflow_jobs; keys text[]; queued boolean := false; waits boolean;
BEGIN
  IF NOT 'repo.actions.write' = ANY(hagane_request_repo_perms(rid)) THEN
    RETURN NULL;
  END IF;
  SELECT * INTO w FROM workflow_runs WHERE repo_id = rid AND number = number_ FOR UPDATE;
  IF NOT FOUND THEN
    RETURN NULL;
  END IF;
  IF w.status IN ('waiting', 'queued', 'running') THEN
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
  waits := w.trust = 'untrusted' AND w.approval <> 'approved';
  UPDATE workflow_runs SET status = CASE WHEN waits THEN 'waiting' ELSE 'queued' END, attempt = attempt + 1, finished_at = NULL,
    approval = CASE WHEN waits THEN '' ELSE approval END, approval_by = CASE WHEN waits THEN NULL ELSE approval_by END,
    approval_at = CASE WHEN waits THEN NULL ELSE approval_at END WHERE id = w.id;
  FOR j IN UPDATE workflow_jobs SET status = CASE WHEN waits THEN 'waiting' WHEN cardinality(needs) = 0 THEN 'queued' ELSE 'blocked' END,
             outputs = '{}', queued_at = CASE WHEN NOT waits AND cardinality(needs) = 0 THEN now_at END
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

CREATE OR REPLACE FUNCTION hagane_actions_approve(rid uuid, number_ bigint, always boolean, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; j workflow_jobs; me uuid := hagane_current_principal(); r bigint; queued boolean := false;
BEGIN
  IF NOT 'repo.actions.approve' = ANY(hagane_request_repo_perms(rid)) THEN
    RETURN NULL;
  END IF;
  SELECT * INTO w FROM workflow_runs WHERE repo_id = rid AND number = number_ FOR UPDATE;
  IF NOT FOUND THEN
    RETURN NULL;
  END IF;
  IF w.status <> 'waiting' THEN
    RETURN 'not_waiting';
  END IF;
  IF always THEN
    IF w.actor_id IS NULL THEN
      RETURN 'no_actor';
    END IF;
    INSERT INTO actions_trust (repo_id, principal_id, granted_by, created_at) VALUES (rid, w.actor_id, me, now_at)
    ON CONFLICT DO NOTHING;
  END IF;
  FOR r IN SELECT x.id FROM workflow_runs x WHERE x.repo_id = rid AND x.status = 'waiting'
             AND (x.id = w.id OR always AND x.actor_id = w.actor_id) ORDER BY x.id FOR UPDATE LOOP
    UPDATE workflow_runs SET status = 'queued', approval = 'approved', approval_by = me, approval_at = now_at WHERE id = r;
    FOR j IN UPDATE workflow_jobs SET status = CASE WHEN cardinality(needs) = 0 THEN 'queued' ELSE 'blocked' END,
               queued_at = CASE WHEN cardinality(needs) = 0 THEN now_at END
             WHERE run_id = r AND status = 'waiting' RETURNING * LOOP
      queued := queued OR j.status = 'queued';
      PERFORM hagane_actions_status(j.id, now_at);
    END LOOP;
  END LOOP;
  IF queued THEN
    PERFORM hagane_actions_bump(w.enterprise_id);
  END IF;
  RETURN 'approved';
END $$;

CREATE OR REPLACE FUNCTION hagane_actions_run_changed() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE action text;
BEGIN
  IF TG_OP = 'UPDATE' AND NEW.status = OLD.status THEN
    RETURN NULL;
  END IF;
  action := CASE
    WHEN NEW.status IN ('waiting', 'queued') THEN 'requested' -- made, or run again
    WHEN NEW.status = 'running' THEN 'in_progress'
    ELSE 'completed' END;
  -- A run made finished (a workflow that doesn't parse) is requested,
  -- then completed, as on GitHub.
  IF TG_OP = 'INSERT' AND action = 'completed' THEN
    PERFORM hagane_actions_event(NEW.repo_id, 'workflow_run.requested', 'repo.actions.read',
      jsonb_build_object('action', 'requested', 'workflow_run',
        hagane_actions_run_json(NEW) || jsonb_build_object('status', 'requested', 'conclusion', NULL)),
      NEW.created_at);
  END IF;
  PERFORM hagane_actions_event(NEW.repo_id, 'workflow_run.' || action, 'repo.actions.read',
    jsonb_build_object('action', action, 'workflow_run', hagane_actions_run_json(NEW)),
    CASE action WHEN 'completed' THEN coalesce(NEW.finished_at, statement_timestamp())
      WHEN 'in_progress' THEN coalesce(NEW.started_at, statement_timestamp())
      ELSE CASE WHEN TG_OP = 'INSERT' THEN NEW.created_at ELSE statement_timestamp() END END);
  RETURN NULL;
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_actions_repo_name(uuid);
DROP FUNCTION hagane_actions_contributed(uuid, uuid);
DROP FUNCTION hagane_actions_run_policy(bigint, boolean, text[], boolean);
DROP FUNCTION hagane_actions_may_oidc(workflow_runs);
ALTER TABLE workflow_runs DROP CONSTRAINT workflow_runs_agent_policy, DROP COLUMN agent_oidc, DROP COLUMN agent_grants,
  DROP COLUMN policy_approval;
