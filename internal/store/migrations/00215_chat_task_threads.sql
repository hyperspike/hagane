-- +goose Up
-- Agents in chat, slice 1 (docs/design/chat.md, CH5 plan): every agent
-- task has a thread. A task about an issue talks in the issue's thread; a
-- task without one has a thread of its own, kind task, whose id is the
-- task's. A task's token (run task:<id>) reads and writes its task's
-- thread and nothing else in chat, and is told which messages came from
-- someone who could have started the task.

ALTER TABLE conversations DROP CONSTRAINT conversations_kind_check;
ALTER TABLE conversations ADD CONSTRAINT conversations_kind_check CHECK (kind IN ('thread', 'channel', 'direct', 'task'));
ALTER TABLE conversations ADD CONSTRAINT conversations_task
  CHECK (kind <> 'task' OR (agent_task_id IS NOT NULL AND id = agent_task_id AND issue_id IS NULL AND repo_id IS NOT NULL AND org_id IS NOT NULL));

-- A task's own thread, made with the task.
INSERT INTO conversations (id, kind, enterprise_id, org_id, repo_id, agent_task_id, created_at)
SELECT t.id, 'task', t.enterprise_id, r.org_id, t.repo_id, t.id, t.created_at
FROM agent_tasks t JOIN repos r ON r.id = t.repo_id WHERE t.issue_id IS NULL
ON CONFLICT DO NOTHING;

-- +goose StatementBegin
CREATE FUNCTION hagane_agent_task_thread_made() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.issue_id IS NULL THEN
    INSERT INTO conversations (id, kind, enterprise_id, org_id, repo_id, agent_task_id, created_at)
    SELECT NEW.id, 'task', NEW.enterprise_id, r.org_id, NEW.repo_id, NEW.id, NEW.created_at FROM repos r WHERE r.id = NEW.repo_id
    ON CONFLICT DO NOTHING;
  END IF;
  RETURN NULL;
END $$;

-- The task the request's credential is the token of (run task:<id>), or
-- null for any other credential.
CREATE FUNCTION hagane_chat_task_scope() RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT t.id FROM credentials c JOIN agent_tasks t ON t.credential_id = c.id
  WHERE c.id = hagane_current_credential() AND c.run LIKE 'task:%'
$$;

-- Task tid's thread: its issue's, or its own.
CREATE FUNCTION hagane_chat_task_thread(tid uuid) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(t.issue_id, t.id) FROM agent_tasks t WHERE t.id = tid
$$;

