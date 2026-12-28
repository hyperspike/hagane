-- Files hidden from agents (docs/design/agent-hidden-files.md): check
-- runs' output (title, summary, text), their annotations' titles,
-- messages and details, and their test reports are CI output, as logs are
-- (00480). An agent on a repo that hides files from it reads them only of
-- check runs from its own runs.

-- +goose Up

-- The run whose token posted a check run through the API (an agent's
-- run's job token, say): hagane_caller_run, set by a trigger, so no way of
-- posting leaves it out. A later write by another caller clears it, as the
-- output is then no longer only that run's. An Actions job's check run
-- has its job's run instead.
ALTER TABLE check_runs ADD COLUMN created_run bigint REFERENCES workflow_runs ON DELETE SET NULL;
CREATE INDEX check_runs_created_run ON check_runs (created_run) WHERE created_run IS NOT NULL;

-- +goose StatementBegin
CREATE FUNCTION hagane_check_run_poster() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    NEW.created_run := hagane_caller_run();
  ELSIF NEW.created_run IS NOT NULL AND hagane_caller_run() IS DISTINCT FROM OLD.created_run THEN
    NEW.created_run := NULL;
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER check_runs_poster BEFORE INSERT OR UPDATE ON check_runs
  FOR EACH ROW EXECUTE FUNCTION hagane_check_run_poster();

-- Of check runs ids in repo rid, those whose output the request's caller,
-- an agent, is refused: rid hides files from agents (hagane_agent_ci_hidden
-- says so of any run), and the check run doesn't come from a run that is
-- the agent's own: neither an Actions job's of its run nor posted with its
-- run's token. A check run an app, a bot, a person or the agent's own
-- token posted isn't from its run.
-- +goose StatementBegin
CREATE FUNCTION hagane_agent_checks_hidden(rid uuid, ids uuid[]) RETURNS uuid[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  x record;
  out uuid[] := '{}';
  c record;
BEGIN
  IF NOT hagane_agent_caller() THEN
    RETURN out;
  END IF;
  SELECT h.org_patterns, h.repo_patterns INTO x FROM hagane_agent_hidden_of(rid) h;
  IF cardinality(x.org_patterns) + cardinality(x.repo_patterns) = 0 THEN
    RETURN out;
  END IF;
  FOR c IN SELECT k.id, coalesce(j.run_id, CASE WHEN k.job_id IS NULL THEN k.created_run END) AS run
           FROM check_runs k LEFT JOIN workflow_jobs j ON j.id = k.job_id
           WHERE k.repo_id = rid AND k.id = ANY(ids) LOOP
    IF c.run IS NULL OR hagane_agent_ci_hidden(rid, c.run, NULL, NULL) THEN
      out := out || c.id;
    END IF;
  END LOOP;
  RETURN out;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_check_run_poster(), hagane_agent_checks_hidden(uuid, uuid[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_agent_checks_hidden(uuid, uuid[]) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_agent_checks_hidden(uuid, uuid[]);
DROP TRIGGER check_runs_poster ON check_runs;
DROP FUNCTION hagane_check_run_poster();
ALTER TABLE check_runs DROP COLUMN created_run;
