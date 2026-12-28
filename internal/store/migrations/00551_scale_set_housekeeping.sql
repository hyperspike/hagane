-- +goose Up
-- Housekeeping removes a registered scale set a week after its lease ran
-- out (docs/design/runner-autoscaling.md, decision 9): its scaler is gone,
-- and it was already counted for nothing. 00278's function otherwise; the
-- removals aren't counted, so its result is unchanged.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_actions_housekeep(now_at timestamptz, lim int)
RETURNS TABLE (zombies int, timed_out int, abandoned int, runners int, artifacts int, runs int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x record; z int := 0; o int := 0; a int := 0; rn int := 0; ar int := 0; ru int := 0;
BEGIN
  PERFORM hagane_worker_only();
  IF NOT pg_try_advisory_xact_lock(hashtext('hagane_actions_housekeep')) THEN
    RETURN;
  END IF;
  FOR x IN SELECT t.id FROM job_tasks t WHERE t.status = 'running' AND t.updated_at < now_at - interval '10 minutes'
           ORDER BY t.id LIMIT lim FOR UPDATE SKIP LOCKED LOOP
    PERFORM hagane_actions_stop_task(x.id, 'failure', now_at);
    z := z + 1;
  END LOOP;
  FOR x IN SELECT t.id FROM job_tasks t JOIN workflow_jobs j ON j.id = t.job_id
           WHERE t.status = 'running' AND t.started_at < now_at - make_interval(mins => j.timeout_minutes)
           ORDER BY t.id LIMIT lim FOR UPDATE OF t SKIP LOCKED LOOP
    PERFORM hagane_actions_stop_task(x.id, 'failure', now_at);
    o := o + 1;
  END LOOP;
  FOR x IN SELECT j.id, j.run_id FROM workflow_jobs j WHERE j.status = 'queued' AND j.queued_at < now_at - interval '24 hours'
           -- a deployment waiting for a review waits 30 days (hagane_deployments_settle)
           AND NOT EXISTS (SELECT 1 FROM deployments d WHERE d.id = j.deployment_id AND d.state = 'waiting')
           ORDER BY j.id LIMIT lim FOR UPDATE SKIP LOCKED LOOP
    UPDATE workflow_jobs SET status = 'cancelled' WHERE id = x.id;
    PERFORM hagane_actions_status(x.id, now_at);
    PERFORM hagane_actions_release(x.run_id, now_at);
    a := a + 1;
  END LOOP;
  WITH gone AS (
    UPDATE runners r SET deleted_at = now_at
    WHERE r.id IN (SELECT q.id FROM runners q WHERE q.deleted_at IS NULL
                     AND NOT EXISTS (SELECT 1 FROM job_tasks t WHERE t.runner_id = q.id AND t.status = 'running')
                     AND ((q.ephemeral AND EXISTS (SELECT 1 FROM job_tasks t WHERE t.runner_id = q.id))
                          OR coalesce(q.last_seen_at, q.created_at) < now_at - interval '14 days')
                   ORDER BY q.id LIMIT lim)
    RETURNING 1)
  SELECT count(*) INTO rn FROM gone;
  -- A scale set whose lease ran out a week ago (00550): its scaler is gone.
  DELETE FROM runner_scale_sets s
  WHERE s.id IN (SELECT y.id FROM runner_scale_sets y WHERE y.lease_expires_at < now_at - interval '7 days'
                 ORDER BY y.id LIMIT lim);
  WITH gone AS (
    DELETE FROM workflow_artifacts w
    WHERE w.id IN (SELECT y.id FROM workflow_artifacts y LEFT JOIN job_tasks t ON t.id = y.task_id
                   WHERE y.expires_at <= now_at
                      OR (y.status = 'pending' AND (t.id IS NULL OR t.status <> 'running'))
                   ORDER BY y.id LIMIT lim)
    RETURNING 1)
  SELECT count(*) INTO ar FROM gone;
  WITH gone AS (
    DELETE FROM workflow_runs w
    WHERE w.id IN (SELECT y.id FROM workflow_runs y JOIN repos p ON p.id = y.repo_id
                   WHERE y.finished_at < now_at - interval '365 days'
                     AND NOT hagane_hold_covers(p.enterprise_id, p.org_id, p.id)
                   ORDER BY y.id LIMIT lim)
    RETURNING 1)
  SELECT count(*) INTO ru FROM gone;
  RETURN QUERY SELECT z, o, a, rn, ar, ru;
END $$;
-- +goose StatementEnd


-- +goose Down
-- 00278's.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_actions_housekeep(now_at timestamptz, lim int)
RETURNS TABLE (zombies int, timed_out int, abandoned int, runners int, artifacts int, runs int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x record; z int := 0; o int := 0; a int := 0; rn int := 0; ar int := 0; ru int := 0;
BEGIN
  PERFORM hagane_worker_only();
  IF NOT pg_try_advisory_xact_lock(hashtext('hagane_actions_housekeep')) THEN
    RETURN;
  END IF;
  FOR x IN SELECT t.id FROM job_tasks t WHERE t.status = 'running' AND t.updated_at < now_at - interval '10 minutes'
           ORDER BY t.id LIMIT lim FOR UPDATE SKIP LOCKED LOOP
    PERFORM hagane_actions_stop_task(x.id, 'failure', now_at);
    z := z + 1;
  END LOOP;
  FOR x IN SELECT t.id FROM job_tasks t JOIN workflow_jobs j ON j.id = t.job_id
           WHERE t.status = 'running' AND t.started_at < now_at - make_interval(mins => j.timeout_minutes)
           ORDER BY t.id LIMIT lim FOR UPDATE OF t SKIP LOCKED LOOP
    PERFORM hagane_actions_stop_task(x.id, 'failure', now_at);
    o := o + 1;
  END LOOP;
  FOR x IN SELECT j.id, j.run_id FROM workflow_jobs j WHERE j.status = 'queued' AND j.queued_at < now_at - interval '24 hours'
           -- a deployment waiting for a review waits 30 days (hagane_deployments_settle)
           AND NOT EXISTS (SELECT 1 FROM deployments d WHERE d.id = j.deployment_id AND d.state = 'waiting')
           ORDER BY j.id LIMIT lim FOR UPDATE SKIP LOCKED LOOP
    UPDATE workflow_jobs SET status = 'cancelled' WHERE id = x.id;
    PERFORM hagane_actions_status(x.id, now_at);
    PERFORM hagane_actions_release(x.run_id, now_at);
    a := a + 1;
  END LOOP;
  WITH gone AS (
    UPDATE runners r SET deleted_at = now_at
    WHERE r.id IN (SELECT q.id FROM runners q WHERE q.deleted_at IS NULL
                     AND NOT EXISTS (SELECT 1 FROM job_tasks t WHERE t.runner_id = q.id AND t.status = 'running')
                     AND ((q.ephemeral AND EXISTS (SELECT 1 FROM job_tasks t WHERE t.runner_id = q.id))
                          OR coalesce(q.last_seen_at, q.created_at) < now_at - interval '14 days')
                   ORDER BY q.id LIMIT lim)
    RETURNING 1)
  SELECT count(*) INTO rn FROM gone;
  WITH gone AS (
    DELETE FROM workflow_artifacts w
    WHERE w.id IN (SELECT y.id FROM workflow_artifacts y LEFT JOIN job_tasks t ON t.id = y.task_id
                   WHERE y.expires_at <= now_at
                      OR (y.status = 'pending' AND (t.id IS NULL OR t.status <> 'running'))
                   ORDER BY y.id LIMIT lim)
    RETURNING 1)
  SELECT count(*) INTO ar FROM gone;
  WITH gone AS (
    DELETE FROM workflow_runs w
    WHERE w.id IN (SELECT y.id FROM workflow_runs y JOIN repos p ON p.id = y.repo_id
                   WHERE y.finished_at < now_at - interval '365 days'
                     AND NOT hagane_hold_covers(p.enterprise_id, p.org_id, p.id)
                   ORDER BY y.id LIMIT lim)
    RETURNING 1)
  SELECT count(*) INTO ru FROM gone;
  RETURN QUERY SELECT z, o, a, rn, ar, ru;
END $$;
-- +goose StatementEnd

