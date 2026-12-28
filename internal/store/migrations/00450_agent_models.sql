-- Allowlists of models and providers for agent tasks
-- (docs/design/agent-models.md).
--   - An org's owners set a list of provider/model entries, * a run of any
--     characters (anthropic/claude-*): PUT /orgs/{org}/agent-models. None
--     (the default) allows every model, as before.
--   - Whoever manages an agent may narrow it for that agent (updateAgent's
--     models): each entry must be within one of the org's.
--   - A task's allowlist is the agent's entries still within the org's, or
--     the org's when the agent has none, or the agent's when the org has
--     none.
--   - A usage report naming a model outside it ends the task (failed,
--     reason model), revokes its token and stops its run, as one over a
--     budget does. What it reported is still counted: it was spent.
--   - A task's Actions jobs are given the list (HAGANE_ALLOWED_MODELS and
--     the OIDC token's hagane_models), for a model gateway to enforce.
-- Names are normalised in Go (internal/agentmodels) before they get here:
-- the store matches provider/model with * as LIKE's %.

-- +goose Up
CREATE TABLE agent_model_allowlists (
  org_id     uuid PRIMARY KEY REFERENCES orgs ON DELETE CASCADE,
  models     text[] NOT NULL CHECK (cardinality(models) BETWEEN 1 AND 100),
  updated_at timestamptz NOT NULL
);
ALTER TABLE agent_model_allowlists ENABLE ROW LEVEL SECURITY;

CREATE TABLE agent_model_narrowing (
  agent_id   uuid PRIMARY KEY REFERENCES principals ON DELETE CASCADE,
  models     text[] NOT NULL CHECK (cardinality(models) BETWEEN 1 AND 100),
  updated_at timestamptz NOT NULL
);
ALTER TABLE agent_model_narrowing ENABLE ROW LEVEL SECURITY;

