-- +goose Up
-- S4 A7: Actions housekeeping and retention (docs/design/s4-actions.md
-- §2, §7). One round, hagane_actions_housekeep, run by whichever server
-- takes its lock:
--   - tasks with no word from their runner for 10 minutes fail (zombies),
--     as do tasks past their job's timeout-minutes (6 hours at most);
--   - jobs queued for 24 hours with no runner to take them are cancelled;
--   - ephemeral runners go once their task has ended, and runners unseen
--     for 24 hours go;
--   - expired artifacts go, and pending ones whose task has ended;
--   - runs finished more than 365 days ago go, with their jobs, logs and
--     artifacts, unless a legal hold covers their repo.
-- An artifact block's blob outlives its row only in blob_garbage, which
-- every way a block row goes (a run's or a repo's cascade included) fills,
-- and the worker empties into the blob store.

ALTER TABLE workflow_jobs ADD COLUMN timeout_minutes int NOT NULL DEFAULT 360 CHECK (timeout_minutes BETWEEN 1 AND 360);

CREATE TABLE blob_garbage (
  key text PRIMARY KEY,
  at  timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE blob_garbage ENABLE ROW LEVEL SECURITY; -- no policies: only definers reach it

-- +goose StatementBegin
CREATE FUNCTION hagane_artifact_block_gone() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF TG_OP = 'DELETE' OR OLD.blob_key <> NEW.blob_key THEN
    INSERT INTO blob_garbage (key) VALUES (OLD.blob_key) ON CONFLICT DO NOTHING;
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER artifact_blocks_gone AFTER DELETE OR UPDATE OF blob_key ON artifact_blocks
  FOR EACH ROW EXECUTE FUNCTION hagane_artifact_block_gone();

-- A log written is word from the runner, as an update is: some runners
-- don't send a state while nothing changes.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_log_alive() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  UPDATE job_tasks t SET updated_at = greatest(t.updated_at, now())
  WHERE t.id IN (SELECT DISTINCT n.task_id FROM new_lines n) AND t.status = 'running';
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER job_log_lines_alive AFTER INSERT ON job_log_lines REFERENCING NEW TABLE AS new_lines
  FOR EACH STATEMENT EXECUTE FUNCTION hagane_actions_log_alive();

-- Sets job's timeout-minutes (clamped to 1..360), as it's enqueued.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_job_timeout(job bigint, minutes int) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE workflow_jobs SET timeout_minutes = least(greatest(minutes, 1), 360) WHERE id = job AND status IN ('waiting', 'blocked', 'queued');
END $$;
-- +goose StatementEnd

-- Stops running task t with result_, as its runner finishing it would.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_stop_task(t bigint, result_ text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE jid bigint; rid bigint;
BEGIN
  UPDATE job_tasks SET status = result_, stopped_at = now_at, updated_at = now_at WHERE id = t AND status = 'running'
  RETURNING job_id INTO jid;
  IF jid IS NULL THEN
    RETURN;
  END IF;
  UPDATE workflow_jobs SET status = result_ WHERE id = jid AND status = 'running' RETURNING run_id INTO rid;
  IF rid IS NOT NULL THEN
    PERFORM hagane_actions_status(jid, now_at);
    PERFORM hagane_actions_release(rid, now_at);
  END IF;
END $$;
-- +goose StatementEnd

-- One housekeeping round, unless another server is having one. Each kind
-- is done for at most lim rows a round.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_housekeep(now_at timestamptz, lim int)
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
                          OR coalesce(q.last_seen_at, q.created_at) < now_at - interval '24 hours')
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

-- Blobs to delete from the store, oldest first.
-- +goose StatementBegin
CREATE FUNCTION hagane_blob_garbage(lim int) RETURNS TABLE (key text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT g.key FROM blob_garbage g ORDER BY g.at, g.key LIMIT lim;
END $$;
-- +goose StatementEnd

-- Forgets blobs the store has deleted.
-- +goose StatementBegin
CREATE FUNCTION hagane_blob_garbage_done(keys text[]) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  DELETE FROM blob_garbage WHERE key = ANY(keys);
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_actions_job_timeout(bigint, int), hagane_actions_stop_task(bigint, text, timestamptz),
  hagane_actions_housekeep(timestamptz, int), hagane_blob_garbage(int), hagane_blob_garbage_done(text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_job_timeout(bigint, int), hagane_actions_housekeep(timestamptz, int),
  hagane_blob_garbage(int), hagane_blob_garbage_done(text[]) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_blob_garbage_done(text[]);
DROP FUNCTION hagane_blob_garbage(int);
DROP FUNCTION hagane_actions_housekeep(timestamptz, int);
DROP FUNCTION hagane_actions_stop_task(bigint, text, timestamptz);
DROP FUNCTION hagane_actions_job_timeout(bigint, int);
DROP TRIGGER job_log_lines_alive ON job_log_lines;
DROP FUNCTION hagane_actions_log_alive();
DROP TRIGGER artifact_blocks_gone ON artifact_blocks;
DROP FUNCTION hagane_artifact_block_gone();
DROP TABLE blob_garbage;
ALTER TABLE workflow_jobs DROP COLUMN timeout_minutes;
