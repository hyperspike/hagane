-- +goose Up
-- Reusable workflows (docs/design/daily-use.md §1): a job with uses: is a
-- call. It waits on its needs as other jobs do; then the trigger worker
-- expands it into the called workflow's jobs (parent_id), and finishes it
-- when they have. Step summaries become readable too.

ALTER TABLE workflow_jobs
  ADD COLUMN parent_id bigint REFERENCES workflow_jobs ON DELETE CASCADE,
  -- A call's uses:; '' for a job a runner takes.
  ADD COLUMN uses text NOT NULL DEFAULT '' CHECK (length(uses) <= 1024),
  -- Where the workflow holding the job was read from, when it was called:
  -- its repo and commit, and OWNER/REPO/PATH@REF. The run's own otherwise.
  ADD COLUMN source_repo uuid,
  ADD COLUMN source_sha text NOT NULL DEFAULT '',
  ADD COLUMN workflow_ref text NOT NULL DEFAULT '',
  -- The secrets a called job gets: its name for each -> the repo's. NULL is all.
  ADD COLUMN secret_names jsonb,
  -- A call's outputs, as its workflow declares them (name -> expression).
  ADD COLUMN call_outputs jsonb NOT NULL DEFAULT '{}',
  -- Why a call couldn't be expanded.
  ADD COLUMN error text NOT NULL DEFAULT '' CHECK (length(error) <= 4096),
  DROP CONSTRAINT workflow_jobs_run_key_name,
  ADD CONSTRAINT workflow_jobs_run_parent_key_name UNIQUE NULLS NOT DISTINCT (run_id, parent_id, job_key, name);
CREATE INDEX workflow_jobs_parent ON workflow_jobs (parent_id) WHERE parent_id IS NOT NULL;
CREATE INDEX workflow_jobs_calls ON workflow_jobs (id) WHERE uses <> '' AND status IN ('queued', 'running');
GRANT SELECT (parent_id, uses, error) ON workflow_jobs TO hagane_app;

CREATE POLICY job_step_summaries_read ON job_step_summaries FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM job_tasks t WHERE t.id = task_id AND 'repo.actions.read' = ANY(hagane_request_repo_perms(t.repo_id))));
GRANT SELECT ON job_step_summaries TO hagane_app;

