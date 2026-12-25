-- Agent tasks T4 (docs/design/agent-tasks.md §Budgets): what tasks may
-- spend, and how many run at once.
--   - An org's owners set its monthly cost (none by default) and how many
--     of its tasks are active at once (20): PUT /orgs/{org}/agent-budgets.
--   - Whoever manages an agent sets its monthly cost (none), how many of
--     its tasks are active at once (3) and its default cost per task ($20),
--     on the agent (updateAgent).
--   - A task over a concurrency limit, or that would start over a monthly
--     budget, is held (reason concurrency or budget) and queued by itself
--     when a task ends, a budget is raised, or the month turns.
--   - A usage report that takes a task over its cap, or its agent or org
--     over a monthly budget, ends that task: token revoked, Actions run
--     cancelled, failed with reason budget. Others run on, each ending on
--     its own next report.
-- Months are calendar months in UTC. Active is queued or running: a queued
-- task holds its place until it's claimed, dispatched or times out.

-- +goose Up
CREATE TABLE agent_budgets (
  org_id       uuid PRIMARY KEY REFERENCES orgs ON DELETE CASCADE,
  monthly_cost bigint CHECK (monthly_cost > 0),
  max_running  int NOT NULL DEFAULT 20 CHECK (max_running BETWEEN 1 AND 10000),
  updated_at   timestamptz NOT NULL
);
ALTER TABLE agent_budgets ENABLE ROW LEVEL SECURITY;

CREATE TABLE agent_task_limits (
  agent_id     uuid PRIMARY KEY REFERENCES principals ON DELETE CASCADE,
  monthly_cost bigint CHECK (monthly_cost > 0),
  max_running  int NOT NULL DEFAULT 3 CHECK (max_running BETWEEN 1 AND 1000),
  max_cost     bigint NOT NULL DEFAULT 20000000 CHECK (max_cost > 0),
  updated_at   timestamptz NOT NULL
);
ALTER TABLE agent_task_limits ENABLE ROW LEVEL SECURITY;

-- What each agent's tasks in an org reported spending, per month.
CREATE TABLE agent_task_spend (
  org_id   uuid NOT NULL REFERENCES orgs ON DELETE CASCADE,
  agent_id uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  month    date NOT NULL,
  cost     bigint NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, month, agent_id)
);
ALTER TABLE agent_task_spend ENABLE ROW LEVEL SECURITY;

-- When a held task was queued: a day's wait to be claimed starts then.
ALTER TABLE agent_tasks ADD COLUMN queued_at timestamptz;
CREATE INDEX agent_tasks_held ON agent_tasks (repo_id, created_at) WHERE state = 'held';

-- +goose StatementBegin
CREATE FUNCTION hagane_agent_month(at timestamptz) RETURNS date
LANGUAGE sql IMMUTABLE AS $$ SELECT date_trunc('month', at AT TIME ZONE 'UTC')::date $$;

-- One at a time per org: who's active, and who's let through.
CREATE FUNCTION hagane_agent_task_lock(org uuid) RETURNS void
LANGUAGE sql VOLATILE AS $$ SELECT pg_advisory_xact_lock(hashtextextended('agent_tasks:' || org::text, 0)) $$;

-- Why t can't be active at at, besides itself: budget, concurrency, or ''.
CREATE FUNCTION hagane_agent_task_hold(t agent_tasks, at timestamptz) RETURNS text
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE org uuid; b agent_budgets; l agent_task_limits; m date := hagane_agent_month(at);
BEGIN
  SELECT r.org_id INTO org FROM repos r WHERE r.id = t.repo_id;
  SELECT * INTO b FROM agent_budgets WHERE org_id = org;
  SELECT * INTO l FROM agent_task_limits WHERE agent_id = t.agent_id;
  IF b.monthly_cost IS NOT NULL
     AND (SELECT coalesce(sum(s.cost), 0) FROM agent_task_spend s WHERE s.org_id = org AND s.month = m) >= b.monthly_cost THEN
    RETURN 'budget';
  END IF;
  IF l.monthly_cost IS NOT NULL
     AND (SELECT coalesce(sum(s.cost), 0) FROM agent_task_spend s WHERE s.agent_id = t.agent_id AND s.month = m) >= l.monthly_cost THEN
    RETURN 'budget';
  END IF;
  IF (SELECT count(*) FROM agent_tasks x JOIN repos r ON r.id = x.repo_id
      WHERE r.org_id = org AND x.state IN ('queued', 'running') AND x.id <> t.id) >= coalesce(b.max_running, 20) THEN
    RETURN 'concurrency';
  END IF;
  IF (SELECT count(*) FROM agent_tasks x WHERE x.agent_id = t.agent_id AND x.state IN ('queued', 'running') AND x.id <> t.id)
     >= coalesce(l.max_running, 3) THEN
    RETURN 'concurrency';
  END IF;
  RETURN '';
