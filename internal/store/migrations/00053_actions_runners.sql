-- +goose Up
-- Actions (S4, docs/design/s4-actions.md), A1: runners, their registration
-- tokens, and the runs, jobs and tasks (attempts) they run, with their logs.
--
-- A runner belongs to one scope: a repo, an org, or (neither) the whole
-- enterprise. Its class is standard or agent: agent runners take only
-- agent runs and are never enterprise-wide, standard runners never take
-- agent runs. A runner authenticates with its uuid and a token stored as
-- a sha256 hash; registration tokens are hashed too, and expire.
--
-- The runner protocol has no principal: its functions are workers'
-- (hagane_worker_only), and the server authenticates the runner first.
-- People see runners through RLS, by the scope's runners permission.

CREATE TABLE runner_tokens (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  org_id        uuid REFERENCES orgs ON DELETE CASCADE,
  repo_id       uuid REFERENCES repos ON DELETE CASCADE,
  class         text NOT NULL CHECK (class IN ('standard', 'agent')),
  hash          bytea NOT NULL UNIQUE CHECK (length(hash) = 32),
  created_by    uuid REFERENCES principals ON DELETE SET NULL,
  created_at    timestamptz NOT NULL,
  expires_at    timestamptz NOT NULL,
  CHECK (org_id IS NULL OR repo_id IS NULL),
  CHECK (class = 'standard' OR org_id IS NOT NULL OR repo_id IS NOT NULL)
);

CREATE TABLE runners (
  id            bigserial PRIMARY KEY,
  uuid          uuid NOT NULL UNIQUE DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  org_id        uuid REFERENCES orgs ON DELETE CASCADE,
  repo_id       uuid REFERENCES repos ON DELETE CASCADE,
  class         text NOT NULL CHECK (class IN ('standard', 'agent')),
  name          text NOT NULL CHECK (length(name) BETWEEN 1 AND 255),
  labels        text[] NOT NULL DEFAULT '{}',
  version       text NOT NULL DEFAULT '' CHECK (length(version) <= 64),
  capabilities  text[] NOT NULL DEFAULT '{}',
  ephemeral     boolean NOT NULL DEFAULT false,
  token_hash    bytea NOT NULL CHECK (length(token_hash) = 32),
  registered_by uuid REFERENCES runner_tokens ON DELETE SET NULL,
  created_at    timestamptz NOT NULL,
  last_seen_at  timestamptz,
  deleted_at    timestamptz,
  CHECK (org_id IS NULL OR repo_id IS NULL),
  CHECK (class = 'standard' OR org_id IS NOT NULL OR repo_id IS NOT NULL),
  CHECK (cardinality(labels) <= 64 AND cardinality(capabilities) <= 64)
);
CREATE INDEX runners_scope ON runners (enterprise_id, org_id, repo_id) WHERE deleted_at IS NULL;

-- A workflow run: one workflow file for one event.
CREATE TABLE workflow_runs (
  id            bigserial PRIMARY KEY,
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  repo_id       uuid NOT NULL REFERENCES repos ON DELETE CASCADE,
  number        bigint NOT NULL,
  workflow      text NOT NULL,   -- its path, e.g. .github/workflows/ci.yml
  name          text NOT NULL DEFAULT '',
  event         text NOT NULL,
  ref           text NOT NULL DEFAULT '',
  sha           text NOT NULL,   -- the commit the run is for
  source_sha    text NOT NULL,   -- the commit the workflow was read from
  actor_id      uuid REFERENCES principals ON DELETE SET NULL,
  trust         text NOT NULL CHECK (trust IN ('trusted', 'fork', 'untrusted', 'default', 'agent')),
  status        text NOT NULL DEFAULT 'queued'
                CHECK (status IN ('queued', 'running', 'success', 'failure', 'cancelled', 'skipped')),
  created_at    timestamptz NOT NULL,
  started_at    timestamptz,
  finished_at   timestamptz,
  UNIQUE (repo_id, number)
);

