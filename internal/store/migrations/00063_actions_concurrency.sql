-- +goose Up
-- S4 A7: concurrency (docs/design/s4-actions.md §7), on the workflow or
-- the job, as GitHub has it. A repo's group runs one run (or job) at a
-- time and keeps one waiting: one entering it cancels the one waiting,
-- and with cancel-in-progress the one running too. hagane_runner_take
-- skips a job whose group is busy; a run or job leaving its group moves
-- the tasks version, so runners ask again.

ALTER TABLE workflow_runs ADD COLUMN concurrency_group text NOT NULL DEFAULT '' CHECK (length(concurrency_group) <= 400),
  ADD COLUMN concurrency_cancel boolean NOT NULL DEFAULT false;
ALTER TABLE workflow_jobs ADD COLUMN concurrency_group text NOT NULL DEFAULT '' CHECK (length(concurrency_group) <= 400),
  ADD COLUMN concurrency_cancel boolean NOT NULL DEFAULT false;
CREATE INDEX workflow_runs_concurrency ON workflow_runs (repo_id, concurrency_group)
  WHERE concurrency_group <> '' AND status IN ('waiting', 'queued', 'running');
CREATE INDEX workflow_jobs_concurrency ON workflow_jobs (repo_id, concurrency_group)
  WHERE concurrency_group <> '' AND status IN ('queued', 'running');

-- Cancels job, with its running task, and moves its run on.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_cancel_job(job bigint, now_at timestamptz) RETURNS void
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
-- +goose StatementEnd

