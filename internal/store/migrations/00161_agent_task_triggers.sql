-- Agent tasks T3 (docs/design/agent-tasks.md §Triggers): tasks start from
-- what people already do. Assigning an issue to an agent, mentioning an
-- agent in a comment or review, or adding a repo's chosen label makes a
-- task, and unassigning or unlabelling cancels it. A worker follows the
-- outbox, as the inbox's does (00103), so the API, the SPA and MCP are all
-- one path. Only people start tasks: an agent's own assignment, mention or
-- label starts nothing, so agents can't set each other off.
--
-- A mention of an agent on its own task's pull request is a follow-up: a
-- task with the first as its parent, on the same branch and pull request.
-- A task's pull request is linked when one is opened from its branch, and
-- its issue's timeline shows it start, finish and open its pull request.

-- +goose Up
ALTER TABLE agent_tasks ADD COLUMN source_id uuid;
COMMENT ON COLUMN agent_tasks.source_id IS 'The comment or review whose mention made it';
CREATE INDEX agent_tasks_branch ON agent_tasks (repo_id, branch);

-- A repo's label that starts a task, and the agent it starts. None until
-- its maintainers choose one.
CREATE TABLE agent_task_settings (
  repo_id       uuid PRIMARY KEY REFERENCES repos ON DELETE CASCADE,
  label         text NOT NULL CHECK (label <> '' AND length(label) <= 50),
  default_agent uuid NOT NULL REFERENCES principals ON DELETE CASCADE
);
ALTER TABLE agent_task_settings ENABLE ROW LEVEL SECURITY;

-- +goose StatementBegin
-- Whether agent ag may be given a task in repo: one of the repo's org,
-- that may push to it.
CREATE FUNCTION hagane_agent_task_agent(ag principals, r repos) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE
    WHEN ag.id IS NULL OR ag.kind <> 'agent' OR ag.deleted_at IS NOT NULL
      OR NOT EXISTS (SELECT 1 FROM org_members m WHERE m.org_id = r.org_id AND m.principal_id = ag.id) THEN 'agent'
    WHEN NOT 'repo.branches.write' = ANY(coalesce(hagane_principal_repo_perms(ag.id, r.id), '{}')) THEN 'agent_cannot_write'
    ELSE '' END
$$;

-- The repo's settings, for those who read its tasks.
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

-- The trigger worker's place in each enterprise's outbox. An enterprise
-- it hasn't seen starts at its newest event: nothing old starts a task.
CREATE TABLE agent_task_cursors (
  enterprise_id uuid PRIMARY KEY REFERENCES enterprises ON DELETE CASCADE,
  seq           bigint NOT NULL
);
ALTER TABLE agent_task_cursors ENABLE ROW LEVEL SECURITY;

CREATE FUNCTION hagane_agent_task_events(types text[], lim int)
RETURNS TABLE (enterprise_id uuid, seq bigint, type text, repo_id uuid, actor_id uuid, payload jsonb, at timestamptz)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO agent_task_cursors (enterprise_id, seq)
  SELECT e.id, coalesce((SELECT max(v.seq) FROM events v WHERE v.enterprise_id = e.id), 0) FROM enterprises e
  ON CONFLICT DO NOTHING;
  RETURN QUERY SELECT x.enterprise_id, x.seq, x.type, x.repo_id, x.actor_id,
    CASE WHEN x.type = ANY(types) AND x.repo_id IS NOT NULL THEN x.payload END, x.at
  FROM agent_task_cursors c CROSS JOIN LATERAL (
    SELECT v.* FROM events v WHERE v.enterprise_id = c.enterprise_id AND v.seq > c.seq ORDER BY v.seq LIMIT lim) x
  ORDER BY x.enterprise_id, x.seq;
END $$;

-- Moves the cursor to upto; false if it is there or past it already.
CREATE FUNCTION hagane_agent_task_advance(eid uuid, upto bigint) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE agent_task_cursors c SET seq = upto WHERE c.enterprise_id = eid AND c.seq < upto;
  RETURN FOUND;
END $$;

