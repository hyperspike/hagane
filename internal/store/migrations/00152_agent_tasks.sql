-- +goose Up
-- Agent tasks, T1 (docs/design/agent-tasks.md): one resource for a piece
-- of agent work. A person asks an agent of the repo's org to do something
-- (an issue, a prompt, or both); the task is queued, an agent claims it
-- and gets a token for it alone (run task:<id>, narrowed to the repo),
-- reports what it spends with that token, and ends it. Its branch is
-- agent/<login>/<n>, which only that agent writes (internal/rules).
--
-- Cost is in millionths of a dollar. T1 enforces only the task's own cap:
-- a report that takes it over ends the task and revokes its token. The
-- monthly budgets and concurrency limits are T4's; Actions dispatch is
-- T2's, and the triggers (assignment, mention, label) T3's.

CREATE TABLE agent_tasks (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  repo_id       uuid NOT NULL REFERENCES repos ON DELETE CASCADE,
  number        bigint NOT NULL CHECK (number > 0),
  agent_id      uuid NOT NULL REFERENCES principals,
  requested_by  uuid REFERENCES principals ON DELETE SET NULL,
  source        text NOT NULL CHECK (source IN ('api', 'assignment', 'mention', 'label')),
  issue_id      uuid REFERENCES issues ON DELETE SET NULL,
  prompt        text NOT NULL DEFAULT '' CHECK (length(prompt) <= 65536),
  parent_id     uuid REFERENCES agent_tasks ON DELETE SET NULL,
  base          text NOT NULL CHECK (length(base) BETWEEN 1 AND 255),
  branch        text NOT NULL,
  pull_id       uuid REFERENCES issues ON DELETE SET NULL,
  runner        text NOT NULL DEFAULT '' CHECK (runner IN ('', 'actions', 'external')),
  credential_id uuid REFERENCES credentials ON DELETE SET NULL,
  state         text NOT NULL DEFAULT 'queued'
                CHECK (state IN ('queued', 'held', 'running', 'succeeded', 'failed', 'cancelled')),
  -- The agent's summary, or why Hagane ended it: budget, cancelled, timeout.
  reason        text NOT NULL DEFAULT '' CHECK (length(reason) <= 4000),
  max_cost      bigint NOT NULL CHECK (max_cost > 0),
  cost          bigint NOT NULL DEFAULT 0 CHECK (cost >= 0),
  created_at    timestamptz NOT NULL,
  started_at    timestamptz,
  finished_at   timestamptz,
  UNIQUE (repo_id, number)
);
CREATE INDEX agent_tasks_agent ON agent_tasks (agent_id, state);
CREATE INDEX agent_tasks_issue ON agent_tasks (issue_id) WHERE issue_id IS NOT NULL;
CREATE INDEX agent_tasks_queued ON agent_tasks (created_at) WHERE state = 'queued';
CREATE UNIQUE INDEX agent_tasks_credential ON agent_tasks (credential_id) WHERE credential_id IS NOT NULL;

-- What a task spent, per model, summed over its reports.
CREATE TABLE agent_task_usage (
  task_id       uuid NOT NULL REFERENCES agent_tasks ON DELETE CASCADE,
  model         text NOT NULL CHECK (length(model) BETWEEN 1 AND 200),
  input_tokens  bigint NOT NULL DEFAULT 0,
  output_tokens bigint NOT NULL DEFAULT 0,
  cached_tokens bigint NOT NULL DEFAULT 0,
  cost          bigint NOT NULL DEFAULT 0,
  reports       int NOT NULL DEFAULT 0,
  updated_at    timestamptz NOT NULL,
  PRIMARY KEY (task_id, model)
);

ALTER TABLE agent_tasks ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent_task_usage ENABLE ROW LEVEL SECURITY;

-- The most a task may cost until agents carry their own default (T4):
-- twenty dollars. A task may only lower it.
-- +goose StatementBegin
CREATE FUNCTION hagane_agent_task_default_cost() RETURNS bigint
LANGUAGE sql IMMUTABLE AS $$ SELECT 20000000::bigint $$;