-- A job of a run, as the single-job workflow a runner is given.
CREATE TABLE workflow_jobs (
  id            bigserial PRIMARY KEY,
  run_id        bigint NOT NULL REFERENCES workflow_runs ON DELETE CASCADE,
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  repo_id       uuid NOT NULL REFERENCES repos ON DELETE CASCADE,
  job_key       text NOT NULL,   -- its id in the workflow
  name          text NOT NULL,
  payload       bytea NOT NULL,
  runs_on       text[] NOT NULL,
  class         text NOT NULL CHECK (class IN ('standard', 'agent')),
  needs         text[] NOT NULL DEFAULT '{}',
  status        text NOT NULL DEFAULT 'blocked'
                CHECK (status IN ('blocked', 'queued', 'running', 'success', 'failure', 'cancelled', 'skipped')),
  outputs       jsonb NOT NULL DEFAULT '{}',
  attempts      int NOT NULL DEFAULT 0,
  created_at    timestamptz NOT NULL,
  queued_at     timestamptz,
  UNIQUE (run_id, job_key)
);
CREATE INDEX workflow_jobs_queued ON workflow_jobs (enterprise_id, queued_at, id) WHERE status = 'queued';

-- A task: one attempt of a job on one runner. Its id is the protocol's
-- task id, never reused.
CREATE TABLE job_tasks (
  id            bigserial PRIMARY KEY,
  job_id        bigint NOT NULL REFERENCES workflow_jobs ON DELETE CASCADE,
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  repo_id       uuid NOT NULL REFERENCES repos ON DELETE CASCADE,
  attempt       int NOT NULL,
  runner_id     bigint NOT NULL REFERENCES runners ON DELETE CASCADE,
  handle        uuid NOT NULL UNIQUE DEFAULT gen_random_uuid(),
  status        text NOT NULL DEFAULT 'running'
                CHECK (status IN ('running', 'success', 'failure', 'cancelled', 'skipped')),
  steps         jsonb NOT NULL DEFAULT '[]',
  log_lines     bigint NOT NULL DEFAULT 0,
  log_sealed    boolean NOT NULL DEFAULT false,
  started_at    timestamptz NOT NULL,
  stopped_at    timestamptz,
  updated_at    timestamptz NOT NULL,
  UNIQUE (job_id, attempt)
);
CREATE INDEX job_tasks_runner ON job_tasks (runner_id) WHERE status = 'running';

-- A running task's log, line by line; sealed into the blob store later.
CREATE TABLE job_log_lines (
  task_id bigint NOT NULL REFERENCES job_tasks ON DELETE CASCADE,
  idx     bigint NOT NULL,
  at      timestamptz NOT NULL,
  content text NOT NULL,
  PRIMARY KEY (task_id, idx)
);

CREATE TABLE job_step_summaries (
  task_id bigint NOT NULL REFERENCES job_tasks ON DELETE CASCADE,
  step    int NOT NULL,
  content text NOT NULL CHECK (octet_length(content) <= 1048576),
  PRIMARY KEY (task_id, step)
);

-- The protocol's tasks_version, per enterprise: it moves whenever a job is
-- queued or taken, so a runner that saw the current one has nothing to ask.
CREATE TABLE actions_versions (
  enterprise_id uuid PRIMARY KEY REFERENCES enterprises,
  version       bigint NOT NULL DEFAULT 1
);

-- Who may see and manage a scope's runners.
-- +goose StatementBegin
CREATE FUNCTION hagane_runners_scope_ok(p uuid, eid uuid, oid uuid, rid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p IS NOT NULL AND CASE
    WHEN rid IS NOT NULL THEN 'repo.runners.write' = ANY(hagane_principal_repo_perms(p, rid))
    WHEN oid IS NOT NULL THEN 'org.runners.write' = ANY(hagane_principal_org_perms(p, oid))
    ELSE false -- enterprise runners: later, with enterprise.runners.write
  END AND EXISTS (SELECT 1 FROM principals x WHERE x.id = p AND x.enterprise_id = eid)
$$;
-- +goose StatementEnd

-- Whether a runner the caller may see is running a task.
CREATE FUNCTION hagane_runner_busy(runner bigint) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM runners r JOIN job_tasks t ON t.runner_id = r.id AND t.status = 'running'
    WHERE r.id = runner AND hagane_runners_scope_ok(hagane_current_principal(), r.enterprise_id, r.org_id, r.repo_id))
$$;

ALTER TABLE runners ENABLE ROW LEVEL SECURITY;
CREATE POLICY runners_scope ON runners FOR SELECT TO hagane_app
  USING (deleted_at IS NULL AND hagane_runners_scope_ok(hagane_current_principal(), enterprise_id, org_id, repo_id));
