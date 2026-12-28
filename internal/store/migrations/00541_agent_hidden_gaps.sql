-- Files hidden from agents, the gaps 00460 left (docs/design/agent-hidden-files.md):
-- CI logs, summaries and artifacts of runs that aren't an agent's own,
-- and the merge queue's second check for an entry an agent's run put
-- there with its job token.

-- +goose Up

-- The run the request's credential belongs to: a job token's run, or the
-- run of the agent task whose token it is. Null for any other caller.
CREATE FUNCTION hagane_caller_run() RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(
    (SELECT j.run_id FROM credentials c JOIN job_tasks t ON t.id = c.task_id JOIN workflow_jobs j ON j.id = t.job_id
     WHERE c.id = hagane_current_credential()),
    (SELECT a.run_id FROM agent_tasks a WHERE a.credential_id = hagane_current_credential() AND a.run_id IS NOT NULL))
$$;

-- Whether the request's caller, an agent, is refused the logs, summaries
-- and artifacts of a run of repo rid (named by the run, one of its jobs or
-- one of its artifacts) because rid hides files from agents and the run
-- isn't the agent's own. A person's run, or another agent's, can print a
-- hidden file. An agent's own runs are the run whose job token it holds,
-- its task's run for a task's token, and for the agent's own token the
-- runs of its tasks.
-- +goose StatementBegin
CREATE FUNCTION hagane_agent_ci_hidden(rid uuid, rn bigint, jb bigint, art bigint) RETURNS boolean
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r bigint := rn;
  x record;
BEGIN
  IF NOT hagane_agent_caller() THEN
    RETURN false;
  END IF;
  SELECT h.org_patterns, h.repo_patterns INTO x FROM hagane_agent_hidden_of(rid) h;
  IF cardinality(x.org_patterns) + cardinality(x.repo_patterns) = 0 THEN
    RETURN false;
  END IF;
  IF r IS NULL AND jb IS NOT NULL THEN
    SELECT j.run_id INTO r FROM workflow_jobs j WHERE j.id = jb AND j.repo_id = rid;
  END IF;
  IF r IS NULL AND art IS NOT NULL THEN
    SELECT a.run_id INTO r FROM workflow_artifacts a WHERE a.id = art AND a.repo_id = rid;
  END IF;
  IF r IS NULL OR NOT EXISTS (SELECT 1 FROM workflow_runs w WHERE w.id = r AND w.repo_id = rid) THEN
    RETURN false; -- not there: the read itself answers 404
  END IF;
  IF r = hagane_caller_run() THEN
    RETURN false;
  END IF;
  -- The agent's own token (not a task's or a job's): its tasks' runs.
  IF EXISTS (SELECT 1 FROM agent_tasks a WHERE a.run_id = r AND a.agent_id = hagane_current_principal())
     AND NOT EXISTS (SELECT 1 FROM credentials c WHERE c.id = hagane_current_credential()
                     AND (c.task_id IS NOT NULL OR c.run LIKE 'task:%' OR c.kind = 'wag')) THEN
    RETURN false;
  END IF;
  RETURN true;
END $$;
-- +goose StatementEnd

-- Who put an entry in the merge queue, as hiding goes: whether the caller
-- was an agent (hagane_agent_caller, which counts an agent's run's job
-- token, whose principal is the Actions bot), and the run whose token it
-- used. A trigger sets them, so no way of enqueueing leaves them out.
ALTER TABLE merge_queue_entries
  ADD COLUMN enqueued_as_agent boolean NOT NULL DEFAULT false,
  ADD COLUMN enqueued_run bigint REFERENCES workflow_runs ON DELETE SET NULL;
CREATE INDEX merge_queue_entries_enqueued_run ON merge_queue_entries (enqueued_run) WHERE enqueued_run IS NOT NULL;

-- +goose StatementBegin
CREATE FUNCTION hagane_queue_entry_enqueuer() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  NEW.enqueued_as_agent := hagane_agent_caller();
  NEW.enqueued_run := hagane_caller_run();
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER merge_queue_entries_enqueuer BEFORE INSERT ON merge_queue_entries
  FOR EACH ROW EXECUTE FUNCTION hagane_queue_entry_enqueuer();

-- What the repo of queue entry eid hides from whoever enqueued it, when
-- that was an agent: by the caller then (enqueued_as_agent), or by its
-- principal now (an agent, or WAG-bound). For the queue's worker, which
-- merges outside the enqueuer's request. It replaces
-- hagane_queue_agent_hidden, which knew the principal only.
-- +goose StatementBegin
CREATE FUNCTION hagane_queue_entry_agent_hidden(eid uuid, OUT org_patterns text[], OUT repo_patterns text[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE e merge_queue_entries;
BEGIN
  PERFORM hagane_worker_only();
  org_patterns := '{}'; repo_patterns := '{}';
  SELECT * INTO e FROM merge_queue_entries WHERE id = eid;
  IF e.id IS NULL THEN
    RETURN;
  END IF;
  IF e.enqueued_as_agent
     OR EXISTS (SELECT 1 FROM principals p WHERE p.id = e.enqueued_by AND p.kind = 'agent')
     OR EXISTS (SELECT 1 FROM agent_wag_bindings b WHERE b.principal_id = e.enqueued_by) THEN
    SELECT h.org_patterns, h.repo_patterns INTO org_patterns, repo_patterns FROM hagane_agent_hidden_of(e.repo_id) h;
  END IF;
END $$;
-- +goose StatementEnd

DROP FUNCTION hagane_queue_agent_hidden(uuid, uuid);

REVOKE ALL ON FUNCTION hagane_caller_run(), hagane_agent_ci_hidden(uuid, bigint, bigint, bigint),
  hagane_queue_entry_enqueuer(), hagane_queue_entry_agent_hidden(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_agent_ci_hidden(uuid, bigint, bigint, bigint), hagane_queue_entry_agent_hidden(uuid) TO hagane_app;

-- +goose Down
-- +goose StatementBegin
CREATE FUNCTION hagane_queue_agent_hidden(rid uuid, pid uuid, OUT org_patterns text[], OUT repo_patterns text[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  org_patterns := '{}'; repo_patterns := '{}';
  IF EXISTS (SELECT 1 FROM principals p WHERE p.id = pid AND p.kind = 'agent')
     OR EXISTS (SELECT 1 FROM agent_wag_bindings b WHERE b.principal_id = pid) THEN
    SELECT h.org_patterns, h.repo_patterns INTO org_patterns, repo_patterns FROM hagane_agent_hidden_of(rid) h;
  END IF;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_queue_agent_hidden(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_queue_agent_hidden(uuid, uuid) TO hagane_app;
DROP FUNCTION hagane_queue_entry_agent_hidden(uuid);
DROP TRIGGER merge_queue_entries_enqueuer ON merge_queue_entries;
DROP FUNCTION hagane_queue_entry_enqueuer();
ALTER TABLE merge_queue_entries DROP COLUMN enqueued_run, DROP COLUMN enqueued_as_agent;
DROP FUNCTION hagane_agent_ci_hidden(uuid, bigint, bigint, bigint);
DROP FUNCTION hagane_caller_run();
