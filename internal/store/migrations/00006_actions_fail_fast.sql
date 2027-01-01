-- A matrix's strategy.fail-fast (docs/design/s4-actions.md): it's on by
-- default, and when one of a matrix's jobs fails, the jobs of the same
-- matrix that are still waiting, blocked, queued or running are
-- cancelled, as on GitHub. The
-- parser knows the matrix; workflow_jobs.fail_fast records it for each
-- of its jobs, and a trigger on the job's failure does the cancelling,
-- whichever path failed it: the runner's result, a timeout, a lost
-- runner or a rejected deployment.
--
-- Siblings are the jobs of the same run and call (parent_id) with the
-- same job_key: a matrix's jobs share their key, each with its own name.

-- +goose Up
-- +goose StatementBegin
ALTER TABLE workflow_jobs ADD COLUMN fail_fast boolean NOT NULL DEFAULT false;

CREATE FUNCTION hagane_actions_job_fail_fast(job bigint) RETURNS void
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE workflow_jobs SET fail_fast = true WHERE id = job AND status IN ('waiting', 'blocked', 'queued');
END $$;

-- The failed job's siblings, those not yet running first (so none is
-- skipped for its needs' cancelling while another still runs), at the
-- time its task stopped.
CREATE FUNCTION hagane_actions_failed_fast() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
DECLARE s record; at timestamptz;
BEGIN
  SELECT coalesce(max(t.stopped_at), now()) INTO at FROM job_tasks t WHERE t.job_id = NEW.id;
  FOR s IN SELECT x.id FROM workflow_jobs x
           WHERE x.run_id = NEW.run_id AND x.parent_id IS NOT DISTINCT FROM NEW.parent_id AND x.job_key = NEW.job_key
             AND x.id <> NEW.id AND x.status IN ('waiting', 'blocked', 'queued', 'running')
           ORDER BY x.status = 'running', x.id LOOP
    PERFORM hagane_actions_cancel_job(s.id, at);
  END LOOP;
  RETURN NULL;
END $$;

CREATE TRIGGER workflow_jobs_fail_fast AFTER UPDATE OF status ON workflow_jobs FOR EACH ROW
  WHEN (NEW.fail_fast AND NEW.status = 'failure' AND OLD.status IS DISTINCT FROM 'failure')
  EXECUTE FUNCTION hagane_actions_failed_fast();

REVOKE ALL ON FUNCTION hagane_actions_job_fail_fast(bigint) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_actions_failed_fast() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_job_fail_fast(bigint) TO hagane_app;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TRIGGER IF EXISTS workflow_jobs_fail_fast ON workflow_jobs;
DROP FUNCTION IF EXISTS hagane_actions_failed_fast(), hagane_actions_job_fail_fast(bigint);
ALTER TABLE workflow_jobs DROP COLUMN IF EXISTS fail_fast;
-- +goose StatementEnd