GRANT SELECT ON runners TO hagane_app;
ALTER TABLE runner_tokens ENABLE ROW LEVEL SECURITY;
ALTER TABLE workflow_runs ENABLE ROW LEVEL SECURITY;
ALTER TABLE workflow_jobs ENABLE ROW LEVEL SECURITY;
ALTER TABLE job_tasks ENABLE ROW LEVEL SECURITY;
ALTER TABLE job_log_lines ENABLE ROW LEVEL SECURITY;
ALTER TABLE job_step_summaries ENABLE ROW LEVEL SECURITY;
ALTER TABLE actions_versions ENABLE ROW LEVEL SECURITY;

-- A registration token for a scope (org or repo), by its runners
-- permission. The caller hashes the token; it's shown once.
-- +goose StatementBegin
CREATE FUNCTION hagane_create_runner_token(oid uuid, rid uuid, cls text, h bytea, now_at timestamptz, exp timestamptz)
RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); eid uuid; tid uuid;
BEGIN
  IF rid IS NOT NULL THEN
    SELECT enterprise_id INTO eid FROM repos WHERE id = rid AND deleted_at IS NULL;
  ELSE
    SELECT enterprise_id INTO eid FROM orgs WHERE id = oid AND deleted_at IS NULL;
  END IF;
  IF eid IS NULL OR NOT hagane_runners_scope_ok(me, eid, CASE WHEN rid IS NULL THEN oid END, rid) THEN
    RAISE EXCEPTION 'only the scope''s runners permission makes runner tokens' USING ERRCODE = 'insufficient_privilege';
  END IF;
  INSERT INTO runner_tokens (enterprise_id, org_id, repo_id, class, hash, created_by, created_at, expires_at)
  VALUES (eid, CASE WHEN rid IS NULL THEN oid END, rid, cls, h, me, now_at, exp) RETURNING id INTO tid;
  RETURN tid;
END $$;

-- Removes a runner of a scope, by its runners permission. Its running
-- tasks are cancelled.
CREATE FUNCTION hagane_delete_runner(oid uuid, rid uuid, runner bigint, now_at timestamptz) RETURNS boolean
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

-- Registers a runner with a live registration token (by its hash): the
-- runner takes the token's scope and class.
CREATE FUNCTION hagane_runner_register(reg bytea, name_ text, labels_ text[], version_ text, caps text[], eph boolean,
                                       th bytea, now_at timestamptz)
