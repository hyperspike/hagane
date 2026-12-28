-- +goose Up
-- The reviewer agent's re-review (docs/design/reviewer-agent.md): with
-- review_on_push, a pull request's new commits (pull.synchronize) start a
-- new review task, as opening it ready did (00470). Off by default. Only
-- with a review agent: turning the agent off turns this off too.
--
-- At most one open review task per pull request, whatever the agent: an
-- open one (queued, held or running) is left alone. A queued or held one
-- hasn't read the pull request yet, so it reviews the newest head anyway;
-- commits pushed while one runs are reviewed at the next push.
--
-- And the requester (whoever named the agent) must be able to read pull
-- requests there: the task's prompt has the pull request's title, and its
-- requester reads the task. 00470 checked only repo.agenttasks.write.
ALTER TABLE agent_task_settings ADD COLUMN review_on_push boolean NOT NULL DEFAULT false,
  ADD CONSTRAINT agent_task_settings_review_on_push CHECK (NOT review_on_push OR review_agent IS NOT NULL);
COMMENT ON COLUMN agent_task_settings.review_on_push IS 'Whether a pull request''s new commits start a new review';

-- A review agent deleted (review_agent ON DELETE SET NULL) takes this along.
-- +goose StatementBegin
CREATE FUNCTION hagane_agent_task_review_on_push_off() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.review_agent IS NULL THEN
    NEW.review_on_push := false;
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER agent_task_settings_review_on_push BEFORE INSERT OR UPDATE ON agent_task_settings
  FOR EACH ROW EXECUTE FUNCTION hagane_agent_task_review_on_push_off();

DROP FUNCTION hagane_agent_task_settings(uuid);
DROP FUNCTION hagane_set_agent_task_settings(uuid, text, text, boolean, text);