-- Whether the request may use conversation c at all: anything, unless it
-- is a task's token, which uses only its task's thread.
CREATE FUNCTION hagane_chat_task_admits(c uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN s.tid IS NULL THEN true ELSE c = hagane_chat_task_thread(s.tid) END
  FROM (SELECT hagane_chat_task_scope() AS tid) s
$$;

-- Whether the request reads task conversation c: it reads the task (its
-- repo's agent tasks), in an org whose chat is on.
CREATE FUNCTION hagane_chat_reads_task(c uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM conversations v JOIN repos r ON r.id = v.repo_id AND r.deleted_at IS NULL
    WHERE v.id = c AND v.kind = 'task' AND v.deleted_at IS NULL AND hagane_chat_on(v.org_id)
      AND 'repo.agenttasks.read' = ANY(hagane_request_repo_perms(v.repo_id)))
$$;

-- What the request may do in task conversation c: 'moderate' with the
-- repo's triage, 'write' with repo.agenttasks.write or as the task's own
-- agent, else ''.
CREATE FUNCTION hagane_chat_task_access(c uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE
    WHEN hagane_current_principal() IS NULL OR NOT hagane_chat_reads_task(c) THEN ''
    WHEN 'repo.issues.triage' = ANY(p.perms) THEN 'moderate'
    WHEN 'repo.agenttasks.write' = ANY(p.perms) OR t.agent_id = hagane_current_principal() THEN 'write'
    ELSE '' END
  FROM conversations v JOIN agent_tasks t ON t.id = v.agent_task_id,
    LATERAL (SELECT hagane_request_repo_perms(v.repo_id) AS perms) p
  WHERE v.id = c
$$;

-- The dispatchers, with 'task' added, and a task's token kept to its
-- task's thread.
CREATE OR REPLACE FUNCTION hagane_chat_reads(c uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT hagane_chat_task_admits(c) AND CASE coalesce((SELECT v.kind FROM conversations v WHERE v.id = c), 'thread')
    WHEN 'thread' THEN hagane_chat_reads_issue(c)
    WHEN 'channel' THEN hagane_chat_reads_channel(c)
    WHEN 'direct' THEN hagane_chat_reads_direct(c)
    WHEN 'task' THEN hagane_chat_reads_task(c)
    ELSE false END
$$;

CREATE OR REPLACE FUNCTION hagane_chat_access(c uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN NOT hagane_chat_task_admits(c) THEN '' ELSE CASE coalesce((SELECT v.kind FROM conversations v WHERE v.id = c), 'thread')
    WHEN 'thread' THEN CASE hagane_chat_thread_access(c) WHEN 'triage' THEN 'moderate' WHEN 'write' THEN 'write' ELSE '' END
    WHEN 'channel' THEN CASE
      WHEN hagane_current_principal() IS NULL OR NOT hagane_chat_reads_channel(c) OR NOT hagane_chat_person('chat.write')
        OR (SELECT v.archived_at FROM conversations v WHERE v.id = c) IS NOT NULL THEN ''
      WHEN hagane_chat_manages_channel(c) THEN 'moderate'
      ELSE 'write' END
    WHEN 'direct' THEN hagane_chat_direct_access(c)
    WHEN 'task' THEN hagane_chat_task_access(c)
    ELSE '' END END
$$;

-- As 00184's, a thread nobody has written in read through
-- hagane_chat_reads, so a task's token is kept to its own.
CREATE OR REPLACE FUNCTION hagane_chat_conversation(c uuid)
RETURNS TABLE (id uuid, kind text, org_id uuid, repo_id uuid, issue_id uuid, team_id uuid, name text, topic text, private boolean,
  last_pos bigint, created_at timestamptz, archived_at timestamptz, reads boolean, access text, manages boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT v.id, v.kind, v.org_id, v.repo_id, v.issue_id, v.team_id, v.name, v.topic, v.private, v.last_pos, v.created_at, v.archived_at,
    hagane_chat_reads(v.id), hagane_chat_access(v.id), hagane_chat_manages(v.id)
  FROM conversations v WHERE v.id = c AND v.deleted_at IS NULL AND (hagane_chat_reads(v.id) OR hagane_chat_manages(v.id))
  UNION ALL
  SELECT i.id, 'thread', r.org_id, r.id, i.id, NULL, '', '', false, 0, i.created_at, NULL, true, hagane_chat_access(i.id), false
  FROM issues i JOIN repos r ON r.id = i.repo_id
  WHERE i.id = c AND NOT EXISTS (SELECT 1 FROM conversations x WHERE x.id = c) AND hagane_chat_reads(i.id)
$$;

-- A task's thread keeps its messages as a thread does.
CREATE OR REPLACE FUNCTION hagane_chat_retention_days(v conversations) RETURNS int
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE v.kind
    WHEN 'thread' THEN (SELECT o.chat_retention_thread_days FROM orgs o WHERE o.id = v.org_id)
    WHEN 'task' THEN (SELECT o.chat_retention_thread_days FROM orgs o WHERE o.id = v.org_id)
    WHEN 'channel' THEN (SELECT o.chat_retention_channel_days FROM orgs o WHERE o.id = v.org_id)
    WHEN 'direct' THEN (SELECT e.chat_retention_direct_days FROM enterprises e WHERE e.id = v.enterprise_id)
  END
$$;

-- As 00212's, and a task's thread is read by who reads the task.
CREATE OR REPLACE FUNCTION hagane_chat_reads_as(p uuid, c uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM conversations v JOIN principals x ON x.id = p AND x.deleted_at IS NULL
    WHERE v.id = c AND v.deleted_at IS NULL AND CASE v.kind
      WHEN 'thread' THEN hagane_chat_on(v.org_id) AND hagane_reads_thread(p, v.issue_id, '', NULL)
      WHEN 'channel' THEN hagane_chat_on(v.org_id) AND hagane_is_org_member(p, v.org_id)
        AND (v.team_id IS NULL OR p IN (SELECT hagane_team_people(ARRAY[v.team_id])))
        AND (NOT v.private OR EXISTS (SELECT 1 FROM conversation_members m WHERE m.conversation_id = v.id AND m.principal_id = p))
      WHEN 'direct' THEN EXISTS (SELECT 1 FROM conversation_members m WHERE m.conversation_id = v.id AND m.principal_id = p)
        AND hagane_chat_direct_eligible(p, v.enterprise_id)
      WHEN 'task' THEN hagane_chat_on(v.org_id) AND 'repo.agenttasks.read' = ANY(hagane_effective_repo_perms(p, NULL, v.repo_id))
      ELSE false END)
$$;

-- Task tid's thread and number, for a request that reads the task (its
-- repo's agent tasks) or is its token; nothing otherwise.
CREATE FUNCTION hagane_chat_task_of(tid uuid, OUT thread uuid, OUT number bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(t.issue_id, t.id), t.number FROM agent_tasks t
  WHERE t.id = tid AND (hagane_chat_task_scope() = tid OR 'repo.agenttasks.read' = ANY(hagane_request_repo_perms(t.repo_id)))
$$;

-- Of authors, those whose messages steer task scope's agent: its
-- requester, and people who could have started the task
-- (repo.agenttasks.write on its repo). Empty for any request but a task's
-- token.
CREATE FUNCTION hagane_chat_steerers(authors uuid[]) RETURNS SETOF uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT a.id FROM agent_tasks t JOIN principals a ON a.id = ANY(authors) AND a.deleted_at IS NULL
  WHERE t.id = hagane_chat_task_scope()
    AND (a.id = t.requested_by
      OR (a.kind = 'user' AND 'repo.agenttasks.write' = ANY(hagane_effective_repo_perms(a.id, NULL, t.repo_id))))
$$;
-- +goose StatementEnd

CREATE TRIGGER agent_tasks_thread AFTER INSERT ON agent_tasks FOR EACH ROW EXECUTE FUNCTION hagane_agent_task_thread_made();

REVOKE ALL ON FUNCTION hagane_chat_task_scope(), hagane_chat_task_thread(uuid), hagane_chat_task_admits(uuid), hagane_chat_reads_task(uuid),
  hagane_chat_task_access(uuid), hagane_chat_steerers(uuid[]), hagane_chat_task_of(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_chat_task_scope(), hagane_chat_steerers(uuid[]), hagane_chat_task_of(uuid) TO hagane_app;

-- +goose Down
DROP TRIGGER agent_tasks_thread ON agent_tasks;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_chat_reads_as(p uuid, c uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM conversations v JOIN principals x ON x.id = p AND x.deleted_at IS NULL
    WHERE v.id = c AND v.deleted_at IS NULL AND CASE v.kind
      WHEN 'thread' THEN hagane_chat_on(v.org_id) AND hagane_reads_thread(p, v.issue_id, '', NULL)
      WHEN 'channel' THEN hagane_chat_on(v.org_id) AND hagane_is_org_member(p, v.org_id)
        AND (v.team_id IS NULL OR p IN (SELECT hagane_team_people(ARRAY[v.team_id])))
        AND (NOT v.private OR EXISTS (SELECT 1 FROM conversation_members m WHERE m.conversation_id = v.id AND m.principal_id = p))
      WHEN 'direct' THEN EXISTS (SELECT 1 FROM conversation_members m WHERE m.conversation_id = v.id AND m.principal_id = p)
        AND hagane_chat_direct_eligible(p, v.enterprise_id)
      ELSE false END)
$$;

CREATE OR REPLACE FUNCTION hagane_chat_retention_days(v conversations) RETURNS int
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE v.kind
    WHEN 'thread' THEN (SELECT o.chat_retention_thread_days FROM orgs o WHERE o.id = v.org_id)
    WHEN 'channel' THEN (SELECT o.chat_retention_channel_days FROM orgs o WHERE o.id = v.org_id)
    WHEN 'direct' THEN (SELECT e.chat_retention_direct_days FROM enterprises e WHERE e.id = v.enterprise_id)
  END
$$;

CREATE OR REPLACE FUNCTION hagane_chat_conversation(c uuid)
RETURNS TABLE (id uuid, kind text, org_id uuid, repo_id uuid, issue_id uuid, team_id uuid, name text, topic text, private boolean,
  last_pos bigint, created_at timestamptz, archived_at timestamptz, reads boolean, access text, manages boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT v.id, v.kind, v.org_id, v.repo_id, v.issue_id, v.team_id, v.name, v.topic, v.private, v.last_pos, v.created_at, v.archived_at,
    hagane_chat_reads(v.id), hagane_chat_access(v.id), hagane_chat_manages(v.id)
  FROM conversations v WHERE v.id = c AND v.deleted_at IS NULL AND (hagane_chat_reads(v.id) OR hagane_chat_manages(v.id))
  UNION ALL
  SELECT i.id, 'thread', r.org_id, r.id, i.id, NULL, '', '', false, 0, i.created_at, NULL, true, hagane_chat_access(i.id), false
  FROM issues i JOIN repos r ON r.id = i.repo_id
  WHERE i.id = c AND NOT EXISTS (SELECT 1 FROM conversations x WHERE x.id = c) AND hagane_chat_reads_issue(i.id)
$$;

CREATE OR REPLACE FUNCTION hagane_chat_reads(c uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE coalesce((SELECT v.kind FROM conversations v WHERE v.id = c), 'thread')
    WHEN 'thread' THEN hagane_chat_reads_issue(c)
    WHEN 'channel' THEN hagane_chat_reads_channel(c)
    WHEN 'direct' THEN hagane_chat_reads_direct(c)
    ELSE false END
$$;

CREATE OR REPLACE FUNCTION hagane_chat_access(c uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE coalesce((SELECT v.kind FROM conversations v WHERE v.id = c), 'thread')
    WHEN 'thread' THEN CASE hagane_chat_thread_access(c) WHEN 'triage' THEN 'moderate' WHEN 'write' THEN 'write' ELSE '' END
    WHEN 'channel' THEN CASE
      WHEN hagane_current_principal() IS NULL OR NOT hagane_chat_reads_channel(c) OR NOT hagane_chat_person('chat.write')
        OR (SELECT v.archived_at FROM conversations v WHERE v.id = c) IS NOT NULL THEN ''
      WHEN hagane_chat_manages_channel(c) THEN 'moderate'
      ELSE 'write' END
    WHEN 'direct' THEN hagane_chat_direct_access(c)
    ELSE '' END
$$;
-- +goose StatementEnd

DROP FUNCTION hagane_chat_task_of(uuid);
DROP FUNCTION hagane_chat_steerers(uuid[]);
DROP FUNCTION hagane_chat_task_access(uuid);
DROP FUNCTION hagane_chat_reads_task(uuid);
DROP FUNCTION hagane_chat_task_admits(uuid);
DROP FUNCTION hagane_chat_task_thread(uuid);
DROP FUNCTION hagane_chat_task_scope();
DROP FUNCTION hagane_agent_task_thread_made();
DELETE FROM conversations WHERE kind = 'task';
ALTER TABLE conversations DROP CONSTRAINT conversations_task;
ALTER TABLE conversations DROP CONSTRAINT conversations_kind_check;
ALTER TABLE conversations ADD CONSTRAINT conversations_kind_check CHECK (kind IN ('thread', 'channel', 'direct'));