RETURNS TABLE (id bigint, uuid uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t runner_tokens;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO t FROM runner_tokens WHERE hash = reg AND expires_at > now_at;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such registration token' USING ERRCODE = 'no_data_found';
  END IF;
  RETURN QUERY INSERT INTO runners (enterprise_id, org_id, repo_id, class, name, labels, version, capabilities, ephemeral,
                                    token_hash, registered_by, created_at, last_seen_at)
  VALUES (t.enterprise_id, t.org_id, t.repo_id, t.class, name_, labels_, version_, caps, eph, th, t.id, now_at, now_at)
  RETURNING runners.id, runners.uuid;
END $$;
-- +goose StatementEnd

-- A runner by its uuid, for authentication: the server compares the token
-- hash in constant time.
CREATE FUNCTION hagane_runner_by_uuid(u uuid)
RETURNS TABLE (id bigint, enterprise_id uuid, org_id uuid, repo_id uuid, class text, name text, labels text[],
               version text, ephemeral boolean, token_hash bytea, last_seen_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT r.id, r.enterprise_id, r.org_id, r.repo_id, r.class, r.name, r.labels, r.version, r.ephemeral, r.token_hash, r.last_seen_at
  FROM runners r WHERE r.uuid = u AND r.deleted_at IS NULL AND hagane_current_principal() IS NULL
$$;

-- +goose StatementBegin
CREATE FUNCTION hagane_runner_seen(runner bigint, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE runners SET last_seen_at = now_at WHERE id = runner AND (last_seen_at IS NULL OR last_seen_at < now_at - interval '10 seconds');
END $$;

CREATE FUNCTION hagane_runner_declare(runner bigint, version_ text, labels_ text[], caps text[]) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE runners SET version = version_, labels = labels_, capabilities = caps WHERE id = runner AND deleted_at IS NULL;
END $$;

CREATE FUNCTION hagane_actions_bump(eid uuid) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE v bigint;
BEGIN
  INSERT INTO actions_versions AS a (enterprise_id, version) VALUES (eid, 2)
  ON CONFLICT (enterprise_id) DO UPDATE SET version = a.version + 1 RETURNING version INTO v;
  RETURN v;
END $$;
-- +goose StatementEnd

CREATE FUNCTION hagane_actions_version(eid uuid) RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT version FROM actions_versions WHERE enterprise_id = eid), 1)
$$;

-- Creates a run, for the trigger worker (and A1's tests).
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

-- Adds a job to a run: queued at once when it needs nothing.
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

-- Takes the next queued job the runner may run, as a new task. A runner
-- takes jobs of its own scope: a repo's, an org's repos', or (enterprise)
-- any repo's; of its own class; whose runs-on labels it all has.
CREATE FUNCTION hagane_runner_take(runner bigint, now_at timestamptz)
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
-- +goose StatementEnd

-- What a task's runner is given, and needs to be told.
CREATE FUNCTION hagane_runner_task(runner bigint, task bigint)
RETURNS TABLE (task_id bigint, status text, log_lines bigint, log_sealed boolean, attempt int, job_key text, job_name text,
               payload bytea, run_id bigint, run_number bigint, workflow text, run_name text, event text, ref text,
               sha text, repo_id uuid, repo_name text, org_login text, default_branch text, actor_login text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT t.id, t.status, t.log_lines, t.log_sealed, t.attempt, j.job_key, j.name, j.payload, w.id, w.number, w.workflow,
    w.name, w.event, w.ref, w.sha, p.id, p.name, o.login, p.default_branch, coalesce(a.login, '')
  FROM job_tasks t JOIN workflow_jobs j ON j.id = t.job_id JOIN workflow_runs w ON w.id = j.run_id
    JOIN repos p ON p.id = t.repo_id JOIN orgs o ON o.id = p.org_id LEFT JOIN principals a ON a.id = w.actor_id
  WHERE t.id = task AND t.runner_id = runner AND hagane_current_principal() IS NULL
$$;

-- A task's state from its runner: steps, and its result once it has one
-- (which finishes the job, and the run once all its jobs are done).
-- Returns the task's status, which a cancel may have changed.
-- +goose StatementBegin
CREATE FUNCTION hagane_runner_update_task(runner bigint, task bigint, result_ text, steps_ jsonb, outputs_ jsonb,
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

-- Appends log lines from idx on: lines already stored are skipped, and a
-- gap stores nothing. Returns the lines stored (the ack), or -1 once the
-- log is sealed (no_more).
CREATE FUNCTION hagane_runner_log(runner bigint, task bigint, idx_ bigint, ats timestamptz[], lines text[], no_more boolean)
RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t job_tasks; skip bigint; n bigint;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO t FROM job_tasks x WHERE x.id = task AND x.runner_id = runner FOR UPDATE;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such task' USING ERRCODE = 'no_data_found';
  END IF;
  IF t.log_sealed THEN
    RETURN -1;
  END IF;
  IF idx_ > t.log_lines THEN
    RETURN t.log_lines;
  END IF;
  skip := t.log_lines - idx_;
  INSERT INTO job_log_lines (task_id, idx, at, content)
  SELECT task, idx_ + i - 1, ats[i], lines[i] FROM generate_subscripts(lines, 1) AS i WHERE i > skip;
  n := greatest(t.log_lines, idx_ + coalesce(cardinality(lines), 0));
  UPDATE job_tasks SET log_lines = n, log_sealed = no_more WHERE id = task;
  RETURN n;
END $$;

CREATE FUNCTION hagane_runner_summary(runner bigint, task bigint, step_ int, content_ text) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  IF NOT EXISTS (SELECT 1 FROM job_tasks WHERE id = task AND runner_id = runner) THEN
    RAISE EXCEPTION 'no such task' USING ERRCODE = 'no_data_found';
  END IF;
  INSERT INTO job_step_summaries (task_id, step, content) VALUES (task, step_, content_)
  ON CONFLICT (task_id, step) DO UPDATE SET content = EXCLUDED.content;
END $$;
-- +goose StatementEnd

-- A task's log, for the server (later: the API, by repo.actions.read).
CREATE FUNCTION hagane_task_log(task bigint, from_ bigint, lim int)
RETURNS TABLE (idx bigint, at timestamptz, content text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT l.idx, l.at, l.content FROM job_log_lines l
  WHERE l.task_id = task AND l.idx >= from_ AND hagane_current_principal() IS NULL
  ORDER BY l.idx LIMIT lim
$$;

REVOKE ALL ON FUNCTION hagane_runners_scope_ok(uuid, uuid, uuid, uuid), hagane_runner_busy(bigint), hagane_create_runner_token(uuid, uuid, text, bytea, timestamptz, timestamptz),
  hagane_delete_runner(uuid, uuid, bigint, timestamptz),
  hagane_runner_register(bytea, text, text[], text, text[], boolean, bytea, timestamptz), hagane_runner_by_uuid(uuid),
  hagane_runner_seen(bigint, timestamptz), hagane_runner_declare(bigint, text, text[], text[]), hagane_actions_bump(uuid),
  hagane_actions_version(uuid), hagane_actions_create_run(uuid, text, text, text, text, text, text, uuid, text, timestamptz),
  hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], timestamptz), hagane_runner_take(bigint, timestamptz),
  hagane_runner_task(bigint, bigint), hagane_runner_update_task(bigint, bigint, text, jsonb, jsonb, timestamptz),
  hagane_runner_log(bigint, bigint, bigint, timestamptz[], text[], boolean), hagane_runner_summary(bigint, bigint, int, text),
  hagane_task_log(bigint, bigint, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_runners_scope_ok(uuid, uuid, uuid, uuid), hagane_runner_busy(bigint), hagane_create_runner_token(uuid, uuid, text, bytea, timestamptz, timestamptz),
  hagane_delete_runner(uuid, uuid, bigint, timestamptz),
  hagane_runner_register(bytea, text, text[], text, text[], boolean, bytea, timestamptz), hagane_runner_by_uuid(uuid),
  hagane_runner_seen(bigint, timestamptz), hagane_runner_declare(bigint, text, text[], text[]),
  hagane_actions_version(uuid), hagane_actions_create_run(uuid, text, text, text, text, text, text, uuid, text, timestamptz),
  hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], timestamptz), hagane_runner_take(bigint, timestamptz),
  hagane_runner_task(bigint, bigint), hagane_runner_update_task(bigint, bigint, text, jsonb, jsonb, timestamptz),
  hagane_runner_log(bigint, bigint, bigint, timestamptz[], text[], boolean), hagane_runner_summary(bigint, bigint, int, text),
  hagane_task_log(bigint, bigint, int) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_task_log(bigint, bigint, int);
DROP FUNCTION hagane_runner_summary(bigint, bigint, int, text);
DROP FUNCTION hagane_runner_log(bigint, bigint, bigint, timestamptz[], text[], boolean);
DROP FUNCTION hagane_runner_update_task(bigint, bigint, text, jsonb, jsonb, timestamptz);
DROP FUNCTION hagane_runner_task(bigint, bigint);
DROP FUNCTION hagane_runner_take(bigint, timestamptz);
DROP FUNCTION hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], timestamptz);
DROP FUNCTION hagane_actions_create_run(uuid, text, text, text, text, text, text, uuid, text, timestamptz);
DROP FUNCTION hagane_actions_version(uuid);
DROP FUNCTION hagane_actions_bump(uuid);
DROP FUNCTION hagane_runner_declare(bigint, text, text[], text[]);
DROP FUNCTION hagane_runner_seen(bigint, timestamptz);
DROP FUNCTION hagane_runner_by_uuid(uuid);
DROP FUNCTION hagane_runner_register(bytea, text, text[], text, text[], boolean, bytea, timestamptz);
DROP FUNCTION hagane_delete_runner(uuid, uuid, bigint, timestamptz);
DROP FUNCTION hagane_create_runner_token(uuid, uuid, text, bytea, timestamptz, timestamptz);
DROP TABLE actions_versions, job_step_summaries, job_log_lines, job_tasks, workflow_jobs, workflow_runs;
DROP FUNCTION hagane_runner_busy(bigint);
DROP TABLE runners, runner_tokens;
DROP FUNCTION hagane_runners_scope_ok(uuid, uuid, uuid, uuid);
