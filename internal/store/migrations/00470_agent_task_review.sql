-- +goose Up
-- The built-in reviewer agent (docs/design/reviewer-agent.md): a repo's
-- maintainers name a review agent, and each pull request opened ready for
-- review, or marked ready, gets a task for it (source review). The task
-- runs on Actions like any other: the reviewer workflow reads the pull
-- request through the API with the task's token and posts a comment
-- review.
--
-- Only a person starts a task (00161). Here that person is the maintainer
-- who named the agent (review_by), checked again at each pull request: the
-- author of a pull request may be a reader, a fork's or an agent, and
-- none of those may ask an agent for work. The agent needs only to be
-- able to review (repo.pulls.create, which repo readers have), not to
-- push: a reviewer never writes code.
ALTER TABLE agent_task_settings
  ADD COLUMN review_agent uuid REFERENCES principals ON DELETE SET NULL,
  ADD COLUMN review_by uuid REFERENCES principals ON DELETE SET NULL;
COMMENT ON COLUMN agent_task_settings.review_agent IS 'The agent that reviews each pull request when it is ready';
COMMENT ON COLUMN agent_task_settings.review_by IS 'The maintainer who chose it: the requester of its tasks';

ALTER TABLE agent_tasks DROP CONSTRAINT agent_tasks_source_check,
  ADD CONSTRAINT agent_tasks_source_check CHECK (source IN ('api', 'assignment', 'mention', 'label', 'review'));

DROP FUNCTION hagane_agent_task_settings(uuid);
DROP FUNCTION hagane_set_agent_task_settings(uuid, text, text, boolean);

-- +goose StatementBegin
-- Whether agent ag may review pull requests in repo r: one of the repo's
-- org that may post reviews there. '', agent or agent_cannot_review.
CREATE FUNCTION hagane_agent_task_reviewer(ag principals, r repos) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE
    WHEN ag.id IS NULL OR ag.kind <> 'agent' OR ag.deleted_at IS NOT NULL
      OR NOT EXISTS (SELECT 1 FROM org_members m WHERE m.org_id = r.org_id AND m.principal_id = ag.id) THEN 'agent'
    WHEN NOT 'repo.pulls.create' = ANY(coalesce(hagane_principal_repo_perms(ag.id, r.id), '{}')) THEN 'agent_cannot_review'
    ELSE '' END
$$;

-- 00170's, with the review agent.
CREATE FUNCTION hagane_agent_task_settings(repo uuid)
RETURNS TABLE (label text, default_agent text, require_actions boolean, review_agent text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.label, coalesce(a.login, ''), s.require_actions, coalesce(v.login, '')
  FROM agent_task_settings s LEFT JOIN principals a ON a.id = s.default_agent LEFT JOIN principals v ON v.id = s.review_agent
  WHERE s.repo_id = repo AND 'repo.agenttasks.read' = ANY(hagane_request_repo_perms(repo))
$$;

-- 00170's, and review_login: the review agent, '' for none, NULL to keep
-- it. Whoever names it, last, is its tasks' requester. '' or a
-- problem: forbidden, hagane_agent_task_agent's, or review_agent and
-- review_cannot_review for the review agent.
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

-- Makes the review task event seq_ of enterprise eid asks for, and moves
-- the cursor past it, in one: pull request pull_no of repo was opened
-- ready for review, or marked ready, by actor. The repo's review agent
-- gets a task about it, asked by whoever named the agent, if they still
-- may ask for tasks there (and see it, if it's confidential). Not for a draft, a closed pull request, one the
-- review agent wrote, or one with a review task still open. How many it
-- made (0 or 1), or -1 when the cursor was past it.
CREATE FUNCTION hagane_agent_task_review(eid uuid, seq_ bigint, repo uuid, actor uuid, pull_no bigint, at timestamptz) RETURNS int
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

REVOKE ALL ON FUNCTION hagane_agent_task_reviewer(principals, repos), hagane_agent_task_settings(uuid),
  hagane_set_agent_task_settings(uuid, text, text, boolean, text),
  hagane_agent_task_review(uuid, bigint, uuid, uuid, bigint, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_agent_task_settings(uuid), hagane_set_agent_task_settings(uuid, text, text, boolean, text),
  hagane_agent_task_review(uuid, bigint, uuid, uuid, bigint, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_agent_task_review(uuid, bigint, uuid, uuid, bigint, timestamptz);
DROP FUNCTION hagane_set_agent_task_settings(uuid, text, text, boolean, text);
DROP FUNCTION hagane_agent_task_settings(uuid);
DROP FUNCTION hagane_agent_task_reviewer(principals, repos);
DELETE FROM agent_tasks WHERE source = 'review';
ALTER TABLE agent_tasks DROP CONSTRAINT agent_tasks_source_check,
  ADD CONSTRAINT agent_tasks_source_check CHECK (source IN ('api', 'assignment', 'mention', 'label'));
DELETE FROM agent_task_settings WHERE label = '' AND NOT require_actions;
ALTER TABLE agent_task_settings DROP COLUMN review_by, DROP COLUMN review_agent;
-- +goose StatementBegin
CREATE FUNCTION hagane_agent_task_settings(repo uuid) RETURNS TABLE (label text, default_agent text, require_actions boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.label, coalesce(a.login, ''), s.require_actions FROM agent_task_settings s LEFT JOIN principals a ON a.id = s.default_agent
  WHERE s.repo_id = repo AND 'repo.agenttasks.read' = ANY(hagane_request_repo_perms(repo))
$$;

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
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_agent_task_settings(uuid), hagane_set_agent_task_settings(uuid, text, text, boolean) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_agent_task_settings(uuid), hagane_set_agent_task_settings(uuid, text, text, boolean) TO hagane_app;