END $$;

-- A new task: its agent's default cap (which a task's own can only
-- lower), and held if it can't be active yet. The API's and the
-- triggers' alike.
CREATE FUNCTION hagane_agent_task_admit() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE org uuid; l agent_task_limits; why text; me principals;
BEGIN
  SELECT r.org_id INTO org FROM repos r WHERE r.id = NEW.repo_id;
  PERFORM hagane_agent_task_lock(org);
  SELECT * INTO l FROM agent_task_limits WHERE agent_id = NEW.agent_id;
  IF l.agent_id IS NOT NULL THEN
    NEW.max_cost := CASE WHEN NEW.max_cost >= hagane_agent_task_default_cost() THEN l.max_cost ELSE least(NEW.max_cost, l.max_cost) END;
  END IF;
  NEW.queued_at := NEW.created_at;
  IF NEW.state = 'queued' THEN
    why := hagane_agent_task_hold(NEW, NEW.created_at);
    IF why <> '' THEN
      NEW.state := 'held';
      NEW.reason := why;
      NEW.queued_at := NULL;
      SELECT * INTO me FROM principals WHERE id = NEW.requested_by;
      INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, resource, detail)
      VALUES (NEW.enterprise_id, org, NEW.created_at, 'agenttask.budget', 'AgentTaskHold', me.id, coalesce(me.login, ''),
              coalesce(me.kind, ''), 'agent_task:' || NEW.id,
              jsonb_build_object('number', NEW.number, 'repo_id', NEW.repo_id, 'outcome', 'held', 'reason', why));
    END IF;
  END IF;
  RETURN NEW;
END $$;