-- Puts run in its repo's group: the run waiting there is cancelled, and
-- with cancel the one running too. Before its jobs are added.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_run_concurrency(run bigint, grp text, cancel boolean, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; o record; j record;
BEGIN
  PERFORM hagane_worker_only();
  UPDATE workflow_runs SET concurrency_group = grp, concurrency_cancel = cancel AND grp <> '' WHERE id = run RETURNING * INTO w;
  IF w.id IS NULL OR grp = '' THEN
    RETURN;
  END IF;
  FOR o IN SELECT x.id FROM workflow_runs x
           WHERE x.repo_id = w.repo_id AND x.concurrency_group = grp AND x.id <> run
             AND (x.status IN ('waiting', 'queued') OR (cancel AND x.status = 'running'))
           ORDER BY x.id FOR UPDATE LOOP
    -- The jobs not yet running first, so none is released (skipped) by
    -- its needs' cancelling.
    FOR j IN SELECT y.id FROM workflow_jobs y WHERE y.run_id = o.id AND y.status IN ('waiting', 'blocked', 'queued', 'running')
             ORDER BY y.status = 'running', y.id LOOP
      PERFORM hagane_actions_cancel_job(j.id, now_at);
    END LOOP;
    UPDATE workflow_runs SET status = 'cancelled', finished_at = coalesce(finished_at, now_at)
    WHERE id = o.id AND status IN ('waiting', 'queued', 'running');
  END LOOP;
END $$;
-- +goose StatementEnd

-- A job entering its group (queued): the job waiting there is cancelled,
-- and with its cancel-in-progress the one running too.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_job_enter(job bigint, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE j workflow_jobs; o record;
BEGIN
  SELECT * INTO j FROM workflow_jobs WHERE id = job;
  IF j.concurrency_group = '' OR j.status <> 'queued' THEN
    RETURN;
  END IF;
  FOR o IN SELECT x.id FROM workflow_jobs x
           WHERE x.repo_id = j.repo_id AND x.concurrency_group = j.concurrency_group AND x.id <> job
             AND (x.status = 'queued' OR (j.concurrency_cancel AND x.status = 'running'))
           ORDER BY x.id FOR UPDATE LOOP
    PERFORM hagane_actions_cancel_job(o.id, now_at);
  END LOOP;
END $$;
-- +goose StatementEnd

-- Sets job's group, as it's added; a job queued at once enters it now.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_job_concurrency(job bigint, grp text, cancel boolean, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE workflow_jobs SET concurrency_group = grp, concurrency_cancel = cancel AND grp <> ''
  WHERE id = job AND status IN ('waiting', 'blocked', 'queued');
  PERFORM hagane_actions_job_enter(job, now_at);
END $$;
-- +goose StatementEnd

-- A job of a group queued later (its needs met, a rerun) enters it then.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_job_queued() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_actions_job_enter(NEW.id, coalesce(NEW.queued_at, now()));
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER workflow_jobs_queued AFTER UPDATE OF status ON workflow_jobs
  FOR EACH ROW WHEN (NEW.status = 'queued' AND OLD.status <> 'queued' AND NEW.concurrency_group <> '')
  EXECUTE FUNCTION hagane_actions_job_queued();

-- A run or job leaving its group lets the one waiting be taken.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_group_freed() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_actions_bump(NEW.enterprise_id);
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER workflow_runs_group_freed AFTER UPDATE OF status ON workflow_runs
  FOR EACH ROW WHEN (NEW.concurrency_group <> '' AND OLD.status IN ('queued', 'running')
                     AND NEW.status NOT IN ('waiting', 'queued', 'running'))
  EXECUTE FUNCTION hagane_actions_group_freed();
CREATE TRIGGER workflow_jobs_group_freed AFTER UPDATE OF status ON workflow_jobs
  FOR EACH ROW WHEN (NEW.concurrency_group <> '' AND OLD.status = 'running' AND NEW.status <> 'running')
  EXECUTE FUNCTION hagane_actions_group_freed();

-- 00054's, skipping jobs whose group is busy.
-- +goose StatementBegin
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
    -- Concurrency: none while another run of its run's group, or another
    -- job of its own group, is running.
    AND NOT EXISTS (SELECT 1 FROM workflow_runs w1 JOIN workflow_runs w2
                      ON w2.repo_id = w1.repo_id AND w2.concurrency_group = w1.concurrency_group AND w2.id <> w1.id
                    WHERE w1.id = q.run_id AND w1.concurrency_group <> '' AND w2.status = 'running')
    AND NOT EXISTS (SELECT 1 FROM workflow_jobs j2
                    WHERE q.concurrency_group <> '' AND j2.repo_id = q.repo_id AND j2.concurrency_group = q.concurrency_group
                      AND j2.id <> q.id AND j2.status = 'running')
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
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_actions_cancel_job(bigint, timestamptz), hagane_actions_job_enter(bigint, timestamptz),
  hagane_actions_run_concurrency(bigint, text, boolean, timestamptz),
  hagane_actions_job_concurrency(bigint, text, boolean, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_run_concurrency(bigint, text, boolean, timestamptz),
  hagane_actions_job_concurrency(bigint, text, boolean, timestamptz) TO hagane_app;

-- +goose Down
-- +goose StatementBegin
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
-- +goose StatementEnd
DROP TRIGGER workflow_jobs_group_freed ON workflow_jobs;
DROP TRIGGER workflow_runs_group_freed ON workflow_runs;
DROP FUNCTION hagane_actions_group_freed();
DROP TRIGGER workflow_jobs_queued ON workflow_jobs;
DROP FUNCTION hagane_actions_job_queued();
DROP FUNCTION hagane_actions_job_concurrency(bigint, text, boolean, timestamptz);
DROP FUNCTION hagane_actions_job_enter(bigint, timestamptz);
DROP FUNCTION hagane_actions_run_concurrency(bigint, text, boolean, timestamptz);
DROP FUNCTION hagane_actions_cancel_job(bigint, timestamptz);
ALTER TABLE workflow_jobs DROP COLUMN concurrency_group, DROP COLUMN concurrency_cancel;
ALTER TABLE workflow_runs DROP COLUMN concurrency_group, DROP COLUMN concurrency_cancel;