-- +goose StatementBegin
-- 00470's, with review_on_push.
CREATE FUNCTION hagane_agent_task_settings(repo uuid)
RETURNS TABLE (label text, default_agent text, require_actions boolean, review_agent text, review_on_push boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.label, coalesce(a.login, ''), s.require_actions, coalesce(v.login, ''), s.review_on_push
  FROM agent_task_settings s LEFT JOIN principals a ON a.id = s.default_agent LEFT JOIN principals v ON v.id = s.review_agent
  WHERE s.repo_id = repo AND 'repo.agenttasks.read' = ANY(hagane_request_repo_perms(repo))
$$;

-- 00470's, and on_push_: whether new commits start a review, NULL to keep
-- it. It needs a review agent (review_on_push otherwise); turning the
-- agent off turns it off.
CREATE FUNCTION hagane_set_agent_task_settings(repo uuid, label_ text, agent_login text, require_ boolean, review_login text,
  on_push_ boolean) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r repos; ag principals; rv principals; why text; req boolean; old agent_task_settings; rv_id uuid; rv_by uuid;
  on_push boolean;
BEGIN
  SELECT * INTO r FROM repos WHERE id = repo AND deleted_at IS NULL;
  IF r.id IS NULL OR NOT 'repo.settings.write' = ANY(hagane_request_repo_perms(repo)) THEN
    RETURN 'forbidden';
  END IF;
  SELECT * INTO old FROM agent_task_settings s WHERE s.repo_id = repo;
  req := coalesce(require_, old.require_actions, false);
  rv_id := old.review_agent;
  rv_by := old.review_by;
  IF review_login IS NOT NULL THEN
    IF btrim(review_login) = '' THEN
      rv_id := NULL;
      rv_by := NULL;
    ELSE
      SELECT * INTO rv FROM principals p WHERE lower(p.login) = lower(btrim(review_login));
      why := hagane_agent_task_reviewer(rv, r);
      IF why = 'agent' THEN
        RETURN 'review_agent';
      ELSIF why <> '' THEN
        RETURN 'review_cannot_review';
      END IF;
      rv_id := rv.id;
      rv_by := hagane_current_principal();
    END IF;
  END IF;
  on_push := coalesce(on_push_, old.review_on_push, false);
  IF rv_id IS NULL THEN
    IF on_push_ THEN
      RETURN 'review_on_push';
    END IF;
    on_push := false;
  END IF;
  IF btrim(label_) <> '' THEN
    SELECT * INTO ag FROM principals p WHERE lower(p.login) = lower(agent_login);
    why := hagane_agent_task_agent(ag, r);
    IF why <> '' THEN
      RETURN why;
    END IF;
  ELSIF NOT req AND rv_id IS NULL THEN
    DELETE FROM agent_task_settings WHERE repo_id = repo;
    RETURN '';
  END IF;
  INSERT INTO agent_task_settings (repo_id, label, default_agent, require_actions, review_agent, review_by, review_on_push)
  VALUES (repo, btrim(label_), ag.id, req, rv_id, rv_by, on_push)
  ON CONFLICT (repo_id) DO UPDATE SET label = EXCLUDED.label, default_agent = EXCLUDED.default_agent,
    require_actions = EXCLUDED.require_actions, review_agent = EXCLUDED.review_agent, review_by = EXCLUDED.review_by,
    review_on_push = EXCLUDED.review_on_push;
  RETURN '';
END $$;

-- 00470's, with one open review task per pull request whatever its agent,
-- and a requester who may read pull requests there.
CREATE OR REPLACE FUNCTION hagane_agent_task_review(eid uuid, seq_ bigint, repo uuid, actor uuid, pull_no bigint, at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r repos; s agent_task_settings; me principals; ag principals; i issues; p pulls; who principals; n bigint; tid uuid;
  text_ text; perms text[];
BEGIN
  PERFORM hagane_worker_only();
  IF NOT hagane_agent_task_advance(eid, seq_) THEN
    RETURN -1;
  END IF;
  SELECT * INTO r FROM repos WHERE id = repo AND enterprise_id = eid AND deleted_at IS NULL;
  SELECT * INTO s FROM agent_task_settings x WHERE x.repo_id = repo;
  IF r.id IS NULL OR s.review_agent IS NULL OR s.review_by IS NULL THEN
    RETURN 0;
  END IF;
  SELECT * INTO me FROM principals WHERE id = s.review_by AND kind = 'user' AND deleted_at IS NULL;
  SELECT * INTO ag FROM principals WHERE id = s.review_agent;
  SELECT * INTO i FROM issues x WHERE x.repo_id = repo AND x.number = pull_no AND x.kind = 'pull' AND x.deleted_at IS NULL;
  SELECT * INTO p FROM pulls x WHERE x.issue_id = i.id;
  perms := coalesce(hagane_effective_repo_perms(me.id, NULL, repo), '{}');
  IF me.id IS NULL OR i.id IS NULL OR p.issue_id IS NULL OR i.state <> 'open' OR p.draft
    OR i.author_id = ag.id OR i.on_behalf_of = ag.id
    OR NOT 'repo.agenttasks.write' = ANY(perms) OR NOT 'repo.pulls.read' = ANY(perms)
    OR (i.confidential AND NOT hagane_sees_confidential(me.id, NULL, repo, i.id, i.author_id, i.on_behalf_of))
    OR hagane_agent_task_reviewer(ag, r) <> '' THEN
    RETURN 0;
  END IF;
  IF EXISTS (SELECT 1 FROM agent_tasks t WHERE t.issue_id = i.id AND t.source = 'review'
               AND t.state IN ('queued', 'held', 'running')) THEN
    RETURN 0;
  END IF;
  SELECT * INTO who FROM principals WHERE id = actor;
  text_ := 'Review pull request #' || i.number || E'.\n\n' || i.title;
  PERFORM 1 FROM repos WHERE id = repo FOR UPDATE;
  SELECT coalesce(max(t.number), 0) + 1 INTO n FROM agent_tasks t WHERE t.repo_id = repo;
  INSERT INTO agent_tasks (enterprise_id, repo_id, number, agent_id, requested_by, source, issue_id, prompt, base, branch,
                           max_cost, created_at)
  VALUES (eid, repo, n, ag.id, me.id, 'review', i.id, left(text_, 65536), p.base_ref, 'agent/' || lower(ag.login) || '/' || n,
          hagane_agent_task_default_cost(), at)
  RETURNING id INTO tid;
  INSERT INTO events (enterprise_id, type, org_id, repo_id, perm, actor_id, actor_login, actor_kind, on_behalf_of, on_behalf_login, payload, at)
  VALUES (eid, 'agent_task.queued', r.org_id, repo, 'repo.agenttasks.read', me.id, me.login, me.kind, NULL, '',
          jsonb_build_object('task', tid, 'number', n, 'agent', ag.login), at);
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, resource, detail)
  VALUES (eid, r.org_id, at, 'agenttask.created', 'AgentTaskTrigger', me.id, me.login, me.kind, 'agent_task:' || tid,
          jsonb_build_object('number', n, 'agent', ag.login, 'source', 'review', 'issue', i.number, 'repo_id', repo,
                             'pull_actor', coalesce(who.login, ''), 'max_cost', hagane_agent_task_default_cost()));
  RETURN 1;
END $$;

-- The same for new commits on pull request pull_no (pull.synchronize):
-- only where the repo has review_on_push. The cursor moves either way. 0
-- or 1 made, or -1 when the cursor was past it.
CREATE FUNCTION hagane_agent_task_rereview(eid uuid, seq_ bigint, repo uuid, actor uuid, pull_no bigint, at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  IF NOT coalesce((SELECT s.review_on_push FROM agent_task_settings s JOIN repos r ON r.id = s.repo_id
                   WHERE s.repo_id = repo AND r.enterprise_id = eid), false) THEN
    IF NOT hagane_agent_task_advance(eid, seq_) THEN
      RETURN -1;
    END IF;
    RETURN 0;
  END IF;
  RETURN hagane_agent_task_review(eid, seq_, repo, actor, pull_no, at);
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_agent_task_review_on_push_off(), hagane_agent_task_settings(uuid),
  hagane_set_agent_task_settings(uuid, text, text, boolean, text, boolean),
  hagane_agent_task_rereview(uuid, bigint, uuid, uuid, bigint, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_agent_task_settings(uuid), hagane_set_agent_task_settings(uuid, text, text, boolean, text, boolean),
  hagane_agent_task_rereview(uuid, bigint, uuid, uuid, bigint, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_agent_task_rereview(uuid, bigint, uuid, uuid, bigint, timestamptz);
DROP FUNCTION hagane_set_agent_task_settings(uuid, text, text, boolean, text, boolean);
DROP FUNCTION hagane_agent_task_settings(uuid);
DROP TRIGGER agent_task_settings_review_on_push ON agent_task_settings;
DROP FUNCTION hagane_agent_task_review_on_push_off();
ALTER TABLE agent_task_settings DROP CONSTRAINT agent_task_settings_review_on_push, DROP COLUMN review_on_push;
-- +goose StatementBegin
CREATE FUNCTION hagane_agent_task_settings(repo uuid)
RETURNS TABLE (label text, default_agent text, require_actions boolean, review_agent text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.label, coalesce(a.login, ''), s.require_actions, coalesce(v.login, '')
  FROM agent_task_settings s LEFT JOIN principals a ON a.id = s.default_agent LEFT JOIN principals v ON v.id = s.review_agent
  WHERE s.repo_id = repo AND 'repo.agenttasks.read' = ANY(hagane_request_repo_perms(repo))
$$;

CREATE FUNCTION hagane_set_agent_task_settings(repo uuid, label_ text, agent_login text, require_ boolean, review_login text)
RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r repos; ag principals; rv principals; why text; req boolean; old agent_task_settings; rv_id uuid; rv_by uuid;
BEGIN
  SELECT * INTO r FROM repos WHERE id = repo AND deleted_at IS NULL;
  IF r.id IS NULL OR NOT 'repo.settings.write' = ANY(hagane_request_repo_perms(repo)) THEN
    RETURN 'forbidden';
  END IF;
  SELECT * INTO old FROM agent_task_settings s WHERE s.repo_id = repo;
  req := coalesce(require_, old.require_actions, false);
  rv_id := old.review_agent;
  rv_by := old.review_by;
  IF review_login IS NOT NULL THEN
    IF btrim(review_login) = '' THEN
      rv_id := NULL;
      rv_by := NULL;
    ELSE
      SELECT * INTO rv FROM principals p WHERE lower(p.login) = lower(btrim(review_login));
      why := hagane_agent_task_reviewer(rv, r);
      IF why = 'agent' THEN
        RETURN 'review_agent';
      ELSIF why <> '' THEN
        RETURN 'review_cannot_review';
      END IF;
      rv_id := rv.id;
      rv_by := hagane_current_principal();
    END IF;
  END IF;
  IF btrim(label_) <> '' THEN
    SELECT * INTO ag FROM principals p WHERE lower(p.login) = lower(agent_login);
    why := hagane_agent_task_agent(ag, r);
    IF why <> '' THEN
      RETURN why;
    END IF;
  ELSIF NOT req AND rv_id IS NULL THEN
    DELETE FROM agent_task_settings WHERE repo_id = repo;
    RETURN '';
  END IF;
  INSERT INTO agent_task_settings (repo_id, label, default_agent, require_actions, review_agent, review_by)
  VALUES (repo, btrim(label_), ag.id, req, rv_id, rv_by)
  ON CONFLICT (repo_id) DO UPDATE SET label = EXCLUDED.label, default_agent = EXCLUDED.default_agent,
    require_actions = EXCLUDED.require_actions, review_agent = EXCLUDED.review_agent, review_by = EXCLUDED.review_by;
  RETURN '';
END $$;

-- 00470's.
CREATE OR REPLACE FUNCTION hagane_agent_task_review(eid uuid, seq_ bigint, repo uuid, actor uuid, pull_no bigint, at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r repos; s agent_task_settings; me principals; ag principals; i issues; p pulls; who principals; n bigint; tid uuid;
  text_ text;
BEGIN
  PERFORM hagane_worker_only();
  IF NOT hagane_agent_task_advance(eid, seq_) THEN
    RETURN -1;
  END IF;
  SELECT * INTO r FROM repos WHERE id = repo AND enterprise_id = eid AND deleted_at IS NULL;
  SELECT * INTO s FROM agent_task_settings x WHERE x.repo_id = repo;
  IF r.id IS NULL OR s.review_agent IS NULL OR s.review_by IS NULL THEN
    RETURN 0;
  END IF;
  SELECT * INTO me FROM principals WHERE id = s.review_by AND kind = 'user' AND deleted_at IS NULL;
  SELECT * INTO ag FROM principals WHERE id = s.review_agent;
  SELECT * INTO i FROM issues x WHERE x.repo_id = repo AND x.number = pull_no AND x.kind = 'pull' AND x.deleted_at IS NULL;
  SELECT * INTO p FROM pulls x WHERE x.issue_id = i.id;
  IF me.id IS NULL OR i.id IS NULL OR p.issue_id IS NULL OR i.state <> 'open' OR p.draft
    OR i.author_id = ag.id OR i.on_behalf_of = ag.id
    OR NOT coalesce('repo.agenttasks.write' = ANY(hagane_effective_repo_perms(me.id, NULL, repo)), false)
    OR (i.confidential AND NOT hagane_sees_confidential(me.id, NULL, repo, i.id, i.author_id, i.on_behalf_of))
    OR hagane_agent_task_reviewer(ag, r) <> '' THEN
    RETURN 0;
  END IF;
  IF EXISTS (SELECT 1 FROM agent_tasks t WHERE t.issue_id = i.id AND t.agent_id = ag.id AND t.source = 'review'
               AND t.state IN ('queued', 'held', 'running')) THEN
    RETURN 0;
  END IF;
  SELECT * INTO who FROM principals WHERE id = actor;
  text_ := 'Review pull request #' || i.number || E'.\n\n' || i.title;
  PERFORM 1 FROM repos WHERE id = repo FOR UPDATE;
  SELECT coalesce(max(t.number), 0) + 1 INTO n FROM agent_tasks t WHERE t.repo_id = repo;
  INSERT INTO agent_tasks (enterprise_id, repo_id, number, agent_id, requested_by, source, issue_id, prompt, base, branch,
                           max_cost, created_at)
  VALUES (eid, repo, n, ag.id, me.id, 'review', i.id, left(text_, 65536), p.base_ref, 'agent/' || lower(ag.login) || '/' || n,
          hagane_agent_task_default_cost(), at)
  RETURNING id INTO tid;
  INSERT INTO events (enterprise_id, type, org_id, repo_id, perm, actor_id, actor_login, actor_kind, on_behalf_of, on_behalf_login, payload, at)
  VALUES (eid, 'agent_task.queued', r.org_id, repo, 'repo.agenttasks.read', me.id, me.login, me.kind, NULL, '',
          jsonb_build_object('task', tid, 'number', n, 'agent', ag.login), at);
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, resource, detail)
  VALUES (eid, r.org_id, at, 'agenttask.created', 'AgentTaskTrigger', me.id, me.login, me.kind, 'agent_task:' || tid,
          jsonb_build_object('number', n, 'agent', ag.login, 'source', 'review', 'issue', i.number, 'repo_id', repo,
                             'pull_actor', coalesce(who.login, ''), 'max_cost', hagane_agent_task_default_cost()));
  RETURN 1;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_agent_task_settings(uuid), hagane_set_agent_task_settings(uuid, text, text, boolean, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_agent_task_settings(uuid), hagane_set_agent_task_settings(uuid, text, text, boolean, text) TO hagane_app;
