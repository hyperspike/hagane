-- +goose Up
-- Agent tasks' require_actions (docs/design/agent-tasks.md): a repo where
-- no outside agent is expected fails a task at once when none of its
-- workflows takes it, instead of leaving it queued for a claim, and
-- refuses outside claims. It is one of the repo's agent-task settings,
-- which may now be had without a label.
ALTER TABLE agent_task_settings DROP CONSTRAINT agent_task_settings_label_check,
  ALTER COLUMN label SET DEFAULT '',
  ALTER COLUMN default_agent DROP NOT NULL,
  ADD COLUMN require_actions boolean NOT NULL DEFAULT false,
  ADD CONSTRAINT agent_task_settings_label CHECK (length(label) <= 50 AND (label = '') = (default_agent IS NULL));

DROP FUNCTION hagane_agent_task_settings(uuid);
DROP FUNCTION hagane_set_agent_task_settings(uuid, text, text);

-- +goose StatementBegin
CREATE FUNCTION hagane_agent_task_settings(repo uuid) RETURNS TABLE (label text, default_agent text, require_actions boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.label, coalesce(a.login, ''), s.require_actions FROM agent_task_settings s LEFT JOIN principals a ON a.id = s.default_agent
  WHERE s.repo_id = repo AND 'repo.agenttasks.read' = ANY(hagane_request_repo_perms(repo))
$$;

-- Sets the repo's label that starts tasks (empty for none) and its agent,
-- and require_actions (NULL keeps it). For its maintainers. '' or a
-- problem: forbidden, or hagane_agent_task_agent's.
CREATE FUNCTION hagane_set_agent_task_settings(repo uuid, label_ text, agent_login text, require_ boolean) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r repos; ag principals; why text; req boolean;
BEGIN
  SELECT * INTO r FROM repos WHERE id = repo AND deleted_at IS NULL;
  IF r.id IS NULL OR NOT 'repo.settings.write' = ANY(hagane_request_repo_perms(repo)) THEN
    RETURN 'forbidden';
  END IF;
  req := coalesce(require_, (SELECT s.require_actions FROM agent_task_settings s WHERE s.repo_id = repo), false);
  IF btrim(label_) = '' THEN
    IF NOT req THEN
      DELETE FROM agent_task_settings WHERE repo_id = repo;
      RETURN '';
    END IF;
  ELSE
    SELECT * INTO ag FROM principals p WHERE lower(p.login) = lower(agent_login);
    why := hagane_agent_task_agent(ag, r);
    IF why <> '' THEN
      RETURN why;
    END IF;
  END IF;
  INSERT INTO agent_task_settings (repo_id, label, default_agent, require_actions) VALUES (repo, btrim(label_), ag.id, req)
  ON CONFLICT (repo_id) DO UPDATE SET label = EXCLUDED.label, default_agent = EXCLUDED.default_agent,
    require_actions = EXCLUDED.require_actions;
  RETURN '';
END $$;

-- Fails queued task t, when its repo requires Actions and no workflow
-- took it: for the Actions trigger worker. Whether it did.
CREATE FUNCTION hagane_agent_task_no_workflow(t uuid, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x agent_tasks; r repos;
BEGIN
  PERFORM hagane_worker_only();
  SELECT k.* INTO x FROM agent_tasks k JOIN agent_task_settings s ON s.repo_id = k.repo_id AND s.require_actions
  WHERE k.id = t AND k.state = 'queued' FOR UPDATE OF k;
  IF x.id IS NULL THEN
    RETURN false;
  END IF;
  SELECT * INTO r FROM repos WHERE id = x.repo_id;
  PERFORM hagane_end_agent_task(x.id, 'failed', 'no_workflow', at);
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, resource, detail)
  VALUES (x.enterprise_id, r.org_id, at, 'agenttask.failed', 'AgentTaskDispatch', NULL, '', '', 'agent_task:' || x.id,
          jsonb_build_object('number', x.number, 'reason', 'no_workflow', 'repo_id', x.repo_id));
  RETURN true;
END $$;

-- As 00152's, and refusing a claim where the repo requires Actions.
CREATE OR REPLACE FUNCTION hagane_claim_agent_task(repo uuid, num bigint, secret bytea, expires timestamptz, at timestamptz,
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
  IF EXISTS (SELECT 1 FROM agent_task_settings s WHERE s.repo_id = repo AND s.require_actions) THEN
    problem := 'actions_only';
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
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_agent_task_settings(uuid), hagane_set_agent_task_settings(uuid, text, text, boolean),
  hagane_agent_task_no_workflow(uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_agent_task_settings(uuid), hagane_set_agent_task_settings(uuid, text, text, boolean),
  hagane_agent_task_no_workflow(uuid, timestamptz) TO hagane_app;

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_claim_agent_task(repo uuid, num bigint, secret bytea, expires timestamptz, at timestamptz,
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
-- +goose StatementEnd
DROP FUNCTION hagane_agent_task_no_workflow(uuid, timestamptz);
DROP FUNCTION hagane_set_agent_task_settings(uuid, text, text, boolean);
DROP FUNCTION hagane_agent_task_settings(uuid);
DELETE FROM agent_task_settings WHERE label = '';
ALTER TABLE agent_task_settings DROP CONSTRAINT agent_task_settings_label, DROP COLUMN require_actions,
  ALTER COLUMN default_agent SET NOT NULL, ALTER COLUMN label DROP DEFAULT,
  ADD CONSTRAINT agent_task_settings_label_check CHECK (label <> '' AND length(label) <= 50);
-- +goose StatementBegin
CREATE FUNCTION hagane_agent_task_settings(repo uuid) RETURNS TABLE (label text, default_agent text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.label, a.login FROM agent_task_settings s JOIN principals a ON a.id = s.default_agent
  WHERE s.repo_id = repo AND 'repo.agenttasks.read' = ANY(hagane_request_repo_perms(repo))
$$;

-- Sets them, for its maintainers: label '' clears them. '' or a problem:
-- forbidden, agent, agent_cannot_write.
CREATE FUNCTION hagane_set_agent_task_settings(repo uuid, label_ text, agent_login text) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r repos; ag principals; why text;
BEGIN
  SELECT * INTO r FROM repos WHERE id = repo AND deleted_at IS NULL;
  IF r.id IS NULL OR NOT 'repo.settings.write' = ANY(hagane_request_repo_perms(repo)) THEN
    RETURN 'forbidden';
  END IF;
  IF btrim(label_) = '' THEN
    DELETE FROM agent_task_settings WHERE repo_id = repo;
    RETURN '';
  END IF;
  SELECT * INTO ag FROM principals p WHERE lower(p.login) = lower(agent_login);
  why := hagane_agent_task_agent(ag, r);
  IF why <> '' THEN
    RETURN why;
  END IF;
  INSERT INTO agent_task_settings (repo_id, label, default_agent) VALUES (repo, btrim(label_), ag.id)
  ON CONFLICT (repo_id) DO UPDATE SET label = EXCLUDED.label, default_agent = EXCLUDED.default_agent;
  RETURN '';
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_agent_task_settings(uuid), hagane_set_agent_task_settings(uuid, text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_agent_task_settings(uuid), hagane_set_agent_task_settings(uuid, text, text) TO hagane_app;
