-- +goose Up
-- Actions A2: runs from events, jobs that wait on their needs, and commit
-- statuses.
--
-- The trigger worker reads the event outbox with its own cursor per
-- enterprise; a run's trigger_key (event, ref, sha, workflow) makes making
-- it again a no-op, so an event handled twice runs nothing twice. A
-- workflow that can't be parsed still makes a run, failed with its error.
--
-- Each job posts a commit status, context "<workflow> / <job> (<event>)",
-- as Hagane (no creator): pending when made, then its result. A job whose
-- needs are done is queued when they all succeeded (or were skipped), or
-- when it has an if: (its runner decides, with the needs' results);
-- otherwise it's skipped, and so on down the run.

ALTER TABLE workflow_runs ADD COLUMN trigger_key text NOT NULL DEFAULT '' CHECK (length(trigger_key) <= 1024),
  ADD COLUMN error text NOT NULL DEFAULT '' CHECK (length(error) <= 4096);
CREATE UNIQUE INDEX workflow_runs_trigger ON workflow_runs (repo_id, trigger_key) WHERE trigger_key <> '';
-- A matrix's jobs share their key (the job's id, which needs: names).
ALTER TABLE workflow_jobs ADD COLUMN if_expr text NOT NULL DEFAULT '' CHECK (length(if_expr) <= 4096),
  DROP CONSTRAINT workflow_jobs_run_id_job_key_key, ADD CONSTRAINT workflow_jobs_run_key_name UNIQUE (run_id, job_key, name);

CREATE TABLE actions_cursors (
  enterprise_id uuid PRIMARY KEY REFERENCES enterprises ON DELETE CASCADE,
  seq           bigint NOT NULL
);
ALTER TABLE actions_cursors ENABLE ROW LEVEL SECURITY;

-- The next events of each enterprise after the trigger worker's cursor.
-- An enterprise seen for the first time starts at its latest event: what
-- happened before Actions existed runs nothing.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_events(lim int)
RETURNS TABLE (enterprise_id uuid, seq bigint, type text, repo_id uuid, actor_id uuid, actor_kind text, payload jsonb,
               at timestamptz, gitdb_id bigint, default_branch text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO actions_cursors (enterprise_id, seq)
  SELECT e.id, coalesce((SELECT max(v.seq) FROM events v WHERE v.enterprise_id = e.id), 0) FROM enterprises e
  ON CONFLICT DO NOTHING;
  RETURN QUERY SELECT x.enterprise_id, x.seq, x.type, x.repo_id, x.actor_id, x.actor_kind, x.payload, x.at,
    coalesce(r.gitdb_id, 0), coalesce(r.default_branch, '')
  FROM actions_cursors c CROSS JOIN LATERAL (
    SELECT v.* FROM events v WHERE v.enterprise_id = c.enterprise_id AND v.seq > c.seq ORDER BY v.seq LIMIT lim) x
    LEFT JOIN repos r ON r.id = x.repo_id AND r.deleted_at IS NULL AND NOT r.archived
  ORDER BY x.enterprise_id, x.seq;
END $$;

CREATE FUNCTION hagane_actions_advance(eid uuid, upto bigint) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE actions_cursors SET seq = greatest(seq, upto) WHERE enterprise_id = eid;
END $$;

-- Posts a job's state as its commit status, unless that's what the
-- context says already. Cron runs post none.
CREATE FUNCTION hagane_actions_status(job bigint, now_at timestamptz) RETURNS void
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
    ('blocked', 'pending', 'Waiting for its needs'), ('queued', 'pending', 'Waiting to run'), ('running', 'pending', 'Running'),
    ('success', 'success', 'Successful in ' || took), ('failure', 'failure', 'Failing after ' || took),
    ('cancelled', 'error', 'Cancelled after ' || took), ('skipped', 'success', 'Skipped')) AS x(k, s, d)
  WHERE x.k = j.status;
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
  PERFORM hagane_push_event(w.repo_id, 'status.created', 'repo.contents.read', NULL,
    jsonb_build_object('sha', w.sha, 'status', jsonb_build_object('context', ctx, 'state', st, 'description', d,
      'target_url', '', 'created_at', now_at)), now_at);
END $$;