-- Queues the org's held tasks that may be active now, oldest first, as
-- the API's createRepoAgentTask would have. How many.
CREATE FUNCTION hagane_agent_tasks_release(org uuid, at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t agent_tasks; n int := 0; me principals; ag principals; r repos;
BEGIN
  PERFORM hagane_agent_task_lock(org);
  FOR t IN SELECT x.* FROM agent_tasks x JOIN repos rr ON rr.id = x.repo_id
           WHERE rr.org_id = org AND x.state = 'held' ORDER BY x.created_at, x.number LOOP
    IF hagane_agent_task_hold(t, at) <> '' THEN
      CONTINUE;
    END IF;
    UPDATE agent_tasks SET state = 'queued', reason = '', queued_at = at WHERE id = t.id AND state = 'held';
    SELECT * INTO me FROM principals WHERE id = t.requested_by;
    SELECT * INTO ag FROM principals WHERE id = t.agent_id;
    SELECT * INTO r FROM repos WHERE id = t.repo_id;
    INSERT INTO events (enterprise_id, type, org_id, repo_id, perm, actor_id, actor_login, actor_kind, on_behalf_of, on_behalf_login, payload, at)
    VALUES (t.enterprise_id, 'agent_task.queued', org, t.repo_id, 'repo.agenttasks.read', me.id, coalesce(me.login, ''),
            coalesce(me.kind, 'user'), NULL, '', jsonb_build_object('task', t.id, 'number', t.number, 'agent', ag.login), at);
    n := n + 1;
  END LOOP;
  RETURN n;
END $$;

-- A task that stops being active lets the org's held ones through.
CREATE FUNCTION hagane_agent_task_freed() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_agent_tasks_release((SELECT r.org_id FROM repos r WHERE r.id = NEW.repo_id), coalesce(NEW.finished_at, now()));
  RETURN NULL;
END $$;

-- Housekeeping: held tasks that may go now, for when the month turned. A
-- worker's.
CREATE FUNCTION hagane_agent_tasks_release_all(at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE org uuid; n int := 0;
BEGIN
  PERFORM hagane_worker_only();
  FOR org IN SELECT DISTINCT r.org_id FROM agent_tasks x JOIN repos r ON r.id = x.repo_id WHERE x.state = 'held' LOOP
    n := n + hagane_agent_tasks_release(org, at);
  END LOOP;
  RETURN n;
END $$;

-- Held tasks now, by reason: for the metric. A worker's.
CREATE FUNCTION hagane_agent_tasks_held() RETURNS TABLE (reason text, n bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT x.reason, count(*) FROM agent_tasks x WHERE x.state = 'held' GROUP BY x.reason;
END $$;

-- Stops a task's Actions run, as cancelWorkflowRun does.
CREATE FUNCTION hagane_agent_task_stop_run(run bigint, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; j workflow_jobs;
BEGIN
  SELECT * INTO w FROM workflow_runs WHERE id = run FOR UPDATE;
  IF w.id IS NULL OR w.status NOT IN ('waiting', 'queued', 'running') THEN
    RETURN;
  END IF;
  FOR j IN UPDATE workflow_jobs SET status = 'cancelled' WHERE run_id = w.id AND status IN ('waiting', 'blocked', 'queued', 'running')
           RETURNING * LOOP
    UPDATE job_tasks SET status = 'cancelled', stopped_at = now_at, updated_at = now_at WHERE job_id = j.id AND status = 'running';
    PERFORM hagane_actions_status(j.id, now_at);
  END LOOP;
  PERFORM hagane_actions_release(w.id, now_at);
  UPDATE workflow_runs SET status = 'cancelled', finished_at = now_at WHERE id = w.id AND status = 'waiting';
END $$;

-- T1's, with the month's spend and the monthly budgets: a report that
-- takes the task over its cap, or its agent or org over its month's
-- budget, ends it (failed, budget) and stops its run.
CREATE OR REPLACE FUNCTION hagane_report_agent_task_usage(repo uuid, num bigint, model_ text, input_ bigint, output_ bigint,
                                               cached_ bigint, cost_ bigint, at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t agent_tasks; org uuid; m date := hagane_agent_month(at); b agent_budgets; l agent_task_limits; over text := '';
  me principals;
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
  SELECT r.org_id INTO org FROM repos r WHERE r.id = repo;
  INSERT INTO agent_task_spend (org_id, agent_id, month, cost) VALUES (org, t.agent_id, m, cost_)
  ON CONFLICT (org_id, month, agent_id) DO UPDATE SET cost = agent_task_spend.cost + cost_;
  SELECT * INTO b FROM agent_budgets WHERE org_id = org;
  SELECT * INTO l FROM agent_task_limits WHERE agent_id = t.agent_id;
  IF t.cost > t.max_cost THEN
    over := 'task';
  ELSIF b.monthly_cost IS NOT NULL AND (SELECT sum(s.cost) FROM agent_task_spend s WHERE s.org_id = org AND s.month = m) > b.monthly_cost THEN
    over := 'org';
  ELSIF l.monthly_cost IS NOT NULL AND (SELECT sum(s.cost) FROM agent_task_spend s WHERE s.agent_id = t.agent_id AND s.month = m) > l.monthly_cost THEN
    over := 'agent';
  END IF;
  IF over = '' THEN
    RETURN '';
  END IF;
  PERFORM hagane_end_agent_task(t.id, 'failed', 'budget', at);
  IF t.run_id IS NOT NULL THEN
    PERFORM hagane_agent_task_stop_run(t.run_id, at);
  END IF;
  SELECT * INTO me FROM principals WHERE id = hagane_current_principal();
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, credential_id, resource, detail)
  VALUES (t.enterprise_id, org, at, 'agenttask.budget', 'ReportRepoAgentTaskUsage', me.id, coalesce(me.login, ''), coalesce(me.kind, ''),
          hagane_current_credential(), 'agent_task:' || t.id,
          jsonb_build_object('number', t.number, 'repo_id', repo, 'outcome', 'ended', 'budget', over, 'cost', t.cost, 'max_cost', t.max_cost));
  RETURN 'over';
END $$;

-- T1's, timing a held task's day from when it was queued.
CREATE OR REPLACE FUNCTION hagane_agent_tasks_expire(now_at timestamptz, lim int) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int := 0; t uuid;
BEGIN
  FOR t IN SELECT x.id FROM agent_tasks x LEFT JOIN credentials c ON c.id = x.credential_id
           WHERE (x.state = 'queued' AND coalesce(x.queued_at, x.created_at) < now_at - interval '1 day')
              OR (x.state = 'running' AND (c.id IS NULL OR c.expires_at <= now_at OR c.revoked_at IS NOT NULL))
           ORDER BY x.created_at LIMIT lim FOR UPDATE OF x SKIP LOCKED LOOP
    PERFORM hagane_end_agent_task(t, 'failed', 'timeout', now_at);
    n := n + 1;
  END LOOP;
  RETURN n;
END $$;

-- T3's timeline, with held tasks: agent_task_held when one is made held,
-- and agent_task_started when it's let through.
CREATE OR REPLACE FUNCTION hagane_agent_task_timeline() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE ag_login text; kind_ text; data_ jsonb; actor uuid; at_ timestamptz;
BEGIN
  IF NEW.issue_id IS NULL THEN
    RETURN NULL;
  END IF;
  SELECT p.login INTO ag_login FROM principals p WHERE p.id = NEW.agent_id;
  data_ := jsonb_build_object('task', NEW.number, 'agent', ag_login, 'source', NEW.source);
  IF TG_OP = 'INSERT' OR (OLD.state = 'held' AND NEW.state = 'queued') THEN
    kind_ := CASE WHEN NEW.state = 'held' THEN 'agent_task_held' ELSE 'agent_task_started' END;
    actor := NEW.requested_by;
    at_ := CASE WHEN TG_OP = 'INSERT' THEN NEW.created_at ELSE coalesce(NEW.queued_at, now()) END;
    IF NEW.state = 'held' THEN
      data_ := data_ || jsonb_build_object('reason', NEW.reason);
    END IF;
    IF NEW.parent_id IS NOT NULL THEN
      data_ := data_ || jsonb_build_object('parent', (SELECT t.number FROM agent_tasks t WHERE t.id = NEW.parent_id));
    END IF;
  ELSIF NEW.state IN ('succeeded', 'failed', 'cancelled') AND OLD.state NOT IN ('succeeded', 'failed', 'cancelled') THEN
    kind_ := 'agent_task_finished';
    actor := NEW.agent_id;
    at_ := coalesce(NEW.finished_at, now());
    data_ := data_ || jsonb_build_object('state', NEW.state, 'reason', left(NEW.reason, 280));
  ELSIF NEW.pull_id IS NOT NULL AND OLD.pull_id IS NULL AND NEW.parent_id IS NULL THEN
    kind_ := 'agent_task_pull_opened';
    actor := NEW.agent_id;
    at_ := now();
    data_ := data_ || jsonb_build_object('pull', (SELECT i.number FROM issues i WHERE i.id = NEW.pull_id));
  ELSE
    RETURN NULL;
  END IF;
  INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, data, at) VALUES (NEW.issue_id, NEW.repo_id, kind_, actor, data_, at_);
  RETURN NULL;
END $$;

-- The org's budgets and this month's spend, for those who read them.
-- monthly_cost 0 is none.
CREATE FUNCTION hagane_agent_budgets(org uuid, at timestamptz)
RETURNS TABLE (monthly_cost bigint, max_running int, spent bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(b.monthly_cost, 0), coalesce(b.max_running, 20),
    (SELECT coalesce(sum(s.cost), 0) FROM agent_task_spend s WHERE s.org_id = org AND s.month = hagane_agent_month(at))::bigint
  FROM (SELECT 1) one LEFT JOIN agent_budgets b ON b.org_id = org
  WHERE 'org.agentbudgets.read' = ANY(hagane_request_org_perms(org))
$$;

-- Sets them, for the org's owners, and lets held tasks through that now
-- may go. '' or forbidden.
CREATE FUNCTION hagane_set_agent_budgets(org uuid, monthly bigint, running int, at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT 'org.agentbudgets.write' = ANY(hagane_request_org_perms(org)) THEN
    RETURN 'forbidden';
  END IF;
  INSERT INTO agent_budgets (org_id, monthly_cost, max_running, updated_at) VALUES (org, nullif(monthly, 0), running, at)
  ON CONFLICT (org_id) DO UPDATE SET monthly_cost = EXCLUDED.monthly_cost, max_running = EXCLUDED.max_running, updated_at = at;
  PERFORM hagane_agent_tasks_release(org, at);
  RETURN '';
END $$;

-- An org's month, by agent: what its tasks reported spending, and how many
-- were made, for those who read its budgets.
CREATE FUNCTION hagane_agent_usage(org uuid, m date) RETURNS TABLE (agent text, cost bigint, tasks bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH spend AS (SELECT s.agent_id, s.cost FROM agent_task_spend s WHERE s.org_id = org AND s.month = m),
  made AS (SELECT x.agent_id, count(*) AS n FROM agent_tasks x JOIN repos r ON r.id = x.repo_id
           WHERE r.org_id = org AND hagane_agent_month(x.created_at) = m GROUP BY x.agent_id)
  SELECT p.login, coalesce(spend.cost, 0)::bigint, coalesce(made.n, 0)::bigint
  FROM spend FULL JOIN made ON made.agent_id = spend.agent_id
  JOIN principals p ON p.id = coalesce(spend.agent_id, made.agent_id)
  WHERE 'org.agentbudgets.read' = ANY(hagane_request_org_perms(org))
  ORDER BY 2 DESC, 1
$$;

-- Agents' own limits, for those who see the agents: none set is the
-- defaults (no monthly cost, 3 active, $20 a task).
CREATE FUNCTION hagane_agent_task_limits(agents uuid[]) RETURNS TABLE (agent_id uuid, monthly_cost bigint, max_running int, max_cost bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT a.id, coalesce(l.monthly_cost, 0), coalesce(l.max_running, 3), coalesce(l.max_cost, hagane_agent_task_default_cost())
  FROM principals a LEFT JOIN agent_task_limits l ON l.agent_id = a.id
  WHERE a.id = ANY(agents) AND a.kind = 'agent'
    AND EXISTS (SELECT 1 FROM org_members m WHERE m.principal_id = a.id AND 'org.agents.read' = ANY(hagane_request_org_perms(m.org_id)))
$$;

-- Sets an agent's, for whoever manages it (hagane_can_manage), with a
-- default for what isn't given (NULL), and lets its orgs' held tasks
-- through. '' or forbidden.
CREATE FUNCTION hagane_set_agent_task_limits(agent uuid, monthly bigint, running int, cap bigint, at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE org uuid;
BEGIN
  IF NOT hagane_can_manage(agent) THEN
    RETURN 'forbidden';
  END IF;
  INSERT INTO agent_task_limits (agent_id, monthly_cost, max_running, max_cost, updated_at)
  VALUES (agent, nullif(monthly, 0), coalesce(running, 3), coalesce(cap, hagane_agent_task_default_cost()), at)
  ON CONFLICT (agent_id) DO UPDATE SET
    monthly_cost = CASE WHEN monthly IS NULL THEN agent_task_limits.monthly_cost ELSE nullif(monthly, 0) END,
    max_running = coalesce(running, agent_task_limits.max_running), max_cost = coalesce(cap, agent_task_limits.max_cost), updated_at = at;
  FOR org IN SELECT m.org_id FROM org_members m WHERE m.principal_id = agent LOOP
    PERFORM hagane_agent_tasks_release(org, at);
  END LOOP;
  RETURN '';
END $$;
-- +goose StatementEnd
CREATE TRIGGER agent_task_admit BEFORE INSERT ON agent_tasks FOR EACH ROW EXECUTE FUNCTION hagane_agent_task_admit();
CREATE TRIGGER agent_task_freed AFTER UPDATE OF state ON agent_tasks FOR EACH ROW
  WHEN (OLD.state IN ('queued', 'running') AND NEW.state IN ('succeeded', 'failed', 'cancelled'))
  EXECUTE FUNCTION hagane_agent_task_freed();

REVOKE ALL ON FUNCTION hagane_agent_task_lock(uuid), hagane_agent_task_hold(agent_tasks, timestamptz),
  hagane_agent_tasks_release(uuid, timestamptz), hagane_agent_tasks_release_all(timestamptz), hagane_agent_tasks_held(),
  hagane_agent_task_stop_run(bigint, timestamptz), hagane_agent_budgets(uuid, timestamptz),
  hagane_set_agent_budgets(uuid, bigint, int, timestamptz), hagane_agent_usage(uuid, date), hagane_agent_task_limits(uuid[]),
  hagane_set_agent_task_limits(uuid, bigint, int, bigint, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_agent_tasks_release_all(timestamptz), hagane_agent_tasks_held(), hagane_agent_budgets(uuid, timestamptz),
  hagane_set_agent_budgets(uuid, bigint, int, timestamptz), hagane_agent_usage(uuid, date), hagane_agent_task_limits(uuid[]),
  hagane_set_agent_task_limits(uuid, bigint, int, bigint, timestamptz) TO hagane_app;

-- +goose Down
DROP TRIGGER agent_task_freed ON agent_tasks;
DROP TRIGGER agent_task_admit ON agent_tasks;
DROP FUNCTION hagane_set_agent_task_limits(uuid, bigint, int, bigint, timestamptz);
DROP FUNCTION hagane_agent_task_limits(uuid[]);
DROP FUNCTION hagane_agent_usage(uuid, date);
DROP FUNCTION hagane_set_agent_budgets(uuid, bigint, int, timestamptz);
DROP FUNCTION hagane_agent_budgets(uuid, timestamptz);
DROP FUNCTION hagane_agent_task_stop_run(bigint, timestamptz);
DROP FUNCTION hagane_agent_tasks_held();
DROP FUNCTION hagane_agent_tasks_release_all(timestamptz);
DROP FUNCTION hagane_agent_task_freed();
DROP FUNCTION hagane_agent_tasks_release(uuid, timestamptz);
DROP FUNCTION hagane_agent_task_admit();
DROP FUNCTION hagane_agent_task_hold(agent_tasks, timestamptz);
DROP FUNCTION hagane_agent_task_lock(uuid);
DROP FUNCTION hagane_agent_month(timestamptz);
DROP INDEX agent_tasks_held;
ALTER TABLE agent_tasks DROP COLUMN queued_at;
DROP TABLE agent_task_spend;
DROP TABLE agent_task_limits;
DROP TABLE agent_budgets;
-- T1's and T3's functions, as they were.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_report_agent_task_usage(repo uuid, num bigint, model_ text, input_ bigint, output_ bigint,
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

CREATE OR REPLACE FUNCTION hagane_agent_tasks_expire(now_at timestamptz, lim int) RETURNS int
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

CREATE OR REPLACE FUNCTION hagane_agent_task_timeline() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE ag_login text; kind_ text; data_ jsonb; actor uuid; at_ timestamptz;
BEGIN
  IF NEW.issue_id IS NULL THEN
    RETURN NULL;
  END IF;
  SELECT p.login INTO ag_login FROM principals p WHERE p.id = NEW.agent_id;
  data_ := jsonb_build_object('task', NEW.number, 'agent', ag_login, 'source', NEW.source);
  IF TG_OP = 'INSERT' THEN
    kind_ := 'agent_task_started';
    actor := NEW.requested_by;
    at_ := NEW.created_at;
    IF NEW.parent_id IS NOT NULL THEN
      data_ := data_ || jsonb_build_object('parent', (SELECT t.number FROM agent_tasks t WHERE t.id = NEW.parent_id));
    END IF;
  ELSIF NEW.state IN ('succeeded', 'failed', 'cancelled') AND OLD.state NOT IN ('succeeded', 'failed', 'cancelled') THEN
    kind_ := 'agent_task_finished';
    actor := NEW.agent_id;
    at_ := coalesce(NEW.finished_at, now());
    data_ := data_ || jsonb_build_object('state', NEW.state, 'reason', left(NEW.reason, 280));
  ELSIF NEW.pull_id IS NOT NULL AND OLD.pull_id IS NULL AND NEW.parent_id IS NULL THEN
    kind_ := 'agent_task_pull_opened';
    actor := NEW.agent_id;
    at_ := now();
    data_ := data_ || jsonb_build_object('pull', (SELECT i.number FROM issues i WHERE i.id = NEW.pull_id));
  ELSE
    RETURN NULL;
  END IF;
  INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, data, at) VALUES (NEW.issue_id, NEW.repo_id, kind_, actor, data_, at_);
  RETURN NULL;
END $$;
-- +goose StatementEnd
