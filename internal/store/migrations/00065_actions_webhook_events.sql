-- +goose Up
-- workflow_run and workflow_job events (S4 A8): an outbox event each time
-- a run or a job changes status, however it does (a runner, a cancel,
-- approval, housekeeping), so webhooks (Woodpecker, Argo CD, chat bots)
-- can follow CI. The types and payloads follow GitHub's webhooks:
--
--   workflow_run.requested, .in_progress, .completed
--   workflow_job.waiting, .queued, .in_progress, .completed
--
-- with GitHub's status (requested, waiting, queued, in_progress,
-- completed) and conclusion (success, failure, cancelled, skipped) in the
-- payload. A job waiting on its needs ('blocked') has no event yet.
-- They take repo.actions.read to read, and come from Hagane itself.

-- +goose StatementBegin
CREATE FUNCTION hagane_actions_run_json(w workflow_runs) RETURNS jsonb
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT jsonb_build_object(
    'id', w.id, 'run_number', w.number, 'run_attempt', w.attempt, 'name', w.name, 'path', w.workflow,
    'event', w.event, 'head_sha', w.sha, 'source_sha', w.source_sha,
    'head_branch', CASE WHEN w.ref LIKE 'refs/heads/%' THEN substr(w.ref, 12) WHEN w.ref LIKE 'refs/tags/%' THEN substr(w.ref, 11) ELSE w.ref END,
    'ref', w.ref, 'trust', w.trust,
    'status', CASE w.status WHEN 'waiting' THEN 'waiting' WHEN 'queued' THEN 'queued' WHEN 'running' THEN 'in_progress' ELSE 'completed' END,
    'conclusion', CASE WHEN w.status IN ('success', 'failure', 'cancelled', 'skipped') THEN w.status END,
    'actor', (SELECT p.login FROM principals p WHERE p.id = w.actor_id),
    'created_at', w.created_at, 'run_started_at', w.started_at, 'completed_at', w.finished_at)
$$;

CREATE FUNCTION hagane_actions_run_changed() RETURNS trigger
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

CREATE FUNCTION hagane_actions_job_changed() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; t record; action text; at_ timestamptz;
BEGIN
  IF NEW.status = 'blocked' OR (TG_OP = 'UPDATE' AND NEW.status = OLD.status) THEN
    RETURN NULL;
  END IF;
  SELECT * INTO w FROM workflow_runs WHERE id = NEW.run_id;
  SELECT jt.id, jt.attempt, jt.started_at, jt.stopped_at, r.id AS runner_id, r.name AS runner_name, r.labels
    INTO t FROM job_tasks jt JOIN runners r ON r.id = jt.runner_id
    WHERE jt.job_id = NEW.id ORDER BY jt.attempt DESC LIMIT 1;
  action := CASE NEW.status WHEN 'waiting' THEN 'waiting' WHEN 'queued' THEN 'queued' WHEN 'running' THEN 'in_progress'
    ELSE 'completed' END;
  at_ := CASE action WHEN 'queued' THEN coalesce(NEW.queued_at, statement_timestamp())
    WHEN 'in_progress' THEN coalesce(t.started_at, statement_timestamp())
    WHEN 'completed' THEN coalesce(CASE WHEN NEW.status <> 'skipped' THEN t.stopped_at END, statement_timestamp())
    ELSE statement_timestamp() END;
  PERFORM hagane_actions_event(NEW.repo_id, 'workflow_job.' || action, 'repo.actions.read',
    jsonb_build_object('action', action,
      'workflow_job', jsonb_build_object(
        'id', NEW.id, 'run_id', NEW.run_id, 'run_number', w.number, 'run_attempt', w.attempt,
        'name', NEW.name, 'job_key', NEW.job_key, 'workflow_name', w.name, 'path', w.workflow,
        'head_sha', w.sha, 'head_branch', CASE WHEN w.ref LIKE 'refs/heads/%' THEN substr(w.ref, 12) ELSE w.ref END,
        'status', CASE action WHEN 'completed' THEN 'completed' ELSE action END,
        'conclusion', CASE WHEN NEW.status IN ('success', 'failure', 'cancelled', 'skipped') THEN NEW.status END,
        'labels', to_jsonb(NEW.runs_on), 'class', NEW.class,
        'runner_id', CASE WHEN action IN ('in_progress', 'completed') THEN t.runner_id END,
        'runner_name', CASE WHEN action IN ('in_progress', 'completed') THEN t.runner_name END,
        'created_at', NEW.created_at, 'started_at', t.started_at,
        'completed_at', CASE WHEN action = 'completed' THEN at_ END),
      'workflow_run', jsonb_build_object('id', w.id, 'run_number', w.number, 'name', w.name, 'path', w.workflow)),
    at_);
  RETURN NULL;
END $$;
-- +goose StatementEnd

CREATE TRIGGER workflow_runs_event AFTER INSERT OR UPDATE OF status ON workflow_runs
  FOR EACH ROW EXECUTE FUNCTION hagane_actions_run_changed();
CREATE TRIGGER workflow_jobs_event AFTER INSERT OR UPDATE OF status ON workflow_jobs
  FOR EACH ROW EXECUTE FUNCTION hagane_actions_job_changed();

REVOKE ALL ON FUNCTION hagane_actions_run_json(workflow_runs), hagane_actions_run_changed(), hagane_actions_job_changed() FROM PUBLIC;

-- +goose Down
DROP TRIGGER workflow_jobs_event ON workflow_jobs;
DROP TRIGGER workflow_runs_event ON workflow_runs;
DROP FUNCTION hagane_actions_job_changed();
DROP FUNCTION hagane_actions_run_changed();
DROP FUNCTION hagane_actions_run_json(workflow_runs);