-- A call that ended without its jobs (again): those it had are skipped.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_skip_called(job bigint, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c bigint;
BEGIN
  FOR c IN UPDATE workflow_jobs SET status = 'skipped' WHERE parent_id = job AND status IN ('waiting', 'blocked', 'queued') RETURNING id LOOP
    PERFORM hagane_actions_status(c, now_at);
    PERFORM hagane_actions_skip_called(c, now_at);
  END LOOP;
END $$;

-- Puts a finished job back to run again: waiting (for approval), blocked or
-- queued. A call's jobs are blocked until it's expanded again.
CREATE FUNCTION hagane_actions_reset(job bigint, status_ text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c bigint;
BEGIN
  UPDATE workflow_jobs SET outputs = '{}', error = '',
    status = CASE WHEN status_ <> '' THEN status_ WHEN cardinality(needs) = 0 THEN 'queued' ELSE 'blocked' END,
    queued_at = CASE WHEN status_ = '' AND cardinality(needs) = 0 THEN now_at END
  WHERE id = job;
  PERFORM hagane_actions_status(job, now_at);
  FOR c IN SELECT id FROM workflow_jobs WHERE parent_id = job ORDER BY id LOOP
    PERFORM hagane_actions_reset(c, 'blocked', now_at);
  END LOOP;
END $$;

-- Runs a scope's jobs again (a run's own, or a call's): all, or the failed
-- and cancelled ones and what needs them. A failed call only runs its own
-- failed jobs again, unless something it needs does run again.
CREATE FUNCTION hagane_actions_again(run bigint, parent bigint, failed_only boolean, waits boolean, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE j workflow_jobs; failing text[]; dependents text[];
BEGIN
  IF failed_only THEN
    SELECT coalesce(array_agg(DISTINCT job_key), '{}') INTO failing FROM workflow_jobs
    WHERE run_id = run AND parent_id IS NOT DISTINCT FROM parent AND status IN ('failure', 'cancelled');
    WITH RECURSIVE again(k) AS (
      SELECT unnest(failing)
      UNION
      SELECT n.job_key FROM workflow_jobs n, again WHERE n.run_id = run AND n.parent_id IS NOT DISTINCT FROM parent AND again.k = ANY(n.needs)),
    direct AS (
      SELECT DISTINCT n.job_key AS k FROM workflow_jobs n, again
      WHERE n.run_id = run AND n.parent_id IS NOT DISTINCT FROM parent AND again.k = ANY(n.needs))
    SELECT coalesce(array_agg(k), '{}') INTO dependents FROM direct;
  END IF;
  FOR j IN SELECT * FROM workflow_jobs WHERE run_id = run AND parent_id IS NOT DISTINCT FROM parent
             AND (NOT failed_only OR job_key = ANY(failing) OR job_key = ANY(dependents)) ORDER BY id LOOP
    IF failed_only AND j.uses <> '' AND NOT j.job_key = ANY(dependents) THEN
      IF j.status NOT IN ('failure', 'cancelled') THEN
        CONTINUE; -- another of its matrix failed
      END IF;
      IF NOT waits AND j.error = '' AND EXISTS (SELECT 1 FROM workflow_jobs c WHERE c.parent_id = j.id AND c.status IN ('failure', 'cancelled')) THEN
        UPDATE workflow_jobs SET status = 'running', outputs = '{}' WHERE id = j.id;
        PERFORM hagane_actions_status(j.id, now_at);
        PERFORM hagane_actions_again(run, j.id, true, false, now_at);
        CONTINUE;
      END IF;
    END IF;
    PERFORM hagane_actions_reset(j.id, CASE WHEN waits THEN 'waiting' ELSE '' END, now_at);
  END LOOP;
END $$;
-- +goose StatementEnd

DROP FUNCTION hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], text, text[], boolean, timestamptz);
DROP FUNCTION hagane_actions_oidc(bytea, bigint, text, timestamptz);
-- +goose StatementBegin
-- 00066's, with calls and called jobs.
CREATE FUNCTION hagane_actions_add_job(run bigint, key_ text, name_ text, payload_ bytea, runs_on_ text[], class_ text,
                                       needs_ text[], if_ text, perms text[], id_token_ boolean, now_at timestamptz,
                                       parent bigint, uses_ text, source_repo_ uuid, source_sha_ text, workflow_ref_ text, secret_names_ jsonb)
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
                             id_token, status, created_at, queued_at, parent_id, uses, source_repo, source_sha, workflow_ref, secret_names)
  VALUES (run, w.enterprise_id, w.repo_id, key_, name_, payload_, runs_on_, class_, needs_, left(if_, 4096), perms, id_token_,
          CASE WHEN w.status = 'waiting' THEN 'waiting' WHEN ready THEN 'queued' ELSE 'blocked' END, now_at,
          CASE WHEN ready THEN now_at END, parent, uses_, source_repo_, source_sha_, workflow_ref_, secret_names_)
  -- A call expanded again: the same jobs, with what it passes now.
  ON CONFLICT ON CONSTRAINT workflow_jobs_run_parent_key_name DO UPDATE SET payload = EXCLUDED.payload, runs_on = EXCLUDED.runs_on,
    class = EXCLUDED.class, needs = EXCLUDED.needs, if_expr = EXCLUDED.if_expr, permissions = EXCLUDED.permissions,
    id_token = EXCLUDED.id_token, status = EXCLUDED.status, queued_at = EXCLUDED.queued_at, uses = EXCLUDED.uses,
    source_repo = EXCLUDED.source_repo, source_sha = EXCLUDED.source_sha, workflow_ref = EXCLUDED.workflow_ref,
    secret_names = EXCLUDED.secret_names, outputs = '{}', error = '', call_outputs = '{}', timeout_minutes = DEFAULT,
    concurrency_group = '', concurrency_cancel = false
    WHERE workflow_jobs.parent_id IS NOT NULL
  RETURNING id INTO jid;
  IF jid IS NULL THEN
    RAISE EXCEPTION 'two jobs are named %', name_ USING ERRCODE = 'unique_violation';
  END IF;
  IF (SELECT count(*) FROM workflow_jobs WHERE run_id = run) > 1000 THEN
    RAISE EXCEPTION 'a run has at most 1000 jobs' USING ERRCODE = 'program_limit_exceeded';
  END IF;
  PERFORM hagane_actions_status(jid, now_at);
  IF ready THEN
    PERFORM hagane_actions_bump(w.enterprise_id);
  END IF;
  RETURN jid;
END $$;