-- Whether the caller sees task t's cost: whoever asked, the agent (so it
-- can stop short of its cap), the agent's human, and the org's owners
-- (those who read its audit log).
CREATE FUNCTION hagane_agent_task_sees_cost(t agent_tasks) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT t.requested_by = hagane_current_principal() OR t.agent_id = hagane_current_principal()
    OR EXISTS (SELECT 1 FROM principals a WHERE a.id = t.agent_id AND a.on_behalf_of = hagane_current_principal())
    OR 'org.audit.read' = ANY(coalesce(hagane_request_org_perms((SELECT r.org_id FROM repos r WHERE r.id = t.repo_id)), '{}'))
$$;

-- Makes a task, for a person who may (repo.agenttasks.write), for an
-- agent of the repo's org that may push to the repo (repo.branches.write). issue_no 0
-- is none; base '' is the default branch; cap 0 is the default. '' or a
-- problem: forbidden, not_a_person, agent, agent_cannot_write, issue,
-- max_cost.
CREATE FUNCTION hagane_create_agent_task(repo uuid, agent_login text, issue_no bigint, prompt_ text, base_ text, cap bigint,
                                         source_ text, at timestamptz,
                                         OUT problem text, OUT task_id uuid, OUT task_number bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me principals; r repos; ag principals; iid uuid; n bigint;
BEGIN
  problem := '';
  SELECT * INTO r FROM repos WHERE id = repo AND deleted_at IS NULL;
  IF r.id IS NULL OR NOT 'repo.agenttasks.write' = ANY(hagane_request_repo_perms(repo)) THEN
    problem := 'forbidden';
    RETURN;
  END IF;
  SELECT * INTO me FROM principals WHERE id = hagane_current_principal();
  IF me.kind IS DISTINCT FROM 'user' THEN
    problem := 'not_a_person';
    RETURN;
  END IF;
  SELECT * INTO ag FROM principals p WHERE lower(p.login) = lower(agent_login) AND p.kind = 'agent'
    AND p.deleted_at IS NULL AND EXISTS (SELECT 1 FROM org_members m WHERE m.org_id = r.org_id AND m.principal_id = p.id);
  IF ag.id IS NULL THEN
    problem := 'agent';
    RETURN;
  END IF;
  IF NOT 'repo.branches.write' = ANY(coalesce(hagane_principal_repo_perms(ag.id, repo), '{}')) THEN
    problem := 'agent_cannot_write';
    RETURN;
  END IF;
  IF issue_no > 0 THEN
    -- One the caller can see: a confidential issue only for those it's
    -- shown to (00104).
    SELECT i.id INTO iid FROM issues i WHERE i.repo_id = repo AND i.number = issue_no AND i.kind = 'issue'
      AND i.deleted_at IS NULL AND (NOT i.confidential OR hagane_sees_issue(i.id));
    IF iid IS NULL THEN
      problem := 'issue';
      RETURN;
    END IF;
  END IF;
  IF cap < 0 OR cap > hagane_agent_task_default_cost() THEN
    problem := 'max_cost';
    RETURN;
  END IF;
  PERFORM 1 FROM repos WHERE id = repo FOR UPDATE;
  SELECT coalesce(max(t.number), 0) + 1 INTO n FROM agent_tasks t WHERE t.repo_id = repo;
  INSERT INTO agent_tasks (enterprise_id, repo_id, number, agent_id, requested_by, source, issue_id, prompt, base, branch,
                           max_cost, created_at)
  VALUES (r.enterprise_id, repo, n, ag.id, me.id, source_, iid, prompt_,
          CASE WHEN btrim(base_) = '' THEN r.default_branch ELSE btrim(base_) END,
          'agent/' || lower(ag.login) || '/' || n,
          CASE WHEN cap = 0 THEN hagane_agent_task_default_cost() ELSE cap END, at)
  RETURNING id, number INTO task_id, task_number;
END $$;

-- A repo's tasks, for those who read them, newest first: all of them
-- (num 0), or one. A task about a confidential issue is shown only to
-- those who see the issue (00104). cost and usage are null for those who
-- may not see what it cost.
CREATE FUNCTION hagane_agent_tasks(repo uuid, num bigint, state_ text, agent_login text, issue_no bigint, before bigint, lim int)
RETURNS TABLE (id uuid, number bigint, agent text, requested_by text, source text, issue_number bigint, prompt text,
               parent_number bigint, base text, branch text, pull_number bigint, runner text, state text, reason text,
               max_cost bigint, cost bigint, usage jsonb, created_at timestamptz, started_at timestamptz,
               finished_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT t.id, t.number, a.login, coalesce(q.login, ''), t.source, i.number, t.prompt, pt.number, t.base, t.branch, pr.number,
    t.runner, t.state, t.reason,
    CASE WHEN hagane_agent_task_sees_cost(t) THEN t.max_cost END,
    CASE WHEN hagane_agent_task_sees_cost(t) THEN t.cost END,
    CASE WHEN hagane_agent_task_sees_cost(t) THEN coalesce((SELECT jsonb_agg(jsonb_build_object('model', u.model,
        'input_tokens', u.input_tokens, 'output_tokens', u.output_tokens, 'cached_tokens', u.cached_tokens, 'cost', u.cost)
        ORDER BY u.model) FROM agent_task_usage u WHERE u.task_id = t.id), '[]') END,
    t.created_at, t.started_at, t.finished_at
  FROM agent_tasks t JOIN principals a ON a.id = t.agent_id
    LEFT JOIN principals q ON q.id = t.requested_by
    LEFT JOIN issues i ON i.id = t.issue_id
    LEFT JOIN issues pr ON pr.id = t.pull_id
    LEFT JOIN agent_tasks pt ON pt.id = t.parent_id
  WHERE t.repo_id = repo AND 'repo.agenttasks.read' = ANY(hagane_request_repo_perms(repo))
    AND (t.issue_id IS NULL OR NOT i.confidential OR hagane_sees_issue(t.issue_id))
    AND (num = 0 OR t.number = num) AND (state_ = '' OR t.state = state_)
    AND (agent_login = '' OR lower(a.login) = lower(agent_login)) AND (issue_no = 0 OR i.number = issue_no)
    AND (before = 0 OR t.number < before)
  ORDER BY t.number DESC LIMIT lim
$$;

-- Ends task t as state_ with reason_, revoking its token.
CREATE FUNCTION hagane_end_agent_task(t uuid, state_ text, reason_ text, at timestamptz) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE credentials c SET revoked_at = at FROM agent_tasks x
    WHERE x.id = t AND c.id = x.credential_id AND c.revoked_at IS NULL;
  UPDATE agent_tasks SET state = state_, reason = left(reason_, 4000), finished_at = at WHERE id = t;
$$;

-- Cancels a task that hasn't ended: for whoever asked for it, the agent's
-- human, and the repo's maintainers. '' or a problem: not_found,
-- forbidden, state.
CREATE FUNCTION hagane_cancel_agent_task(repo uuid, num bigint, at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t agent_tasks; me uuid := hagane_current_principal(); perms text[] := hagane_request_repo_perms(repo);
BEGIN
  IF NOT 'repo.agenttasks.read' = ANY(perms) THEN
    RETURN 'not_found';
  END IF;
  SELECT * INTO t FROM agent_tasks x WHERE x.repo_id = repo AND x.number = num FOR UPDATE;
  IF t.id IS NULL THEN
    RETURN 'not_found';
  END IF;
  IF NOT 'repo.agenttasks.write' = ANY(perms) OR NOT (t.requested_by = me OR 'repo.settings.write' = ANY(perms)
     OR EXISTS (SELECT 1 FROM principals a WHERE a.id = t.agent_id AND a.on_behalf_of = me)) THEN
    RETURN 'forbidden';
  END IF;
  IF t.state NOT IN ('queued', 'held', 'running') THEN
    RETURN 'state';
  END IF;
  PERFORM hagane_end_agent_task(t.id, 'cancelled', 'cancelled', at);
  RETURN '';
END $$;

-- A queued task claimed by its agent, with its own token: the task's
-- token is minted (secret, run task:<id>, narrowed to the repo and to
-- what the claiming token may do) and it runs. '' or a problem:
-- not_found, not_yours, state.
CREATE FUNCTION hagane_claim_agent_task(repo uuid, num bigint, secret bytea, expires timestamptz, at timestamptz,
                                        OUT problem text, OUT credential uuid, OUT token_expires timestamptz)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t agent_tasks; mine credentials;
BEGIN
  problem := '';
  IF NOT 'repo.agenttasks.read' = ANY(hagane_request_repo_perms(repo)) THEN
    problem := 'not_found';
    RETURN;
  END IF;
  SELECT * INTO t FROM agent_tasks x WHERE x.repo_id = repo AND x.number = num FOR UPDATE;
  IF t.id IS NULL THEN
    problem := 'not_found';
    RETURN;
  END IF;
  SELECT * INTO mine FROM credentials WHERE id = hagane_current_credential();
  IF t.agent_id IS DISTINCT FROM hagane_current_principal() OR mine.id IS NULL THEN
    problem := 'not_yours';
    RETURN;
  END IF;
  IF t.state <> 'queued' THEN
    problem := 'state';
    RETURN;
  END IF;
  token_expires := least(expires, coalesce(mine.expires_at, expires));
  IF token_expires <= at THEN
    problem := 'state';
    RETURN;
  END IF;
  INSERT INTO credentials (principal_id, kind, secret_hash, permissions, repo_ids, created_at, expires_at, name, created_by, run)
  VALUES (t.agent_id, 'token', secret, mine.permissions, ARRAY[repo], at, token_expires,
          'task ' || t.number, t.agent_id, 'task:' || t.id)
  RETURNING id INTO credential;
  UPDATE agent_tasks SET state = 'running', runner = 'external', credential_id = credential, started_at = at WHERE id = t.id;
END $$;

-- The running task whose token the caller holds, by repo and number.
CREATE FUNCTION hagane_my_agent_task(repo uuid, num bigint) RETURNS agent_tasks
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT t.* FROM agent_tasks t
  WHERE t.repo_id = repo AND t.number = num AND t.credential_id = hagane_current_credential()
    AND t.agent_id = hagane_current_principal()
$$;

-- Adds a report of what the task spent on model_, with its token. One
-- that takes it over its cap ends it (failed, budget). '' (still
-- running), over, or a problem: not_found, not_yours, state.
CREATE FUNCTION hagane_report_agent_task_usage(repo uuid, num bigint, model_ text, input_ bigint, output_ bigint,
                                               cached_ bigint, cost_ bigint, at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t agent_tasks;
BEGIN
  IF NOT 'repo.agenttasks.read' = ANY(hagane_request_repo_perms(repo)) THEN
    RETURN 'not_found';
  END IF;
  t := hagane_my_agent_task(repo, num);
  IF t.id IS NULL THEN
    RETURN 'not_yours';
  END IF;
  SELECT * INTO t FROM agent_tasks WHERE id = t.id FOR UPDATE;
  IF t.state <> 'running' THEN
    RETURN 'state';
  END IF;
  INSERT INTO agent_task_usage (task_id, model, input_tokens, output_tokens, cached_tokens, cost, reports, updated_at)
  VALUES (t.id, model_, input_, output_, cached_, cost_, 1, at)
  ON CONFLICT (task_id, model) DO UPDATE SET input_tokens = agent_task_usage.input_tokens + input_,
    output_tokens = agent_task_usage.output_tokens + output_, cached_tokens = agent_task_usage.cached_tokens + cached_,
    cost = agent_task_usage.cost + cost_, reports = agent_task_usage.reports + 1, updated_at = at;
  UPDATE agent_tasks SET cost = cost + cost_ WHERE id = t.id RETURNING * INTO t;
  IF t.cost > t.max_cost THEN
    PERFORM hagane_end_agent_task(t.id, 'failed', 'budget', at);
    RETURN 'over';
  END IF;
  RETURN '';
END $$;

-- Ends the running task whose token the caller holds, as it says. '' or a
-- problem: not_found, not_yours, state.
CREATE FUNCTION hagane_complete_agent_task(repo uuid, num bigint, success boolean, summary text, at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t agent_tasks;
BEGIN
  IF NOT 'repo.agenttasks.read' = ANY(hagane_request_repo_perms(repo)) THEN
    RETURN 'not_found';
  END IF;
  t := hagane_my_agent_task(repo, num);
  IF t.id IS NULL THEN
    RETURN 'not_yours';
  END IF;
  SELECT * INTO t FROM agent_tasks WHERE id = t.id FOR UPDATE;
  IF t.state <> 'running' THEN
    RETURN 'state';
  END IF;
  PERFORM hagane_end_agent_task(t.id, CASE WHEN success THEN 'succeeded' ELSE 'failed' END, summary, at);
  RETURN '';
END $$;

-- Whether ref is an agent task's branch in repo (by Hagane's id, or by
-- gitdb's): only that task's agent writes one.
CREATE FUNCTION hagane_is_agent_task_branch(repo uuid, ref text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT ref LIKE 'refs/heads/agent/%' AND EXISTS (SELECT 1 FROM agent_tasks t WHERE t.repo_id = repo AND 'refs/heads/' || t.branch = ref)
$$;
CREATE FUNCTION hagane_gitdb_is_agent_task_branch(grid bigint, ref text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT hagane_is_agent_task_branch(r.id, ref) FROM repos r WHERE r.gitdb_id = grid AND r.deleted_at IS NULL), false)
$$;

-- Housekeeping: tasks nobody claimed within a day fail (timeout), as do
-- running ones whose token has expired. How many.
CREATE FUNCTION hagane_agent_tasks_expire(now_at timestamptz, lim int) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int := 0; t uuid;
BEGIN
  FOR t IN SELECT x.id FROM agent_tasks x LEFT JOIN credentials c ON c.id = x.credential_id
           WHERE (x.state = 'queued' AND x.created_at < now_at - interval '1 day')
              OR (x.state = 'running' AND (c.id IS NULL OR c.expires_at <= now_at OR c.revoked_at IS NOT NULL))
           ORDER BY x.created_at LIMIT lim FOR UPDATE OF x SKIP LOCKED LOOP
    PERFORM hagane_end_agent_task(t, 'failed', 'timeout', now_at);
    n := n + 1;
  END LOOP;
  RETURN n;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_agent_task_default_cost(), hagane_agent_task_sees_cost(agent_tasks),
  hagane_create_agent_task(uuid, text, bigint, text, text, bigint, text, timestamptz),
  hagane_agent_tasks(uuid, bigint, text, text, bigint, bigint, int), hagane_end_agent_task(uuid, text, text, timestamptz),
  hagane_cancel_agent_task(uuid, bigint, timestamptz), hagane_claim_agent_task(uuid, bigint, bytea, timestamptz, timestamptz),
  hagane_my_agent_task(uuid, bigint),
  hagane_report_agent_task_usage(uuid, bigint, text, bigint, bigint, bigint, bigint, timestamptz),
  hagane_complete_agent_task(uuid, bigint, boolean, text, timestamptz), hagane_agent_tasks_expire(timestamptz, int),
  hagane_is_agent_task_branch(uuid, text), hagane_gitdb_is_agent_task_branch(bigint, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_agent_task_default_cost(),
  hagane_create_agent_task(uuid, text, bigint, text, text, bigint, text, timestamptz),
  hagane_agent_tasks(uuid, bigint, text, text, bigint, bigint, int),
  hagane_cancel_agent_task(uuid, bigint, timestamptz), hagane_claim_agent_task(uuid, bigint, bytea, timestamptz, timestamptz),
  hagane_report_agent_task_usage(uuid, bigint, text, bigint, bigint, bigint, bigint, timestamptz),
  hagane_complete_agent_task(uuid, bigint, boolean, text, timestamptz), hagane_agent_tasks_expire(timestamptz, int),
  hagane_is_agent_task_branch(uuid, text), hagane_gitdb_is_agent_task_branch(bigint, text) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_gitdb_is_agent_task_branch(bigint, text);
DROP FUNCTION hagane_is_agent_task_branch(uuid, text);
DROP FUNCTION hagane_agent_tasks_expire(timestamptz, int);
DROP FUNCTION hagane_complete_agent_task(uuid, bigint, boolean, text, timestamptz);
DROP FUNCTION hagane_report_agent_task_usage(uuid, bigint, text, bigint, bigint, bigint, bigint, timestamptz);
DROP FUNCTION hagane_my_agent_task(uuid, bigint);
DROP FUNCTION hagane_claim_agent_task(uuid, bigint, bytea, timestamptz, timestamptz);
DROP FUNCTION hagane_cancel_agent_task(uuid, bigint, timestamptz);
DROP FUNCTION hagane_end_agent_task(uuid, text, text, timestamptz);
DROP FUNCTION hagane_agent_tasks(uuid, bigint, text, text, bigint, bigint, int);
DROP FUNCTION hagane_create_agent_task(uuid, text, bigint, text, text, bigint, text, timestamptz);
DROP FUNCTION hagane_agent_task_sees_cost(agent_tasks);
DROP FUNCTION hagane_agent_task_default_cost();
DROP TABLE agent_task_usage;
DROP TABLE agent_tasks;