-- Queues or skips a run's blocked jobs whose needs are done, until
-- nothing changes, and finishes the run once every job is done.
CREATE FUNCTION hagane_actions_release(run bigint, now_at timestamptz) RETURNS void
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
-- +goose StatementEnd

DROP FUNCTION hagane_actions_create_run(uuid, text, text, text, text, text, text, uuid, text, timestamptz);
DROP FUNCTION hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], timestamptz);

-- Creates a run, unless one with its trigger key exists (then nothing).
-- With an error, the run is made failed, with no jobs.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_create_run(rid uuid, workflow_ text, name_ text, event_ text, ref_ text, sha_ text,
                                          source text, actor uuid, trust_ text, key_ text, error_ text, now_at timestamptz)
RETURNS TABLE (id bigint, number bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE eid uuid; n bigint;
BEGIN
  PERFORM hagane_worker_only();
  SELECT r.enterprise_id INTO eid FROM repos r WHERE r.id = rid AND r.deleted_at IS NULL FOR UPDATE;
  IF eid IS NULL THEN
    RAISE EXCEPTION 'no such repo' USING ERRCODE = 'no_data_found';
  END IF;
  IF key_ <> '' AND EXISTS (SELECT 1 FROM workflow_runs w WHERE w.repo_id = rid AND w.trigger_key = key_) THEN
    RETURN;
  END IF;
  SELECT coalesce(max(w.number), 0) + 1 INTO n FROM workflow_runs w WHERE w.repo_id = rid;
  RETURN QUERY INSERT INTO workflow_runs (enterprise_id, repo_id, number, workflow, name, event, ref, sha, source_sha, actor_id, trust,
                                          trigger_key, error, status, created_at, finished_at)
  VALUES (eid, rid, n, workflow_, name_, event_, ref_, sha_, source, actor, trust_, key_, left(error_, 4096),
          CASE WHEN error_ <> '' THEN 'failure' ELSE 'queued' END, now_at, CASE WHEN error_ <> '' THEN now_at END)
  RETURNING workflow_runs.id, workflow_runs.number;
END $$;

-- Adds a job to a run: queued at once when it needs nothing, else blocked
-- until hagane_actions_release. Posts its pending status.
CREATE FUNCTION hagane_actions_add_job(run bigint, key_ text, name_ text, payload_ bytea, runs_on_ text[], class_ text,
                                       needs_ text[], if_ text, now_at timestamptz)
RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; jid bigint; ready boolean := cardinality(needs_) = 0;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO w FROM workflow_runs WHERE id = run;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such run' USING ERRCODE = 'no_data_found';
  END IF;
  IF w.trust = 'agent' AND class_ <> 'agent' THEN
    RAISE EXCEPTION 'an agent run''s jobs run on agent runners' USING ERRCODE = 'check_violation';
  END IF;
  INSERT INTO workflow_jobs (run_id, enterprise_id, repo_id, job_key, name, payload, runs_on, class, needs, if_expr, status, created_at, queued_at)
  VALUES (run, w.enterprise_id, w.repo_id, key_, name_, payload_, runs_on_, class_, needs_, left(if_, 4096),
          CASE WHEN ready THEN 'queued' ELSE 'blocked' END, now_at, CASE WHEN ready THEN now_at END)
  RETURNING id INTO jid;
  PERFORM hagane_actions_status(jid, now_at);
  IF ready THEN
    PERFORM hagane_actions_bump(w.enterprise_id);
  END IF;
  RETURN jid;
END $$;

-- A task's state from its runner (as in 00053), now posting the job's
-- status and releasing what needs it once it has a result.
CREATE OR REPLACE FUNCTION hagane_runner_update_task(runner bigint, task bigint, result_ text, steps_ jsonb, outputs_ jsonb,
                                                     now_at timestamptz)
RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t job_tasks; j workflow_jobs;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO t FROM job_tasks x WHERE x.id = task AND x.runner_id = runner FOR UPDATE;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such task' USING ERRCODE = 'no_data_found';
  END IF;
  IF t.status <> 'running' THEN
    RETURN t.status;
  END IF;
  UPDATE job_tasks SET steps = steps_, updated_at = now_at WHERE id = task;
  UPDATE workflow_jobs SET outputs = outputs || outputs_ WHERE id = t.job_id;
  IF result_ = '' THEN
    RETURN 'running';
  END IF;
  UPDATE job_tasks SET status = result_, stopped_at = now_at WHERE id = task;
  UPDATE workflow_jobs SET status = result_ WHERE id = t.job_id RETURNING * INTO j;
  PERFORM hagane_actions_status(j.id, now_at);
  PERFORM hagane_actions_release(j.run_id, now_at);
  RETURN result_;
END $$;

-- Taking a job (as in 00053) now posts it running.
CREATE OR REPLACE FUNCTION hagane_runner_take(runner bigint, now_at timestamptz)
RETURNS TABLE (task_id bigint, job_id bigint, attempt int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r runners; j workflow_jobs; tid bigint;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO r FROM runners x WHERE x.id = runner AND x.deleted_at IS NULL;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  IF r.ephemeral AND EXISTS (SELECT 1 FROM job_tasks t WHERE t.runner_id = runner) THEN
    RETURN;
  END IF;
  SELECT * INTO j FROM workflow_jobs q
  WHERE q.status = 'queued' AND q.enterprise_id = r.enterprise_id AND q.class = r.class
    AND cardinality(q.runs_on) > 0 AND q.runs_on <@ r.labels
    AND (CASE WHEN r.repo_id IS NOT NULL THEN q.repo_id = r.repo_id
              WHEN r.org_id IS NOT NULL THEN q.repo_id IN (SELECT p.id FROM repos p WHERE p.org_id = r.org_id)
              ELSE true END)
  ORDER BY q.queued_at, q.id
  LIMIT 1 FOR UPDATE SKIP LOCKED;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  UPDATE workflow_jobs SET status = 'running', attempts = attempts + 1 WHERE id = j.id;
  INSERT INTO job_tasks (job_id, enterprise_id, repo_id, attempt, runner_id, started_at, updated_at)
  VALUES (j.id, j.enterprise_id, j.repo_id, j.attempts + 1, runner, now_at, now_at) RETURNING id INTO tid;
  UPDATE workflow_runs SET status = 'running', started_at = coalesce(started_at, now_at) WHERE id = j.run_id AND status = 'queued';
  PERFORM hagane_actions_status(j.id, now_at);
  PERFORM hagane_actions_bump(j.enterprise_id);
  RETURN QUERY SELECT tid, j.id, j.attempts + 1;
END $$;

-- Removing a runner (as in 00053) now finishes what it was running:
-- cancelled, posted, released.
CREATE OR REPLACE FUNCTION hagane_delete_runner(oid uuid, rid uuid, runner bigint, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); r runners; j workflow_jobs;
BEGIN
  SELECT * INTO r FROM runners WHERE id = runner AND deleted_at IS NULL
    AND (CASE WHEN rid IS NOT NULL THEN repo_id = rid ELSE org_id = oid AND repo_id IS NULL END) FOR UPDATE;
  IF NOT FOUND OR NOT hagane_runners_scope_ok(me, r.enterprise_id, r.org_id, r.repo_id) THEN
    RETURN false;
  END IF;
  UPDATE runners SET deleted_at = now_at WHERE id = runner;
  FOR j IN UPDATE workflow_jobs SET status = 'cancelled' WHERE status = 'running'
             AND id IN (SELECT t.job_id FROM job_tasks t WHERE t.runner_id = runner AND t.status = 'running') RETURNING * LOOP
    UPDATE job_tasks SET status = 'cancelled', stopped_at = now_at, updated_at = now_at WHERE job_id = j.id AND status = 'running';
    PERFORM hagane_actions_status(j.id, now_at);
    PERFORM hagane_actions_release(j.run_id, now_at);
  END LOOP;
  RETURN true;
END $$;
-- +goose StatementEnd

-- The results and outputs of a task's job's needs, for its runner: a
-- matrix's, one row each.
CREATE FUNCTION hagane_task_needs(runner bigint, task bigint)
RETURNS TABLE (job_key text, status text, outputs jsonb)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT n.job_key, n.status, n.outputs FROM job_tasks t JOIN workflow_jobs j ON j.id = t.job_id
    JOIN workflow_jobs n ON n.run_id = j.run_id AND n.job_key = ANY(j.needs)
  WHERE t.id = task AND t.runner_id = runner AND hagane_current_principal() IS NULL
$$;

REVOKE ALL ON FUNCTION hagane_actions_events(int), hagane_actions_advance(uuid, bigint), hagane_actions_status(bigint, timestamptz),
  hagane_actions_release(bigint, timestamptz),
  hagane_actions_create_run(uuid, text, text, text, text, text, text, uuid, text, text, text, timestamptz),
  hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], text, timestamptz), hagane_task_needs(bigint, bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_events(int), hagane_actions_advance(uuid, bigint),
  hagane_actions_create_run(uuid, text, text, text, text, text, text, uuid, text, text, text, timestamptz),
  hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], text, timestamptz), hagane_task_needs(bigint, bigint) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_task_needs(bigint, bigint);