-- Makes the tasks event seq_ of enterprise eid asks for, and moves the
-- cursor past it, in one: an event starts its tasks once. actor is who
-- did it, on issue (or pull request) issue_no of repo:
--   - assignees: those it assigned (an issue's), each agent of them a task;
--   - labels: those it added (an issue's), the repo's label its agent's;
--   - mentions: those a comment or review names, the first agent of them
--     a task, with prompt_ (its text) and source_id_ (it).
-- The actor must be a person who may start tasks and see the issue; an
-- agent that can't be given one is passed over. An assignment or label
-- whose agent has a task open on the issue starts nothing. A mention on
-- an agent's own task's pull request follows that task up. How many tasks
-- it made, or -1 when the cursor was past it.
CREATE FUNCTION hagane_agent_task_trigger(eid uuid, seq_ bigint, repo uuid, actor uuid, issue_no bigint,
                                          assignees text[], labels text[], mentions text[], prompt_ text, source_id_ uuid,
                                          at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r repos; me principals; i issues; ag principals; par agent_tasks; want record; n bigint; made int := 0;
  tid uuid; text_ text;
BEGIN
  PERFORM hagane_worker_only();
  IF NOT hagane_agent_task_advance(eid, seq_) THEN
    RETURN -1;
  END IF;
  SELECT * INTO r FROM repos WHERE id = repo AND enterprise_id = eid AND deleted_at IS NULL;
  SELECT * INTO me FROM principals WHERE id = actor AND kind = 'user' AND deleted_at IS NULL;
  SELECT * INTO i FROM issues s WHERE s.repo_id = repo AND s.number = issue_no AND s.deleted_at IS NULL;
  IF r.id IS NULL OR me.id IS NULL OR i.id IS NULL
    OR NOT coalesce('repo.agenttasks.write' = ANY(hagane_effective_repo_perms(me.id, NULL, repo)), false)
    OR (i.confidential AND NOT hagane_sees_confidential(me.id, NULL, repo, i.id, i.author_id, i.on_behalf_of)) THEN
    RETURN 0;
  END IF;
  -- What it asks for, in order: (agent, source), the first mention alone.
  FOR want IN
    SELECT p, 'assignment' AS src FROM unnest(assignees) WITH ORDINALITY u(l, o)
      JOIN principals p ON lower(p.login) = lower(u.l) AND p.kind = 'agent' WHERE i.kind = 'issue'
    UNION ALL
    SELECT p, 'label' FROM agent_task_settings s JOIN principals p ON p.id = s.default_agent
      WHERE s.repo_id = repo AND i.kind = 'issue' AND EXISTS (SELECT 1 FROM unnest(labels) l WHERE lower(l) = lower(s.label))
    UNION ALL
    (SELECT p, 'mention' FROM unnest(mentions) WITH ORDINALITY u(l, o)
      JOIN principals p ON lower(p.login) = lower(u.l) AND p.kind = 'agent'
      WHERE EXISTS (SELECT 1 FROM org_members m WHERE m.org_id = r.org_id AND m.principal_id = p.id)
      ORDER BY u.o LIMIT 1)
  LOOP
    ag := want.p;
    IF hagane_agent_task_agent(ag, r) <> '' THEN
      CONTINUE;
    END IF;
    par := NULL;
    IF want.src = 'mention' AND i.kind = 'pull' THEN
      SELECT * INTO par FROM agent_tasks t WHERE t.repo_id = repo AND t.pull_id = i.id AND t.agent_id = ag.id
        ORDER BY t.number DESC LIMIT 1;
    ELSIF EXISTS (SELECT 1 FROM agent_tasks t WHERE t.issue_id = i.id AND t.agent_id = ag.id AND t.source = want.src
                    AND t.state IN ('queued', 'held', 'running')) THEN
      CONTINUE;
    END IF;
    text_ := CASE WHEN want.src = 'mention' THEN prompt_ ELSE i.title || E'\n\n' || i.body END;
    PERFORM 1 FROM repos WHERE id = repo FOR UPDATE;
    SELECT coalesce(max(t.number), 0) + 1 INTO n FROM agent_tasks t WHERE t.repo_id = repo;
    INSERT INTO agent_tasks (enterprise_id, repo_id, number, agent_id, requested_by, source, issue_id, prompt, parent_id,
                             base, branch, pull_id, source_id, max_cost, created_at)
    VALUES (eid, repo, n, ag.id, me.id, want.src, i.id, left(text_, 65536), par.id,
            coalesce(par.base, r.default_branch), coalesce(par.branch, 'agent/' || lower(ag.login) || '/' || n), par.pull_id,
            CASE WHEN want.src = 'mention' THEN source_id_ END, hagane_agent_task_default_cost(), at)
    RETURNING id INTO tid;
    -- For Actions (00155), as the API's createRepoAgentTask does.
    INSERT INTO events (enterprise_id, type, org_id, repo_id, perm, actor_id, actor_login, actor_kind, on_behalf_of, on_behalf_login, payload, at)
    VALUES (eid, 'agent_task.queued', r.org_id, repo, 'repo.agenttasks.read', me.id, me.login, me.kind, NULL, '',
            jsonb_build_object('task', tid, 'number', n, 'agent', ag.login), at);
    INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, resource, detail)
    VALUES (eid, r.org_id, at, 'agenttask.created', 'AgentTaskTrigger', me.id, me.login, me.kind, 'agent_task:' || tid,
            jsonb_build_object('number', n, 'agent', ag.login, 'source', want.src, 'issue', i.number, 'parent', par.number,
                               'repo_id', repo, 'max_cost', hagane_agent_task_default_cost()));
    made := made + 1;
  END LOOP;
  RETURN made;
END $$;

-- Cancels the open tasks event seq_ ends, and moves the cursor past it:
-- source_ assignment for an agent unassigned (login), label for the
-- repo's label taken off (login ''). How many it cancelled, or -1 when
-- the cursor was past it.
CREATE FUNCTION hagane_agent_task_untrigger(eid uuid, seq_ bigint, repo uuid, actor uuid, issue_no bigint, source_ text,
                                            agent_login text, label_ text, at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t agent_tasks; me principals; n int := 0;
BEGIN
  PERFORM hagane_worker_only();
  IF NOT hagane_agent_task_advance(eid, seq_) THEN
    RETURN -1;
  END IF;
  IF source_ = 'label' AND NOT EXISTS (SELECT 1 FROM agent_task_settings s WHERE s.repo_id = repo AND lower(s.label) = lower(label_)) THEN
    RETURN 0;
  END IF;
  SELECT * INTO me FROM principals WHERE id = actor;
  FOR t IN SELECT x.* FROM agent_tasks x JOIN issues i ON i.id = x.issue_id JOIN principals a ON a.id = x.agent_id
    WHERE x.repo_id = repo AND x.enterprise_id = eid AND i.number = issue_no AND x.source = source_
      AND x.state IN ('queued', 'held', 'running') AND (source_ = 'label' OR lower(a.login) = lower(agent_login))
    FOR UPDATE OF x
  LOOP
    PERFORM hagane_end_agent_task(t.id, 'cancelled', CASE WHEN source_ = 'label' THEN 'unlabeled' ELSE 'unassigned' END, at);
    INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, resource, detail)
    SELECT eid, r.org_id, at, 'agenttask.cancelled', 'AgentTaskTrigger', me.id, coalesce(me.login, ''), coalesce(me.kind, ''),
      'agent_task:' || t.id, jsonb_build_object('number', t.number, 'source', source_, 'repo_id', repo)
    FROM repos r WHERE r.id = repo;
    n := n + 1;
  END LOOP;
  RETURN n;
END $$;

-- A pull request opened from a task's branch, in the repo (not a fork's
-- of the same name), is the task's.
CREATE FUNCTION hagane_agent_task_pull_opened() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.cross_repo THEN
    RETURN NULL;
  END IF;
  UPDATE agent_tasks t SET pull_id = NEW.issue_id
  WHERE t.repo_id = NEW.repo_id AND t.branch = NEW.head_ref AND t.parent_id IS NULL AND t.pull_id IS NULL;
  RETURN NULL;
END $$;

-- The task on its issue's timeline: agent_task_started when it's made,
-- agent_task_finished when it ends, and agent_task_pull_opened when its
-- pull request is linked. Each names the task by number, and its agent.
CREATE FUNCTION hagane_agent_task_timeline() RETURNS trigger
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
CREATE TRIGGER agent_task_pull_opened AFTER INSERT ON pulls FOR EACH ROW EXECUTE FUNCTION hagane_agent_task_pull_opened();
CREATE TRIGGER agent_task_timeline AFTER INSERT OR UPDATE OF state, pull_id ON agent_tasks
  FOR EACH ROW EXECUTE FUNCTION hagane_agent_task_timeline();

REVOKE ALL ON FUNCTION hagane_agent_task_agent(principals, repos), hagane_agent_task_settings(uuid),
  hagane_set_agent_task_settings(uuid, text, text), hagane_agent_task_events(text[], int), hagane_agent_task_advance(uuid, bigint),
  hagane_agent_task_trigger(uuid, bigint, uuid, uuid, bigint, text[], text[], text[], text, uuid, timestamptz),
  hagane_agent_task_untrigger(uuid, bigint, uuid, uuid, bigint, text, text, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_agent_task_settings(uuid), hagane_set_agent_task_settings(uuid, text, text),
  hagane_agent_task_events(text[], int), hagane_agent_task_advance(uuid, bigint),
  hagane_agent_task_trigger(uuid, bigint, uuid, uuid, bigint, text[], text[], text[], text, uuid, timestamptz),
  hagane_agent_task_untrigger(uuid, bigint, uuid, uuid, bigint, text, text, text, timestamptz) TO hagane_app;

-- +goose Down
DROP TRIGGER agent_task_timeline ON agent_tasks;
DROP FUNCTION hagane_agent_task_timeline();
DROP TRIGGER agent_task_pull_opened ON pulls;
DROP FUNCTION hagane_agent_task_pull_opened();
DROP FUNCTION hagane_agent_task_untrigger(uuid, bigint, uuid, uuid, bigint, text, text, text, timestamptz);
DROP FUNCTION hagane_agent_task_trigger(uuid, bigint, uuid, uuid, bigint, text[], text[], text[], text, uuid, timestamptz);
DROP FUNCTION hagane_agent_task_advance(uuid, bigint);
DROP FUNCTION hagane_agent_task_events(text[], int);
DROP TABLE agent_task_cursors;
DROP FUNCTION hagane_set_agent_task_settings(uuid, text, text);
DROP FUNCTION hagane_agent_task_settings(uuid);
DROP FUNCTION hagane_agent_task_agent(principals, repos);
DROP TABLE agent_task_settings;
DROP INDEX agent_tasks_branch;
ALTER TABLE agent_tasks DROP COLUMN source_id;
