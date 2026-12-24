-- +goose Up
-- Agent tasks, T2 (docs/design/agent-tasks.md): a queued task runs on
-- Actions. Making a task emits agent_task.queued; the trigger worker runs
-- the default branch's first workflow with on: agent_task (narrowed by
-- agents:) as the agent, on agent runners, and links the run to the task,
-- which then runs. The first of the run's jobs a runner takes is given the
-- task's token (HAGANE_AGENT_TOKEN, run task:<id>, narrowed to the repo,
-- for the job's timeout); the run's end ends the task, unless the agent
-- ended it first. A task no workflow takes stays queued, for an agent to
-- claim.
--
-- A running task's token also works for git over HTTPS (Hagane's git
-- proxy): it's exchanged for a git token of the agent, for the task's repo
-- alone. The agent gets a gitdb account for it, made and linked on first
-- use as the Actions bot's is, and over git it writes only under its own
-- agent/<login>/ (internal/authz).

ALTER TABLE agent_tasks ADD COLUMN run_id bigint REFERENCES workflow_runs ON DELETE SET NULL;
CREATE UNIQUE INDEX agent_tasks_run ON agent_tasks (run_id) WHERE run_id IS NOT NULL;

-- +goose StatementBegin
-- What the trigger worker needs of a queued task: none when it isn't. A
-- confidential issue's number isn't given (00104): the run's payload and
-- logs are for the repo's readers, and the agent reads the issue through
-- the API with its token, as its human may.
CREATE FUNCTION hagane_agent_task_for_run(task uuid)
RETURNS TABLE (repo_id uuid, number bigint, agent_id uuid, agent_login text, issue_number bigint, prompt text,
               base text, branch text, requested_by text, confidential boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT t.repo_id, t.number, t.agent_id, a.login, CASE WHEN i.confidential THEN NULL ELSE i.number END, t.prompt,
    t.base, t.branch, coalesce(q.login, ''), coalesce(i.confidential, false)
  FROM agent_tasks t JOIN principals a ON a.id = t.agent_id
    LEFT JOIN issues i ON i.id = t.issue_id LEFT JOIN principals q ON q.id = t.requested_by
  WHERE t.id = task AND t.state = 'queued' AND a.deleted_at IS NULL;
END $$;

-- The task runs as run: whether it was still queued.
CREATE FUNCTION hagane_agent_task_run_started(task uuid, run bigint, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE agent_tasks SET state = 'running', runner = 'actions', run_id = run, started_at = at
  WHERE id = task AND state = 'queued';
  RETURN FOUND;
END $$;

-- The token for the job of run a runner is about to start, if the run is a
-- running task's and the task has none yet: the credential's id, or null.
CREATE FUNCTION hagane_agent_task_job_token(run bigint, secret bytea, expires timestamptz, at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t agent_tasks; cid uuid;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO t FROM agent_tasks x WHERE x.run_id = run AND x.state = 'running' AND x.credential_id IS NULL FOR UPDATE;
  IF t.id IS NULL THEN
    RETURN NULL;
  END IF;
  INSERT INTO credentials (principal_id, kind, secret_hash, permissions, repo_ids, created_at, expires_at, name, created_by, run)
  VALUES (t.agent_id, 'token', secret, NULL, ARRAY[t.repo_id], at, expires, 'task ' || t.number, t.agent_id, 'task:' || t.id)
  RETURNING id INTO cid;
  UPDATE agent_tasks SET credential_id = cid WHERE id = t.id;
  RETURN cid;
END $$;

-- A run's end ends its task, if the agent hasn't: succeeded when the run
-- did, failed otherwise.
CREATE FUNCTION hagane_agent_task_run_ended() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t uuid;
BEGIN
  IF NEW.status NOT IN ('success', 'failure', 'cancelled', 'skipped') THEN
    RETURN NEW;
  END IF;
  SELECT x.id INTO t FROM agent_tasks x WHERE x.run_id = NEW.id AND x.state = 'running' FOR UPDATE;
  IF t IS NOT NULL THEN
    PERFORM hagane_end_agent_task(t, CASE WHEN NEW.status = 'success' THEN 'succeeded' ELSE 'failed' END,
      CASE WHEN NEW.status = 'success' THEN '' ELSE 'run ' || NEW.status END, coalesce(NEW.finished_at, now()));
  END IF;
  RETURN NEW;
END $$;

-- The running task whose token c is, for the git proxy: its repo and
-- branch, and its agent with its gitdb account. None when it isn't one.
CREATE FUNCTION hagane_agent_task_git(c uuid)
RETURNS TABLE (repo_id uuid, branch text, agent_id uuid, agent_login text, agent_gitdb bigint, agent_issuer text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT t.repo_id, t.branch, a.id, a.login, coalesce(a.gitdb_id, 0), coalesce(a.gitdb_issuer, '')
  FROM agent_tasks t JOIN principals a ON a.id = t.agent_id JOIN credentials k ON k.id = t.credential_id
  WHERE t.credential_id = c AND t.state = 'running' AND a.deleted_at IS NULL AND k.revoked_at IS NULL;
END $$;

-- Records an agent's gitdb account, made for its tasks' git.
CREATE FUNCTION hagane_agent_gitdb(agent uuid, gid bigint, issuer text) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE principals SET gitdb_id = coalesce(gitdb_id, nullif(gid, 0)), gitdb_issuer = coalesce(nullif(issuer, ''), gitdb_issuer)
  WHERE id = agent AND kind = 'agent';
END $$;

-- An agent's login by its gitdb account, for the AuthzProvider: '' for
-- anyone else.
CREATE FUNCTION hagane_gitdb_agent_login(gp bigint) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT p.login FROM principals p WHERE p.gitdb_id = gp AND p.kind = 'agent' AND p.deleted_at IS NULL), '')
$$;
-- +goose StatementEnd
CREATE TRIGGER agent_task_run_ended AFTER UPDATE OF status ON workflow_runs
  FOR EACH ROW WHEN (OLD.status IS DISTINCT FROM NEW.status) EXECUTE FUNCTION hagane_agent_task_run_ended();

REVOKE ALL ON FUNCTION hagane_agent_task_for_run(uuid), hagane_agent_task_run_started(uuid, bigint, timestamptz),
  hagane_agent_task_job_token(bigint, bytea, timestamptz, timestamptz), hagane_agent_task_run_ended(),
  hagane_agent_task_git(uuid), hagane_agent_gitdb(uuid, bigint, text), hagane_gitdb_agent_login(bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_agent_task_for_run(uuid), hagane_agent_task_run_started(uuid, bigint, timestamptz),
  hagane_agent_task_job_token(bigint, bytea, timestamptz, timestamptz), hagane_agent_task_git(uuid),
  hagane_agent_gitdb(uuid, bigint, text), hagane_gitdb_agent_login(bigint) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_gitdb_agent_login(bigint);
DROP FUNCTION hagane_agent_gitdb(uuid, bigint, text);
DROP FUNCTION hagane_agent_task_git(uuid);
DROP TRIGGER agent_task_run_ended ON workflow_runs;
DROP FUNCTION hagane_agent_task_run_ended();
DROP FUNCTION hagane_agent_task_job_token(bigint, bytea, timestamptz, timestamptz);
DROP FUNCTION hagane_agent_task_run_started(uuid, bigint, timestamptz);
DROP FUNCTION hagane_agent_task_for_run(uuid);
DROP INDEX agent_tasks_run;
ALTER TABLE agent_tasks DROP COLUMN run_id;