DROP FUNCTION hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], text, timestamptz);
DROP FUNCTION hagane_actions_create_run(uuid, text, text, text, text, text, text, uuid, text, text, text, timestamptz);
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_create_run(rid uuid, workflow_ text, name_ text, event_ text, ref_ text, sha_ text,
                                          source text, actor uuid, trust_ text, now_at timestamptz)
RETURNS TABLE (id bigint, number bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE eid uuid; n bigint;
BEGIN
  PERFORM hagane_worker_only();
  SELECT r.enterprise_id INTO eid FROM repos r WHERE r.id = rid AND r.deleted_at IS NULL FOR UPDATE;
  IF eid IS NULL THEN
    RAISE EXCEPTION 'no such repo' USING ERRCODE = 'no_data_found';
  END IF;
  SELECT coalesce(max(w.number), 0) + 1 INTO n FROM workflow_runs w WHERE w.repo_id = rid;
  RETURN QUERY INSERT INTO workflow_runs (enterprise_id, repo_id, number, workflow, name, event, ref, sha, source_sha, actor_id, trust, created_at)
  VALUES (eid, rid, n, workflow_, name_, event_, ref_, sha_, source, actor, trust_, now_at)
  RETURNING workflow_runs.id, workflow_runs.number;
END $$;

CREATE FUNCTION hagane_actions_add_job(run bigint, key_ text, name_ text, payload_ bytea, runs_on_ text[], class_ text,
                                       needs_ text[], now_at timestamptz)
RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; jid bigint; ready boolean := cardinality(needs_) = 0;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO w FROM workflow_runs WHERE id = run;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such run' USING ERRCODE = 'no_data_found';
  END IF;
  IF w.trust = 'agent' AND class_ <> 'agent' THEN
    RAISE EXCEPTION 'an agent run''s jobs run on agent runners' USING ERRCODE = 'check_violation';
  END IF;
  INSERT INTO workflow_jobs (run_id, enterprise_id, repo_id, job_key, name, payload, runs_on, class, needs, status, created_at, queued_at)
  VALUES (run, w.enterprise_id, w.repo_id, key_, name_, payload_, runs_on_, class_, needs_,
          CASE WHEN ready THEN 'queued' ELSE 'blocked' END, now_at, CASE WHEN ready THEN now_at END)
  RETURNING id INTO jid;
  IF ready THEN
    PERFORM hagane_actions_bump(w.enterprise_id);
  END IF;
  RETURN jid;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_actions_create_run(uuid, text, text, text, text, text, text, uuid, text, timestamptz),
  hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_create_run(uuid, text, text, text, text, text, text, uuid, text, timestamptz),
  hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], timestamptz) TO hagane_app;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_runner_update_task(runner bigint, task bigint, result_ text, steps_ jsonb, outputs_ jsonb,
                                          now_at timestamptz)
RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t job_tasks; j workflow_jobs; pending int; failed int; cancelled int;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO t FROM job_tasks x WHERE x.id = task AND x.runner_id = runner FOR UPDATE;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such task' USING ERRCODE = 'no_data_found';
  END IF;
  IF t.status <> 'running' THEN
    RETURN t.status;
  END IF;
  UPDATE job_tasks SET steps = steps_, updated_at = now_at WHERE id = task;
  UPDATE workflow_jobs SET outputs = outputs || outputs_ WHERE id = t.job_id;
  IF result_ = '' THEN
    RETURN 'running';
  END IF;
  UPDATE job_tasks SET status = result_, stopped_at = now_at WHERE id = task;
  UPDATE workflow_jobs SET status = result_ WHERE id = t.job_id RETURNING * INTO j;
  SELECT count(*) FILTER (WHERE status IN ('blocked', 'queued', 'running')),
         count(*) FILTER (WHERE status = 'failure'), count(*) FILTER (WHERE status = 'cancelled')
  INTO pending, failed, cancelled FROM workflow_jobs WHERE run_id = j.run_id;
  IF pending = 0 THEN
    UPDATE workflow_runs SET finished_at = now_at,
      status = CASE WHEN failed > 0 THEN 'failure' WHEN cancelled > 0 THEN 'cancelled' ELSE 'success' END
    WHERE id = j.run_id;
  END IF;
  RETURN result_;