-- +goose StatementBegin
-- Whether model (provider/model, normalised) is matched by entry: its
-- provider, or *, and its model with * as any run of characters.
CREATE FUNCTION hagane_agent_model_match(entry text, model text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT (split_part(entry, '/', 1) = '*' OR split_part(entry, '/', 1) = split_part(model, '/', 1))
    AND substr(model, strpos(model, '/') + 1) LIKE
        replace(replace(replace(replace(substr(entry, strpos(entry, '/') + 1), '\', '\\'), '%', '\%'), '_', '\_'), '*', '%')
$$;

-- Whether some entry of list matches model.
CREATE FUNCTION hagane_agent_models_match(list text[], model text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT EXISTS (SELECT 1 FROM unnest(list) e WHERE hagane_agent_model_match(e, model))
$$;

-- The allowlist of agent's tasks in org: restricted false is every model.
CREATE FUNCTION hagane_agent_models_effective(org uuid, agent uuid, OUT restricted boolean, OUT models text[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE o text[]; a text[];
BEGIN
  SELECT l.models INTO o FROM agent_model_allowlists l WHERE l.org_id = org;
  SELECT n.models INTO a FROM agent_model_narrowing n WHERE n.agent_id = agent;
  IF o IS NULL AND a IS NULL THEN
    restricted := false; models := '{}';
  ELSIF a IS NULL THEN
    restricted := true; models := o;
  ELSIF o IS NULL THEN
    restricted := true; models := a;
  ELSE
    restricted := true;
    models := coalesce((SELECT array_agg(e ORDER BY i) FROM unnest(a) WITH ORDINALITY x(e, i) WHERE hagane_agent_models_match(o, e)), '{}');
  END IF;
END $$;

-- The org's list, for those who read it: empty is every model.
CREATE FUNCTION hagane_agent_models(org uuid) RETURNS TABLE (models text[], updated_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(l.models, '{}'), l.updated_at
  FROM (SELECT 1) one LEFT JOIN agent_model_allowlists l ON l.org_id = org
  WHERE 'org.agentmodels.read' = ANY(hagane_request_org_perms(org))
$$;

-- Sets it, for the org's owners; empty is none. '' or forbidden.
CREATE FUNCTION hagane_set_agent_models(org uuid, list text[], at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT 'org.agentmodels.write' = ANY(hagane_request_org_perms(org)) THEN
    RETURN 'forbidden';
  END IF;
  IF cardinality(list) = 0 THEN
    DELETE FROM agent_model_allowlists WHERE org_id = org;
  ELSE
    INSERT INTO agent_model_allowlists (org_id, models, updated_at) VALUES (org, list, at)
    ON CONFLICT (org_id) DO UPDATE SET models = EXCLUDED.models, updated_at = at;
  END IF;
  RETURN '';
END $$;

-- Agents' own lists, for those who see the agents: empty is none.
CREATE FUNCTION hagane_agent_model_narrowings(agents uuid[]) RETURNS TABLE (agent_id uuid, models text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT n.agent_id, n.models FROM agent_model_narrowing n JOIN principals a ON a.id = n.agent_id
  WHERE n.agent_id = ANY(agents) AND a.kind = 'agent'
    AND EXISTS (SELECT 1 FROM org_members m WHERE m.principal_id = a.id AND 'org.agents.read' = ANY(hagane_request_org_perms(m.org_id)))
$$;

-- Sets an agent's, for whoever manages it; empty is none. Each entry,
-- read as a model's name, must be matched by one of each of its orgs'
-- lists, so it allows nothing they don't. '' or forbidden, or wider:<the
-- entry that isn't within>.
CREATE FUNCTION hagane_set_agent_model_narrowing(agent uuid, list text[], at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE e text; o text[];
BEGIN
  IF NOT hagane_can_manage(agent) THEN
    RETURN 'forbidden';
  END IF;
  IF cardinality(list) = 0 THEN
    DELETE FROM agent_model_narrowing WHERE agent_id = agent;
    RETURN '';
  END IF;
  FOR o IN SELECT l.models FROM org_members m JOIN agent_model_allowlists l ON l.org_id = m.org_id WHERE m.principal_id = agent LOOP
    FOREACH e IN ARRAY list LOOP
      IF NOT hagane_agent_models_match(o, e) THEN
        RETURN 'wider:' || e;
      END IF;
    END LOOP;
  END LOOP;
  INSERT INTO agent_model_narrowing (agent_id, models, updated_at) VALUES (agent, list, at)
  ON CONFLICT (agent_id) DO UPDATE SET models = EXCLUDED.models, updated_at = at;
  RETURN '';
END $$;

-- An agent task's run's task, and its allowlist: for the run's jobs'
-- environment and OIDC tokens. None for a run that isn't a task's. A
-- worker's.
CREATE FUNCTION hagane_agent_task_run_models(run bigint)
RETURNS TABLE (task_id uuid, number bigint, agent text, restricted boolean, models text[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT t.id, t.number, a.login, e.restricted, e.models
    FROM agent_tasks t JOIN principals a ON a.id = t.agent_id JOIN repos r ON r.id = t.repo_id,
      LATERAL hagane_agent_models_effective(r.org_id, t.agent_id) e
    WHERE t.run_id = run;
END $$;
-- +goose StatementEnd

DROP FUNCTION hagane_report_agent_task_usage(uuid, bigint, text, bigint, bigint, bigint, bigint, timestamptz);
-- +goose StatementBegin
-- 00162's, with the allowlist: a report whose model (normal_, as
-- internal/agentmodels normalises model_; '' when it couldn't) isn't in
-- the task's allowlist is counted, then ends the task (failed, model) and
-- stops its run. 'model' then, as 'over' for a budget.
CREATE FUNCTION hagane_report_agent_task_usage(repo uuid, num bigint, model_ text, normal_ text, input_ bigint, output_ bigint,
                                               cached_ bigint, cost_ bigint, at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t agent_tasks; org uuid; m date := hagane_agent_month(at); b agent_budgets; l agent_task_limits; over text := '';
  me principals; allow record;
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
  SELECT * INTO me FROM principals WHERE id = hagane_current_principal();
  SELECT * INTO allow FROM hagane_agent_models_effective(org, t.agent_id);
  IF allow.restricted AND (normal_ = '' OR NOT hagane_agent_models_match(allow.models, normal_)) THEN
    PERFORM hagane_end_agent_task(t.id, 'failed', 'model', at);
    IF t.run_id IS NOT NULL THEN
      PERFORM hagane_agent_task_stop_run(t.run_id, at);
    END IF;
    INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, credential_id, resource, detail)
    VALUES (t.enterprise_id, org, at, 'agenttask.model', 'ReportRepoAgentTaskUsage', me.id, coalesce(me.login, ''), coalesce(me.kind, ''),
            hagane_current_credential(), 'agent_task:' || t.id,
            jsonb_build_object('number', t.number, 'repo_id', repo, 'outcome', 'ended', 'model', model_, 'normalised', normal_,
                               'allowed', to_jsonb(allow.models)));
    RETURN 'model';
  END IF;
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
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, credential_id, resource, detail)
  VALUES (t.enterprise_id, org, at, 'agenttask.budget', 'ReportRepoAgentTaskUsage', me.id, coalesce(me.login, ''), coalesce(me.kind, ''),
          hagane_current_credential(), 'agent_task:' || t.id,
          jsonb_build_object('number', t.number, 'repo_id', repo, 'outcome', 'ended', 'budget', over, 'cost', t.cost, 'max_cost', t.max_cost));
  RETURN 'over';
END $$;

-- 00333's, with the org's model allowlist: it is a policy for agents,
-- which an import makes again, so it's set again in the new org.
CREATE OR REPLACE FUNCTION hagane_export_left_out(oid uuid) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN hagane_org_import_left('slack_workspaces', (SELECT count(*) FROM slack_workspaces w WHERE w.org_id = oid),
      'a Slack workspace is installed for one org, with its bot''s token, which never leaves Hagane: connect Slack again in the new org')
    || hagane_org_import_left('jira_connections', (SELECT count(*) FROM jira_connections c WHERE c.org_id = oid),
      'a Jira connection holds its OAuth secret, which never leaves Hagane: connect Jira again in the new org')
    || hagane_org_import_left('package_upstreams', (SELECT count(*) FROM package_upstreams u WHERE u.org_id = oid),
      'a dependency proxy upstream''s password is sealed to this Hagane, and its cache is a copy of another registry''s: set the upstreams again in the new org')
    || hagane_org_import_left('agent_model_allowlists', (SELECT count(*) FROM agent_model_allowlists a WHERE a.org_id = oid),
      'the models its agent tasks may use is a policy for this Hagane''s agents and model gateway, as agent budgets are: set it again in the new org');
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_agent_models_effective(uuid, uuid), hagane_agent_models(uuid),
  hagane_set_agent_models(uuid, text[], timestamptz), hagane_agent_model_narrowings(uuid[]),
  hagane_set_agent_model_narrowing(uuid, text[], timestamptz), hagane_agent_task_run_models(bigint),
  hagane_report_agent_task_usage(uuid, bigint, text, text, bigint, bigint, bigint, bigint, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_agent_models(uuid), hagane_set_agent_models(uuid, text[], timestamptz),
  hagane_agent_model_narrowings(uuid[]), hagane_set_agent_model_narrowing(uuid, text[], timestamptz),
  hagane_agent_task_run_models(bigint),
  hagane_report_agent_task_usage(uuid, bigint, text, text, bigint, bigint, bigint, bigint, timestamptz) TO hagane_app;

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_left_out(oid uuid) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN hagane_org_import_left('slack_workspaces', (SELECT count(*) FROM slack_workspaces w WHERE w.org_id = oid),
      'a Slack workspace is installed for one org, with its bot''s token, which never leaves Hagane: connect Slack again in the new org')
    || hagane_org_import_left('jira_connections', (SELECT count(*) FROM jira_connections c WHERE c.org_id = oid),
      'a Jira connection holds its OAuth secret, which never leaves Hagane: connect Jira again in the new org')
    || hagane_org_import_left('package_upstreams', (SELECT count(*) FROM package_upstreams u WHERE u.org_id = oid),
      'a dependency proxy upstream''s password is sealed to this Hagane, and its cache is a copy of another registry''s: set the upstreams again in the new org');
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_report_agent_task_usage(uuid, bigint, text, text, bigint, bigint, bigint, bigint, timestamptz);
-- +goose StatementBegin
CREATE FUNCTION hagane_report_agent_task_usage(repo uuid, num bigint, model_ text, input_ bigint, output_ bigint,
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
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_report_agent_task_usage(uuid, bigint, text, bigint, bigint, bigint, bigint, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_report_agent_task_usage(uuid, bigint, text, bigint, bigint, bigint, bigint, timestamptz) TO hagane_app;
DROP FUNCTION hagane_agent_task_run_models(bigint);
DROP FUNCTION hagane_set_agent_model_narrowing(uuid, text[], timestamptz);
DROP FUNCTION hagane_agent_model_narrowings(uuid[]);
DROP FUNCTION hagane_set_agent_models(uuid, text[], timestamptz);
DROP FUNCTION hagane_agent_models(uuid);
DROP FUNCTION hagane_agent_models_effective(uuid, uuid);
DROP FUNCTION hagane_agent_models_match(text[], text);
DROP FUNCTION hagane_agent_model_match(text, text);
DROP TABLE agent_model_narrowing;
DROP TABLE agent_model_allowlists;