-- 00066's, with the workflow the job is of.
CREATE FUNCTION hagane_actions_oidc(secret bytea, run bigint, audience text, now_at timestamptz)
RETURNS TABLE (sub text, repository text, repository_owner text, repository_id uuid, repository_owner_id uuid,
               repository_visibility text, run_id bigint, run_number bigint, run_attempt int, workflow text, workflow_path text,
               event_name text, ref text, sha text, source_sha text, actor text, actor_id uuid, job text, trust text,
               default_branch text, job_workflow_ref text, job_workflow_sha text)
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
    w.workflow, w.event, w.ref, w.sha, w.source_sha, coalesce(a.login, ''), a.id, j.job_key, w.trust, r.default_branch,
    j.workflow_ref, j.source_sha;
END $$;

-- 00059's, with calls, which have no tasks.
CREATE OR REPLACE FUNCTION hagane_actions_status(job bigint, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE j workflow_jobs; w workflow_runs; t job_tasks; secs int := 0; took text; st text; d text; ctx text; last record;
BEGIN
  SELECT * INTO j FROM workflow_jobs WHERE id = job;
  SELECT * INTO w FROM workflow_runs WHERE id = j.run_id;
  IF w.event = 'schedule' OR w.sha !~ '^[0-9a-f]{40}([0-9a-f]{24})?$' THEN
    RETURN;
  END IF;
  SELECT * INTO t FROM job_tasks WHERE job_id = job ORDER BY attempt DESC LIMIT 1;
  IF t.id IS NOT NULL THEN
    secs := greatest(0, extract(epoch FROM coalesce(t.stopped_at, now_at) - t.started_at)::int);
  END IF;
  took := CASE WHEN secs >= 60 THEN (secs / 60) || 'm' || (secs % 60) || 's' ELSE secs || 's' END;
  SELECT x.s, x.d INTO st, d FROM (VALUES
    ('waiting', 'pending', 'Waiting for approval to run'), ('blocked', 'pending', 'Waiting for its needs'), ('queued', 'pending', 'Waiting to run'), ('running', 'pending', 'Running'),
    ('success', 'success', 'Successful in ' || took), ('failure', 'failure', 'Failing after ' || took),
    ('cancelled', 'error', 'Cancelled after ' || took), ('skipped', 'success', 'Skipped')) AS x(k, s, d)
  WHERE x.k = j.status;
  IF j.uses <> '' THEN -- a call has no task of its own to time
    d := CASE j.status WHEN 'blocked' THEN d WHEN 'waiting' THEN d WHEN 'skipped' THEN d WHEN 'success' THEN 'Successful'
      WHEN 'failure' THEN CASE WHEN j.error <> '' THEN 'Couldn''t call its workflow' ELSE 'A job it called failed' END
      WHEN 'cancelled' THEN 'Cancelled' ELSE 'Running' END;
  END IF;
  IF w.approval = 'denied' AND j.status = 'cancelled' THEN
    d := 'Not approved to run';
  END IF;
  ctx := left(coalesce(nullif(w.name, ''), w.workflow) || ' / ' || j.name || ' (' || w.event || ')', 255);
  SELECT c.state, c.description INTO last FROM commit_statuses c
  WHERE c.repo_id = w.repo_id AND c.sha = w.sha AND c.context = ctx ORDER BY c.seq DESC LIMIT 1;
  IF FOUND AND last.state = st AND last.description = d THEN
    RETURN;
  END IF;
  INSERT INTO commit_statuses (repo_id, sha, context, state, description, created_at)
  VALUES (w.repo_id, w.sha, ctx, st, d, now_at);
  IF st = 'success' THEN
    PERFORM hagane_auto_merge_nudge(w.repo_id, w.sha, now_at);
  END IF;
  PERFORM hagane_actions_event(w.repo_id, 'status.created', 'repo.contents.read',
    jsonb_build_object('sha', w.sha, 'status', jsonb_build_object('context', ctx, 'state', st, 'description', d,
      'target_url', '', 'created_at', now_at)), now_at);
END $$;

-- 00054's, each job's needs being of its own call, and the run's result its
-- own jobs'.
CREATE OR REPLACE FUNCTION hagane_actions_release(run bigint, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE j workflow_jobs; changed boolean := true; queued boolean := false;
  pending int; failed int; cancelled int; eid uuid;
BEGIN
  WHILE changed LOOP
    changed := false;
    FOR j IN SELECT * FROM workflow_jobs WHERE run_id = run AND status = 'blocked' ORDER BY id LOOP
      -- A called job waits for its call to be expanded.
      IF j.parent_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM workflow_jobs p WHERE p.id = j.parent_id AND p.status = 'running') THEN
        CONTINUE;
      END IF;
      IF EXISTS (SELECT 1 FROM workflow_jobs n WHERE n.run_id = run AND n.parent_id IS NOT DISTINCT FROM j.parent_id
                   AND n.job_key = ANY(j.needs)
                   AND n.status IN ('blocked', 'queued', 'running')) THEN
        CONTINUE;
      END IF;
      IF j.if_expr <> '' OR NOT EXISTS (SELECT 1 FROM workflow_jobs n WHERE n.run_id = run AND n.parent_id IS NOT DISTINCT FROM j.parent_id
                   AND n.job_key = ANY(j.needs)
                                         AND n.status IN ('failure', 'cancelled')) THEN
        UPDATE workflow_jobs SET status = 'queued', queued_at = now_at WHERE id = j.id;
        queued := true;
      ELSE
        UPDATE workflow_jobs SET status = 'skipped' WHERE id = j.id;
        PERFORM hagane_actions_skip_called(j.id, now_at);
      END IF;
      PERFORM hagane_actions_status(j.id, now_at);
      changed := true;
    END LOOP;
  END LOOP;
  SELECT count(*) FILTER (WHERE status IN ('blocked', 'queued', 'running')),
         count(*) FILTER (WHERE status = 'failure'), count(*) FILTER (WHERE status = 'cancelled'), min(enterprise_id::text)::uuid
  INTO pending, failed, cancelled, eid FROM workflow_jobs
  WHERE run_id = run AND parent_id IS NULL; -- a call stands for its jobs
  IF pending = 0 THEN
    UPDATE workflow_runs SET finished_at = coalesce(finished_at, now_at),
      status = CASE WHEN failed > 0 THEN 'failure' WHEN cancelled > 0 THEN 'cancelled' ELSE 'success' END
    WHERE id = run AND status IN ('queued', 'running');
  END IF;
  IF queued THEN
    PERFORM hagane_actions_bump(eid);
  END IF;
END $$;

-- 00054's, for the jobs of the task's own call.
CREATE OR REPLACE FUNCTION hagane_task_needs(runner bigint, task bigint)
RETURNS TABLE (job_key text, status text, outputs jsonb)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT n.job_key, n.status, n.outputs FROM job_tasks t JOIN workflow_jobs j ON j.id = t.job_id
    JOIN workflow_jobs n ON n.run_id = j.run_id AND n.parent_id IS NOT DISTINCT FROM j.parent_id AND n.job_key = ANY(j.needs)
  WHERE t.id = task AND t.runner_id = runner AND hagane_current_principal() IS NULL
$$;

-- 00063's, with a call's jobs.
CREATE OR REPLACE FUNCTION hagane_actions_cancel_job(job bigint, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE rid bigint; c bigint;
BEGIN
  UPDATE workflow_jobs SET status = 'cancelled' WHERE id = job AND status IN ('waiting', 'blocked', 'queued', 'running')
  RETURNING run_id INTO rid;
  IF rid IS NULL THEN
    RETURN;
  END IF;
  UPDATE job_tasks SET status = 'cancelled', stopped_at = now_at, updated_at = now_at WHERE job_id = job AND status = 'running';
  PERFORM hagane_actions_status(job, now_at);
  -- A call's jobs with it, those not yet running first.
  FOR c IN SELECT x.id FROM workflow_jobs x WHERE x.parent_id = job AND x.status IN ('waiting', 'blocked', 'queued', 'running')
           ORDER BY x.status = 'running', x.id LOOP
    PERFORM hagane_actions_cancel_job(c, now_at);
  END LOOP;
  PERFORM hagane_actions_release(rid, now_at);
  UPDATE workflow_runs SET status = 'cancelled', finished_at = now_at WHERE id = rid AND status = 'waiting'
    AND NOT EXISTS (SELECT 1 FROM workflow_jobs j WHERE j.run_id = rid AND j.status IN ('waiting', 'blocked', 'queued', 'running'));
END $$;

-- 00066's, with calls (hagane_actions_again).
CREATE OR REPLACE FUNCTION hagane_actions_rerun(rid uuid, number_ bigint, failed_only boolean, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; waits boolean;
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
  IF NOT EXISTS (SELECT 1 FROM workflow_jobs WHERE run_id = w.id AND parent_id IS NULL
                 AND (NOT failed_only OR status IN ('failure', 'cancelled'))) THEN
    RETURN 'nothing';
  END IF;
  waits := (w.trust = 'untrusted' OR w.policy_approval) AND w.approval <> 'approved';
  UPDATE workflow_runs SET status = CASE WHEN waits THEN 'waiting' ELSE 'queued' END, attempt = attempt + 1, finished_at = NULL,
    approval = CASE WHEN waits THEN '' ELSE approval END, approval_by = CASE WHEN waits THEN NULL ELSE approval_by END,
    approval_at = CASE WHEN waits THEN NULL ELSE approval_at END WHERE id = w.id;
  PERFORM hagane_actions_again(w.id, NULL, failed_only, waits, now_at);
  PERFORM hagane_actions_release(w.id, now_at);
  PERFORM hagane_actions_bump(w.enterprise_id);
  RETURN 'rerun';
END $$;

-- The secrets task's job was passed, by name; NULL is all of them.
CREATE FUNCTION hagane_task_secret_names(runner bigint, task bigint) RETURNS jsonb
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT j.secret_names FROM job_tasks t JOIN workflow_jobs j ON j.id = t.job_id
  WHERE t.id = task AND t.runner_id = runner AND hagane_current_principal() IS NULL
$$;

-- The calls to see to: those whose needs have finished, to expand
-- ('start'), but not while their concurrency group is busy; and those
-- whose jobs have all finished ('finish').
CREATE FUNCTION hagane_actions_calls(lim int)
RETURNS TABLE (what text, job_id bigint, attempts int, job_key text, job_name text, payload bytea, class text, if_expr text,
               permissions text[], id_token boolean, uses text, source_repo uuid, source_sha text, workflow_ref text,
               secret_names jsonb, call_outputs jsonb, depth int, own_group text, groups text[], run_id bigint, run_number bigint, run_attempt int,
               workflow text, run_name text, event text, ref text, sha text, run_source_sha text, trust text, event_payload jsonb,
               agent_grants text[], agent_oidc boolean, repo_id uuid, gitdb_id bigint, repo_name text, org_login text,
               visibility text, default_branch text, actor_login text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  SELECT CASE j.status WHEN 'queued' THEN 'start' ELSE 'finish' END, j.id, j.attempts, j.job_key, j.name, j.payload, j.class, j.if_expr,
    j.permissions, j.id_token, j.uses, j.source_repo, j.source_sha, j.workflow_ref, j.secret_names, j.call_outputs, up.depth, j.concurrency_group, up.groups,
    w.id, w.number, w.attempt, w.workflow, w.name, w.event, w.ref, w.sha, w.source_sha, w.trust, w.event_payload,
    w.agent_grants, w.agent_oidc, p.id, coalesce(p.gitdb_id, 0)::bigint, p.name, o.login, p.visibility, p.default_branch, coalesce(a.login, '')
  FROM workflow_jobs j JOIN workflow_runs w ON w.id = j.run_id JOIN repos p ON p.id = j.repo_id JOIN orgs o ON o.id = p.org_id
    LEFT JOIN principals a ON a.id = w.actor_id
    CROSS JOIN LATERAL (
      WITH RECURSIVE up(id, parent_id, grp, n) AS (
        SELECT j.id, j.parent_id, j.concurrency_group, 0
        UNION ALL
        SELECT x.id, x.parent_id, x.concurrency_group, up.n + 1 FROM up JOIN workflow_jobs x ON x.id = up.parent_id)
      SELECT max(up.n)::int AS depth, coalesce(array_agg(up.grp) FILTER (WHERE up.grp <> ''), '{}') AS groups FROM up) up
  WHERE j.uses <> '' AND p.deleted_at IS NULL AND (
    (j.status = 'queued'
      AND NOT EXISTS (SELECT 1 FROM workflow_runs w2 WHERE w.concurrency_group <> '' AND w2.repo_id = w.repo_id
                        AND w2.concurrency_group = w.concurrency_group AND w2.id <> w.id AND w2.status = 'running')
      AND NOT EXISTS (SELECT 1 FROM workflow_jobs j2 WHERE j.concurrency_group <> '' AND j2.repo_id = j.repo_id
                        AND j2.concurrency_group = j.concurrency_group AND j2.id <> j.id AND j2.status = 'running'))
    OR (j.status = 'running'
      AND NOT EXISTS (SELECT 1 FROM workflow_jobs c WHERE c.parent_id = j.id AND c.status IN ('waiting', 'blocked', 'queued', 'running'))))
  ORDER BY j.id LIMIT lim;
END $$;

-- What call job needs (or, called, the jobs it called): their results and
-- outputs.
CREATE FUNCTION hagane_actions_call_jobs(job bigint, called boolean) RETURNS TABLE (job_key text, status text, outputs jsonb)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT n.job_key, n.status, n.outputs FROM workflow_jobs j JOIN workflow_jobs n ON n.run_id = j.run_id
    AND CASE WHEN called THEN n.parent_id = j.id ELSE n.parent_id IS NOT DISTINCT FROM j.parent_id AND n.job_key = ANY(j.needs) END
  WHERE j.id = job ORDER BY n.id;
END $$;

-- The variables run's expressions see: as its tasks' (hagane_task_inputs).
CREATE FUNCTION hagane_actions_run_vars(run bigint) RETURNS TABLE (name text, value text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT DISTINCT ON (v.name) v.name, v.value FROM workflow_runs w JOIN repos r ON r.id = w.repo_id
    JOIN actions_variables v ON v.org_id = r.org_id AND (v.repo_id IS NULL OR v.repo_id = r.id)
  WHERE w.id = run AND w.trust IN ('trusted', 'default') ORDER BY v.name, v.repo_id IS NOT NULL DESC;
END $$;

-- A repo of rid's enterprise, whose workflows its runs may name.
CREATE FUNCTION hagane_actions_called_repo(rid uuid, owner_ text, name_ text, id_ uuid)
RETURNS TABLE (id uuid, gitdb_id bigint, owner text, name text, visibility text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT r.id, coalesce(r.gitdb_id, 0)::bigint, o.login, r.name, r.visibility FROM repos r JOIN orgs o ON o.id = r.org_id
    WHERE (CASE WHEN id_ IS NOT NULL THEN r.id = id_ ELSE lower(o.login) = lower(owner_) AND lower(r.name) = lower(name_) END)
      AND r.deleted_at IS NULL AND r.enterprise_id = (SELECT t.enterprise_id FROM repos t WHERE t.id = rid);
END $$;

-- Claims a call to expand: false when it's no longer waiting to be (its run
-- was cancelled, or another server has it).
CREATE FUNCTION hagane_actions_call_start(job bigint, outputs_ jsonb, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE j workflow_jobs;
BEGIN
  PERFORM hagane_worker_only();
  UPDATE workflow_jobs SET status = 'running', attempts = attempts + 1, call_outputs = outputs_
  WHERE id = job AND status = 'queued' AND uses <> '' RETURNING * INTO j;
  IF NOT FOUND THEN
    RETURN false;
  END IF;
  UPDATE workflow_runs SET status = 'running', started_at = coalesce(started_at, now_at) WHERE id = j.run_id AND status = 'queued';
  PERFORM hagane_actions_status(job, now_at);
  RETURN true;
END $$;

-- The call's jobs are all in: any it had before and hasn't now are skipped.
CREATE FUNCTION hagane_actions_call_started(job bigint, keep bigint[], now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c bigint;
BEGIN
  PERFORM hagane_worker_only();
  FOR c IN UPDATE workflow_jobs SET status = 'skipped', needs = '{}' WHERE parent_id = job AND NOT id = ANY(keep) RETURNING id LOOP
    PERFORM hagane_actions_status(c, now_at);
    PERFORM hagane_actions_skip_called(c, now_at);
  END LOOP;
  PERFORM hagane_actions_release((SELECT run_id FROM workflow_jobs WHERE id = job), now_at);
END $$;

-- Finishes a call: from was what it was found as (queued, running).
CREATE FUNCTION hagane_actions_call_finish(job bigint, from_ text, result_ text, outputs_ jsonb, error_ text, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE j workflow_jobs;
BEGIN
  PERFORM hagane_worker_only();
  UPDATE workflow_jobs SET status = result_, outputs = outputs_, error = left(error_, 4096)
  WHERE id = job AND status = from_ AND uses <> '' RETURNING * INTO j;
  IF NOT FOUND THEN
    RETURN false;
  END IF;
  UPDATE workflow_runs SET status = 'running', started_at = coalesce(started_at, now_at) WHERE id = j.run_id AND status = 'queued'
    AND result_ <> 'skipped';
  PERFORM hagane_actions_skip_called(job, now_at);
  PERFORM hagane_actions_status(job, now_at);
  PERFORM hagane_actions_release(j.run_id, now_at);
  RETURN true;
END $$;

-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_actions_skip_called(bigint, timestamptz), hagane_actions_reset(bigint, text, timestamptz),
  hagane_actions_again(bigint, bigint, boolean, boolean, timestamptz),
  hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], text, text[], boolean, timestamptz, bigint, text, uuid, text, text, jsonb),
  hagane_actions_oidc(bytea, bigint, text, timestamptz), hagane_task_secret_names(bigint, bigint), hagane_actions_calls(int),
  hagane_actions_call_jobs(bigint, boolean), hagane_actions_run_vars(bigint), hagane_actions_called_repo(uuid, text, text, uuid),
  hagane_actions_call_start(bigint, jsonb, timestamptz), hagane_actions_call_started(bigint, bigint[], timestamptz),
  hagane_actions_call_finish(bigint, text, text, jsonb, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION
  hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], text, text[], boolean, timestamptz, bigint, text, uuid, text, text, jsonb),
  hagane_actions_oidc(bytea, bigint, text, timestamptz), hagane_task_secret_names(bigint, bigint), hagane_actions_calls(int),
  hagane_actions_call_jobs(bigint, boolean), hagane_actions_run_vars(bigint), hagane_actions_called_repo(uuid, text, text, uuid),
  hagane_actions_call_start(bigint, jsonb, timestamptz), hagane_actions_call_started(bigint, bigint[], timestamptz),
  hagane_actions_call_finish(bigint, text, text, jsonb, text, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_actions_call_finish(bigint, text, text, jsonb, text, timestamptz);
DROP FUNCTION hagane_actions_call_started(bigint, bigint[], timestamptz);
DROP FUNCTION hagane_actions_call_start(bigint, jsonb, timestamptz);
DROP FUNCTION hagane_actions_called_repo(uuid, text, text, uuid);
DROP FUNCTION hagane_actions_run_vars(bigint);
DROP FUNCTION hagane_actions_call_jobs(bigint, boolean);
DROP FUNCTION hagane_actions_calls(int);
DROP FUNCTION hagane_task_secret_names(bigint, bigint);
DROP FUNCTION hagane_actions_oidc(bytea, bigint, text, timestamptz);
DROP FUNCTION hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], text, text[], boolean, timestamptz, bigint, text, uuid, text, text, jsonb);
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

CREATE OR REPLACE FUNCTION hagane_actions_status(job bigint, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE j workflow_jobs; w workflow_runs; t job_tasks; secs int := 0; took text; st text; d text; ctx text; last record;
BEGIN
  SELECT * INTO j FROM workflow_jobs WHERE id = job;
  SELECT * INTO w FROM workflow_runs WHERE id = j.run_id;
  IF w.event = 'schedule' OR w.sha !~ '^[0-9a-f]{40}([0-9a-f]{24})?$' THEN
    RETURN;
  END IF;
  SELECT * INTO t FROM job_tasks WHERE job_id = job ORDER BY attempt DESC LIMIT 1;
  IF t.id IS NOT NULL THEN
    secs := greatest(0, extract(epoch FROM coalesce(t.stopped_at, now_at) - t.started_at)::int);
  END IF;
  took := CASE WHEN secs >= 60 THEN (secs / 60) || 'm' || (secs % 60) || 's' ELSE secs || 's' END;
  SELECT x.s, x.d INTO st, d FROM (VALUES
    ('waiting', 'pending', 'Waiting for approval to run'), ('blocked', 'pending', 'Waiting for its needs'), ('queued', 'pending', 'Waiting to run'), ('running', 'pending', 'Running'),
    ('success', 'success', 'Successful in ' || took), ('failure', 'failure', 'Failing after ' || took),
    ('cancelled', 'error', 'Cancelled after ' || took), ('skipped', 'success', 'Skipped')) AS x(k, s, d)
  WHERE x.k = j.status;
  IF w.approval = 'denied' AND j.status = 'cancelled' THEN
    d := 'Not approved to run';
  END IF;
  ctx := left(coalesce(nullif(w.name, ''), w.workflow) || ' / ' || j.name || ' (' || w.event || ')', 255);
  SELECT c.state, c.description INTO last FROM commit_statuses c
  WHERE c.repo_id = w.repo_id AND c.sha = w.sha AND c.context = ctx ORDER BY c.seq DESC LIMIT 1;
  IF FOUND AND last.state = st AND last.description = d THEN
    RETURN;
  END IF;
  INSERT INTO commit_statuses (repo_id, sha, context, state, description, created_at)
  VALUES (w.repo_id, w.sha, ctx, st, d, now_at);
  IF st = 'success' THEN
    PERFORM hagane_auto_merge_nudge(w.repo_id, w.sha, now_at);
  END IF;
  PERFORM hagane_actions_event(w.repo_id, 'status.created', 'repo.contents.read',
    jsonb_build_object('sha', w.sha, 'status', jsonb_build_object('context', ctx, 'state', st, 'description', d,
      'target_url', '', 'created_at', now_at)), now_at);
END $$;

CREATE OR REPLACE FUNCTION hagane_actions_release(run bigint, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE j workflow_jobs; changed boolean := true; queued boolean := false;
  pending int; failed int; cancelled int; eid uuid;
BEGIN
  WHILE changed LOOP
    changed := false;
    FOR j IN SELECT * FROM workflow_jobs WHERE run_id = run AND status = 'blocked' ORDER BY id LOOP
      IF EXISTS (SELECT 1 FROM workflow_jobs n WHERE n.run_id = run AND n.job_key = ANY(j.needs)
                   AND n.status IN ('blocked', 'queued', 'running')) THEN
        CONTINUE;
      END IF;
      IF j.if_expr <> '' OR NOT EXISTS (SELECT 1 FROM workflow_jobs n WHERE n.run_id = run AND n.job_key = ANY(j.needs)
                                         AND n.status IN ('failure', 'cancelled')) THEN
        UPDATE workflow_jobs SET status = 'queued', queued_at = now_at WHERE id = j.id;
        queued := true;
      ELSE
        UPDATE workflow_jobs SET status = 'skipped' WHERE id = j.id;
      END IF;
      PERFORM hagane_actions_status(j.id, now_at);
      changed := true;
    END LOOP;
  END LOOP;
  SELECT count(*) FILTER (WHERE status IN ('blocked', 'queued', 'running')),
         count(*) FILTER (WHERE status = 'failure'), count(*) FILTER (WHERE status = 'cancelled'), min(enterprise_id::text)::uuid
  INTO pending, failed, cancelled, eid FROM workflow_jobs WHERE run_id = run;
  IF pending = 0 THEN
    UPDATE workflow_runs SET finished_at = coalesce(finished_at, now_at),
      status = CASE WHEN failed > 0 THEN 'failure' WHEN cancelled > 0 THEN 'cancelled' ELSE 'success' END
    WHERE id = run AND status IN ('queued', 'running');
  END IF;
  IF queued THEN
    PERFORM hagane_actions_bump(eid);
  END IF;
END $$;

CREATE OR REPLACE FUNCTION hagane_task_needs(runner bigint, task bigint)
RETURNS TABLE (job_key text, status text, outputs jsonb)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT n.job_key, n.status, n.outputs FROM job_tasks t JOIN workflow_jobs j ON j.id = t.job_id
    JOIN workflow_jobs n ON n.run_id = j.run_id AND n.job_key = ANY(j.needs)
  WHERE t.id = task AND t.runner_id = runner AND hagane_current_principal() IS NULL
$$;

CREATE OR REPLACE FUNCTION hagane_actions_cancel_job(job bigint, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE rid bigint;
BEGIN
  UPDATE workflow_jobs SET status = 'cancelled' WHERE id = job AND status IN ('waiting', 'blocked', 'queued', 'running')
  RETURNING run_id INTO rid;
  IF rid IS NULL THEN
    RETURN;
  END IF;
  UPDATE job_tasks SET status = 'cancelled', stopped_at = now_at, updated_at = now_at WHERE job_id = job AND status = 'running';
  PERFORM hagane_actions_status(job, now_at);
  PERFORM hagane_actions_release(rid, now_at);
  UPDATE workflow_runs SET status = 'cancelled', finished_at = now_at WHERE id = rid AND status = 'waiting'
    AND NOT EXISTS (SELECT 1 FROM workflow_jobs j WHERE j.run_id = rid AND j.status IN ('waiting', 'blocked', 'queued', 'running'));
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
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], text, text[], boolean, timestamptz),
  hagane_actions_oidc(bytea, bigint, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], text, text[], boolean, timestamptz),
  hagane_actions_oidc(bytea, bigint, text, timestamptz) TO hagane_app;
DROP FUNCTION hagane_actions_again(bigint, bigint, boolean, boolean, timestamptz);
DROP FUNCTION hagane_actions_reset(bigint, text, timestamptz);
DROP FUNCTION hagane_actions_skip_called(bigint, timestamptz);
REVOKE SELECT ON job_step_summaries FROM hagane_app;
DROP POLICY job_step_summaries_read ON job_step_summaries;
DELETE FROM workflow_jobs WHERE parent_id IS NOT NULL OR uses <> '';
ALTER TABLE workflow_jobs DROP CONSTRAINT workflow_jobs_run_parent_key_name, DROP COLUMN error, DROP COLUMN call_outputs,
  DROP COLUMN secret_names, DROP COLUMN workflow_ref, DROP COLUMN source_sha, DROP COLUMN source_repo, DROP COLUMN uses, DROP COLUMN parent_id,
  ADD CONSTRAINT workflow_jobs_run_key_name UNIQUE (run_id, job_key, name);