END $$;

CREATE OR REPLACE FUNCTION hagane_runner_take(runner bigint, now_at timestamptz)
RETURNS TABLE (task_id bigint, job_id bigint, attempt int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r runners; j workflow_jobs; tid bigint;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO r FROM runners x WHERE x.id = runner AND x.deleted_at IS NULL;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  IF r.ephemeral AND EXISTS (SELECT 1 FROM job_tasks t WHERE t.runner_id = runner) THEN
    RETURN; -- an ephemeral runner takes one task
  END IF;
  SELECT * INTO j FROM workflow_jobs q
  WHERE q.status = 'queued' AND q.enterprise_id = r.enterprise_id AND q.class = r.class
    AND cardinality(q.runs_on) > 0 AND q.runs_on <@ r.labels
    AND (CASE WHEN r.repo_id IS NOT NULL THEN q.repo_id = r.repo_id
              WHEN r.org_id IS NOT NULL THEN q.repo_id IN (SELECT p.id FROM repos p WHERE p.org_id = r.org_id)
              ELSE true END)
  ORDER BY q.queued_at, q.id
  LIMIT 1 FOR UPDATE SKIP LOCKED;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  UPDATE workflow_jobs SET status = 'running', attempts = attempts + 1 WHERE id = j.id;
  INSERT INTO job_tasks (job_id, enterprise_id, repo_id, attempt, runner_id, started_at, updated_at)
  VALUES (j.id, j.enterprise_id, j.repo_id, j.attempts + 1, runner, now_at, now_at) RETURNING id INTO tid;
  UPDATE workflow_runs SET status = 'running', started_at = coalesce(started_at, now_at) WHERE id = j.run_id AND status = 'queued';
  PERFORM hagane_actions_bump(j.enterprise_id);
  RETURN QUERY SELECT tid, j.id, j.attempts + 1;
END $$;

CREATE OR REPLACE FUNCTION hagane_delete_runner(oid uuid, rid uuid, runner bigint, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); r runners;
BEGIN
  SELECT * INTO r FROM runners WHERE id = runner AND deleted_at IS NULL
    AND (CASE WHEN rid IS NOT NULL THEN repo_id = rid ELSE org_id = oid AND repo_id IS NULL END) FOR UPDATE;
  IF NOT FOUND OR NOT hagane_runners_scope_ok(me, r.enterprise_id, r.org_id, r.repo_id) THEN
    RETURN false;
  END IF;
  UPDATE runners SET deleted_at = now_at WHERE id = runner;
  UPDATE job_tasks SET status = 'cancelled', stopped_at = now_at, updated_at = now_at WHERE runner_id = runner AND status = 'running';
  UPDATE workflow_jobs j SET status = 'cancelled' FROM job_tasks t
  WHERE t.runner_id = runner AND t.job_id = j.id AND t.stopped_at = now_at AND j.status = 'running';
  RETURN true;
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_actions_release(bigint, timestamptz);
DROP FUNCTION hagane_actions_status(bigint, timestamptz);
DROP FUNCTION hagane_actions_advance(uuid, bigint);
DROP FUNCTION hagane_actions_events(int);
DROP TABLE actions_cursors;
DROP INDEX workflow_runs_trigger;
ALTER TABLE workflow_jobs DROP CONSTRAINT workflow_jobs_run_key_name, DROP COLUMN if_expr,
  ADD CONSTRAINT workflow_jobs_run_id_job_key_key UNIQUE (run_id, job_key);
ALTER TABLE workflow_runs DROP COLUMN error, DROP COLUMN trigger_key;
