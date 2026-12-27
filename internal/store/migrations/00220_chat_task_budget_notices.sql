-- +goose Up
-- Agents in chat, slice 3 (docs/design/chat.md, CH5 plan): a task held,
-- or ended, for budget says so in its thread, with the budget it hit. The
-- notice keeps what it is about (notice_data), so whoever may raise that
-- budget is offered its setting in place: the org's monthly budget
-- (setAgentBudgets) or the agent's (updateAgent's task_budget), the same
-- audited calls as ever. A task's own limit isn't raised.

ALTER TABLE chat_messages ADD COLUMN notice_data jsonb;
ALTER TABLE chat_messages ADD CONSTRAINT chat_messages_notice_data CHECK (notice_data IS NULL OR notice);

-- +goose StatementBegin
-- Task t's thread, its row made if nobody has written there yet.
CREATE FUNCTION hagane_agent_task_conversation(t agent_tasks) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF t.issue_id IS NULL THEN
    INSERT INTO conversations (id, kind, enterprise_id, org_id, repo_id, agent_task_id, created_at)
    SELECT t.id, 'task', t.enterprise_id, r.org_id, t.repo_id, t.id, t.created_at FROM repos r WHERE r.id = t.repo_id
    ON CONFLICT DO NOTHING;
    RETURN t.id;
  END IF;
  INSERT INTO conversations (id, kind, enterprise_id, org_id, repo_id, issue_id, created_at)
  SELECT i.id, 'thread', r.enterprise_id, r.org_id, r.id, i.id, t.created_at FROM issues i JOIN repos r ON r.id = i.repo_id WHERE i.id = t.issue_id
  ON CONFLICT DO NOTHING;
  RETURN t.issue_id;
END $$;

-- Dollars, from millionths, as the SPA's dollars() writes them: cents,
-- or up to six places under a cent.
CREATE FUNCTION hagane_dollars(n bigint) RETURNS text
LANGUAGE sql IMMUTABLE AS $$
  SELECT '$' || CASE WHEN n <> 0 AND abs(n) < 10000 THEN rtrim(to_char(n / 1000000.0, 'FM0.000000'), '0')
    ELSE to_char(n / 1000000.0, 'FM999,999,999,990.00') END
$$;

-- Tells task NEW's thread when it is made held, or ends, for budget.
CREATE FUNCTION hagane_agent_task_budget_notice() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE org orgs; ag principals; b agent_budgets; l agent_task_limits; m date; held boolean; scope text; lim bigint;
  what text; body_ text; mid uuid;
BEGIN
  IF NEW.reason IS DISTINCT FROM 'budget' THEN
    RETURN NULL;
  END IF;
  IF TG_OP = 'INSERT' AND NEW.state = 'held' THEN
    held := true;
  ELSIF TG_OP = 'UPDATE' AND NEW.state = 'failed' AND OLD.state IS DISTINCT FROM 'failed' THEN
    held := false;
  ELSE
    RETURN NULL;
  END IF;
  SELECT o.* INTO org FROM repos r JOIN orgs o ON o.id = r.org_id WHERE r.id = NEW.repo_id;
  SELECT * INTO ag FROM principals WHERE id = NEW.agent_id;
  SELECT * INTO b FROM agent_budgets WHERE org_id = org.id;
  SELECT * INTO l FROM agent_task_limits WHERE agent_id = NEW.agent_id;
  m := hagane_agent_month(coalesce(NEW.finished_at, NEW.created_at));
  -- Which it hit, as hagane_agent_task_hold and the usage report decide.
  IF NOT held AND NEW.cost > NEW.max_cost THEN
    scope := 'task'; lim := NEW.max_cost;
    what := 'its own limit (' || hagane_dollars(lim) || ')';
  ELSIF b.monthly_cost IS NOT NULL
    AND (SELECT coalesce(sum(s.cost), 0) FROM agent_task_spend s WHERE s.org_id = org.id AND s.month = m) >= b.monthly_cost THEN
    scope := 'org'; lim := b.monthly_cost;
    what := org.login || '''s monthly agent budget (' || hagane_dollars(lim) || ')';
  ELSIF l.monthly_cost IS NOT NULL
    AND (SELECT coalesce(sum(s.cost), 0) FROM agent_task_spend s WHERE s.agent_id = NEW.agent_id AND s.month = m) >= l.monthly_cost THEN
    scope := 'agent'; lim := l.monthly_cost;
    what := ag.login || '''s monthly budget (' || hagane_dollars(lim) || ')';
  ELSE
    RETURN NULL;
  END IF;
  body_ := CASE WHEN held
    THEN 'Task ' || NEW.number || ' is held: ' || what || ' is spent for this month. It starts when the budget is raised or the month turns.'
    ELSE 'Task ' || NEW.number || ' stopped: it went over ' || what || '.' END;
  mid := hagane_chat_notice(hagane_agent_task_conversation(NEW), body_, coalesce(NEW.finished_at, NEW.created_at));
  UPDATE chat_messages SET notice_data = jsonb_build_object('kind', 'budget', 'outcome', CASE WHEN held THEN 'held' ELSE 'ended' END,
      'scope', scope, 'limit', lim, 'org_id', org.id, 'agent_id', NEW.agent_id, 'task_id', NEW.id, 'number', NEW.number)
  WHERE id = mid;
  RETURN NULL;
END $$;

-- What a budget notice is about, as the request may see it: the org's
-- and agent's logins, and whether it may raise that budget.
CREATE FUNCTION hagane_chat_notice_budget(mid uuid,
  OUT outcome text, OUT scope text, OUT lim bigint, OUT org text, OUT agent text, OUT can_raise boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT d->>'outcome', d->>'scope', (d->>'limit')::bigint, o.login, a.login,
    CASE d->>'scope'
      WHEN 'org' THEN coalesce('org.agentbudgets.write' = ANY(hagane_request_org_perms(o.id)), false)
      WHEN 'agent' THEN coalesce(hagane_can_manage(a.id), false)
      ELSE false END
  FROM chat_messages x, LATERAL (SELECT x.notice_data AS d) dd
  JOIN orgs o ON o.id = (dd.d->>'org_id')::uuid
  JOIN principals a ON a.id = (dd.d->>'agent_id')::uuid
  WHERE x.id = mid AND x.notice AND x.deleted_at IS NULL AND dd.d->>'kind' = 'budget' AND hagane_chat_reads(x.conversation_id)
$$;
-- +goose StatementEnd

CREATE TRIGGER agent_tasks_budget_notice AFTER INSERT OR UPDATE OF state ON agent_tasks
  FOR EACH ROW EXECUTE FUNCTION hagane_agent_task_budget_notice();

REVOKE ALL ON FUNCTION hagane_agent_task_conversation(agent_tasks), hagane_chat_notice_budget(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_chat_notice_budget(uuid) TO hagane_app;

-- +goose Down
DROP TRIGGER agent_tasks_budget_notice ON agent_tasks;
DROP FUNCTION hagane_chat_notice_budget(uuid);
DROP FUNCTION hagane_agent_task_budget_notice();
DROP FUNCTION hagane_dollars(bigint);
DROP FUNCTION hagane_agent_task_conversation(agent_tasks);
ALTER TABLE chat_messages DROP CONSTRAINT chat_messages_notice_data;
ALTER TABLE chat_messages DROP COLUMN notice_data;
