-- +goose Up
-- Agents in chat, slice 2 (docs/design/chat.md, CH5 plan): a mention
-- starts a task, in the post request, and Hagane writes notices.
--
-- A notice is a message Hagane writes in a conversation: no author, never
-- edited, never replied to; a moderator may delete one, and it is kept,
-- held and expired as the conversation's other messages are.

ALTER TABLE chat_messages ADD COLUMN notice boolean NOT NULL DEFAULT false;
ALTER TABLE chat_messages ADD CONSTRAINT chat_messages_notice CHECK (NOT notice OR (author_id IS NULL AND on_behalf_of IS NULL AND reply_to IS NULL));

CREATE INDEX agent_tasks_source ON agent_tasks (source_id) WHERE source_id IS NOT NULL;

-- Whether naming an agent in one of the org's private channels starts a
-- task: on by default. The task's prompt carries the channel's messages,
-- and whoever reads the repo's tasks reads it, members of the channel or
-- not; an org that wants its private channels kept to their members turns
-- it off.
ALTER TABLE orgs ADD COLUMN chat_private_channel_tasks boolean NOT NULL DEFAULT true;

-- +goose StatementBegin
-- Writes notice body_ in conversation c, for this schema's own functions.
CREATE FUNCTION hagane_chat_notice(c uuid, body_ text, at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n bigint; mid uuid;
BEGIN
  UPDATE conversations SET last_pos = last_pos + 1 WHERE id = c RETURNING last_pos INTO n;
  IF n IS NULL THEN
    RETURN NULL;
  END IF;
  INSERT INTO chat_messages (conversation_id, author_id, body, pos, created_at, notice)
  VALUES (c, NULL, left(body_, 16384), n, at, true)
  RETURNING id INTO mid;
  RETURN mid;
END $$;

-- As 00184's, never an edit of a notice, and a change nobody is shown to
-- have the right to is refused, not let through as null.
CREATE OR REPLACE FUNCTION hagane_chat_may_change(m chat_messages, edit boolean) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(m.deleted_at IS NULL AND CASE hagane_chat_access(m.conversation_id)
    WHEN 'moderate' THEN edit = false OR (NOT m.notice AND (m.author_id = hagane_current_principal() OR m.on_behalf_of = hagane_current_principal()))
    WHEN 'write' THEN NOT m.notice AND (m.author_id = hagane_current_principal() OR m.on_behalf_of = hagane_current_principal())
    ELSE false END, false)
$$;

-- As 00184's, and a notice is never replied to.
CREATE OR REPLACE FUNCTION hagane_chat_post(iid uuid, body_ text, reply uuid, at timestamptz) RETURNS chat_messages
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me principals; v conversations; n bigint; m chat_messages;
BEGIN
  IF hagane_chat_access(iid) = '' THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  SELECT * INTO me FROM principals WHERE id = hagane_current_principal();
  -- A thread's row comes with its first message; other kinds have theirs.
  INSERT INTO conversations (id, kind, enterprise_id, org_id, repo_id, issue_id, created_at)
  SELECT i.id, 'thread', r.enterprise_id, r.org_id, r.id, i.id, at FROM issues i JOIN repos r ON r.id = i.repo_id WHERE i.id = iid
  ON CONFLICT (id) DO NOTHING;
  -- The conversation's lock first: its changes number in commit order. An
  -- archive or delete that got there first is seen here.
  SELECT * INTO v FROM conversations WHERE id = iid FOR UPDATE;
  IF v.id IS NULL OR v.archived_at IS NOT NULL OR v.deleted_at IS NOT NULL THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  IF reply IS NOT NULL AND NOT EXISTS (SELECT 1 FROM chat_messages x WHERE x.id = reply AND x.conversation_id = iid AND NOT x.notice) THEN
    RAISE EXCEPTION 'reply_to is not a message of this conversation' USING ERRCODE = '22023';
  END IF;
  UPDATE conversations SET last_pos = last_pos + 1 WHERE id = iid RETURNING last_pos INTO n;
  INSERT INTO chat_messages (conversation_id, author_id, on_behalf_of, body, reply_to, pos, created_at)
  VALUES (iid, me.id, me.on_behalf_of, body_, reply, n, at)
  RETURNING * INTO m;
  -- Posting reads up to it.
  INSERT INTO chat_read_markers (conversation_id, principal_id, pos, updated_at) VALUES (iid, me.id, n, at)
  ON CONFLICT (conversation_id, principal_id) DO UPDATE SET pos = greatest(chat_read_markers.pos, n), updated_at = at;
  RETURN m;
END $$;

-- As 00212's: a notice tells nobody (slice 3 says who hears of a task
-- held).
CREATE OR REPLACE FUNCTION hagane_chat_notify_enqueue() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.notice THEN
    RETURN NULL;
  END IF;
  IF TG_OP = 'INSERT' THEN
    INSERT INTO chat_notify_queue (message_id, old_body) VALUES (NEW.id, NULL) ON CONFLICT DO NOTHING;
  ELSIF NEW.deleted_at IS NULL AND NEW.body IS DISTINCT FROM OLD.body THEN
    INSERT INTO chat_notify_queue (message_id, old_body) VALUES (NEW.id, OLD.body) ON CONFLICT DO NOTHING;
  END IF;
  RETURN NULL;
END $$;

-- Starts the task message mid, just posted by the request, asks for by
-- naming an agent (mentions: the logins it names, in order). By the
-- comment rules (00161): the first agent of the org named, by a person
-- with repo.agenttasks.write, who isn't an agent's token; in a pull
-- request's thread a follow-up on that agent's last task there, in an
-- issue's none while it has one open there. In a channel it is on the
-- channel's default repo, with its last 50 messages to the mention as the
-- prompt; a channel without one gets a notice instead. Never in a direct
-- conversation or a task's thread. Returns the task, or the notice, or
-- neither.
CREATE FUNCTION hagane_chat_mention_task(mid uuid, mentions text[], at timestamptz, OUT task_id uuid, OUT notice_id uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me principals; m chat_messages; v conversations; r repos; i issues; ag principals; par agent_tasks; n bigint; prompt_ text;
BEGIN
  SELECT * INTO me FROM principals WHERE id = hagane_current_principal() AND deleted_at IS NULL;
  SELECT * INTO m FROM chat_messages WHERE id = mid AND deleted_at IS NULL;
  IF me.id IS NULL OR me.kind <> 'user' OR m.id IS NULL OR m.author_id IS DISTINCT FROM me.id OR m.on_behalf_of IS NOT NULL
    OR hagane_chat_task_scope() IS NOT NULL OR coalesce(cardinality(mentions), 0) = 0 THEN
    RETURN;
  END IF;
  SELECT * INTO v FROM conversations WHERE id = m.conversation_id AND deleted_at IS NULL;
  IF v.id IS NULL OR v.kind NOT IN ('thread', 'channel') OR NOT hagane_chat_reads(v.id) THEN
    RETURN;
  END IF;
  SELECT p.* INTO ag FROM unnest(mentions) WITH ORDINALITY u(l, o)
    JOIN principals p ON lower(p.login) = lower(u.l) AND p.kind = 'agent' AND p.deleted_at IS NULL
    WHERE EXISTS (SELECT 1 FROM org_members x WHERE x.org_id = v.org_id AND x.principal_id = p.id)
    ORDER BY u.o LIMIT 1;
  IF ag.id IS NULL THEN
    RETURN;
  END IF;
  IF v.kind = 'channel' AND v.repo_id IS NULL THEN
    notice_id := hagane_chat_notice(v.id, ag.login || ' wasn''t asked to do anything: this channel has no default repository for agent tasks. '
      || 'Whoever manages the channel can set one.', at);
    RETURN;
  END IF;
  IF v.kind = 'channel' AND v.private AND NOT (SELECT o.chat_private_channel_tasks FROM orgs o WHERE o.id = v.org_id) THEN
    notice_id := hagane_chat_notice(v.id, ag.login || ' wasn''t asked to do anything: this org doesn''t start agent tasks from private channels, '
      || 'whose messages a task would show to everyone who reads the repository''s tasks.', at);
    RETURN;
  END IF;
  SELECT * INTO r FROM repos WHERE id = v.repo_id AND deleted_at IS NULL;
  IF r.id IS NULL OR r.archived OR NOT coalesce('repo.agenttasks.write' = ANY(hagane_request_repo_perms(r.id)), false)
    OR hagane_agent_task_agent(ag, r) <> '' THEN
    RETURN;
  END IF;
  IF v.kind = 'thread' THEN
    SELECT * INTO i FROM issues s WHERE s.id = v.issue_id AND s.deleted_at IS NULL;
    IF i.id IS NULL THEN
      RETURN;
    END IF;
    IF i.kind = 'pull' THEN
      SELECT * INTO par FROM agent_tasks t WHERE t.repo_id = r.id AND t.pull_id = i.id AND t.agent_id = ag.id ORDER BY t.number DESC LIMIT 1;
    ELSIF EXISTS (SELECT 1 FROM agent_tasks t WHERE t.issue_id = i.id AND t.agent_id = ag.id AND t.state IN ('queued', 'held', 'running')) THEN
      RETURN;
    END IF;
    prompt_ := m.body;
  ELSE
    -- The channel's last 50 messages to the mention, oldest first, the
    -- newest kept when they run long.
    SELECT right(string_agg(coalesce(a.login, 'someone') || ': ' || x.body, E'\n\n' ORDER BY x.pos), 65536) INTO prompt_
    FROM (SELECT y.* FROM chat_messages y WHERE y.conversation_id = v.id AND y.pos <= m.pos AND y.deleted_at IS NULL AND NOT y.notice
          ORDER BY y.pos DESC LIMIT 50) x
    LEFT JOIN principals a ON a.id = x.author_id;
  END IF;
  PERFORM 1 FROM repos WHERE id = r.id FOR UPDATE;
  SELECT coalesce(max(t.number), 0) + 1 INTO n FROM agent_tasks t WHERE t.repo_id = r.id;
  INSERT INTO agent_tasks (enterprise_id, repo_id, number, agent_id, requested_by, source, issue_id, prompt, parent_id,
                           base, branch, pull_id, source_id, max_cost, created_at)
  VALUES (r.enterprise_id, r.id, n, ag.id, me.id, 'mention', i.id, left(prompt_, 65536), par.id,
          coalesce(par.base, r.default_branch), coalesce(par.branch, 'agent/' || lower(ag.login) || '/' || n), par.pull_id,
          mid, hagane_agent_task_default_cost(), at)
  RETURNING id INTO task_id;
  -- For Actions (00155), as the API's createRepoAgentTask does.
  INSERT INTO events (enterprise_id, type, org_id, repo_id, perm, actor_id, actor_login, actor_kind, on_behalf_of, on_behalf_login, payload, at)
  VALUES (r.enterprise_id, 'agent_task.queued', r.org_id, r.id, 'repo.agenttasks.read', me.id, me.login, me.kind, NULL, '',
          jsonb_build_object('task', task_id, 'number', n, 'agent', ag.login), at);
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, resource, detail)
  VALUES (r.enterprise_id, r.org_id, at, 'agenttask.created', 'ChatMention', me.id, me.login, me.kind, 'agent_task:' || task_id,
          jsonb_build_object('number', n, 'agent', ag.login, 'source', 'mention', 'issue', i.number, 'parent', par.number,
                             'repo_id', r.id, 'conversation', v.id, 'message', mid, 'max_cost', hagane_agent_task_default_cost()));
END $$;

-- Sets whether org oid's private channels start agent tasks, for its
-- owners (org.channels.admin). Returns what it was.
CREATE FUNCTION hagane_set_org_chat_private_tasks(oid uuid, allowed boolean) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE was boolean;
BEGIN
  IF hagane_current_principal() IS NULL OR NOT 'org.channels.admin' = ANY(hagane_request_org_perms(oid)) THEN
    RAISE EXCEPTION 'only org.channels.admin says whether private channels start agent tasks' USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT chat_private_channel_tasks INTO was FROM orgs WHERE id = oid AND deleted_at IS NULL FOR UPDATE;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such org' USING ERRCODE = 'no_data_found';
  END IF;
  UPDATE orgs SET chat_private_channel_tasks = allowed WHERE id = oid;
  RETURN was;
END $$;

-- The tasks messages mids started, for a request that reads them.
CREATE FUNCTION hagane_chat_message_tasks(mids uuid[]) RETURNS TABLE (message_id uuid, number bigint, repository text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT t.source_id, t.number, o.login || '/' || r.name
  FROM agent_tasks t JOIN repos r ON r.id = t.repo_id JOIN orgs o ON o.id = r.org_id
  WHERE t.source_id = ANY(mids) AND t.source = 'mention' AND 'repo.agenttasks.read' = ANY(hagane_request_repo_perms(t.repo_id))
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_chat_notice(uuid, text, timestamptz), hagane_chat_mention_task(uuid, text[], timestamptz),
  hagane_chat_message_tasks(uuid[]), hagane_set_org_chat_private_tasks(uuid, boolean) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_chat_mention_task(uuid, text[], timestamptz), hagane_chat_message_tasks(uuid[]),
  hagane_set_org_chat_private_tasks(uuid, boolean) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_set_org_chat_private_tasks(uuid, boolean);
DROP FUNCTION hagane_chat_message_tasks(uuid[]);
DROP FUNCTION hagane_chat_mention_task(uuid, text[], timestamptz);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_chat_notify_enqueue() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    INSERT INTO chat_notify_queue (message_id, old_body) VALUES (NEW.id, NULL) ON CONFLICT DO NOTHING;
  ELSIF NEW.deleted_at IS NULL AND NEW.body IS DISTINCT FROM OLD.body THEN
    INSERT INTO chat_notify_queue (message_id, old_body) VALUES (NEW.id, OLD.body) ON CONFLICT DO NOTHING;
  END IF;
  RETURN NULL;
END $$;

CREATE OR REPLACE FUNCTION hagane_chat_post(iid uuid, body_ text, reply uuid, at timestamptz) RETURNS chat_messages
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me principals; v conversations; n bigint; m chat_messages;
BEGIN
  IF hagane_chat_access(iid) = '' THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  SELECT * INTO me FROM principals WHERE id = hagane_current_principal();
  INSERT INTO conversations (id, kind, enterprise_id, org_id, repo_id, issue_id, created_at)
  SELECT i.id, 'thread', r.enterprise_id, r.org_id, r.id, i.id, at FROM issues i JOIN repos r ON r.id = i.repo_id WHERE i.id = iid
  ON CONFLICT (id) DO NOTHING;
  SELECT * INTO v FROM conversations WHERE id = iid FOR UPDATE;
  IF v.id IS NULL OR v.archived_at IS NOT NULL OR v.deleted_at IS NOT NULL THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  IF reply IS NOT NULL AND NOT EXISTS (SELECT 1 FROM chat_messages x WHERE x.id = reply AND x.conversation_id = iid) THEN
    RAISE EXCEPTION 'reply_to is not a message of this conversation' USING ERRCODE = '22023';
  END IF;
  UPDATE conversations SET last_pos = last_pos + 1 WHERE id = iid RETURNING last_pos INTO n;
  INSERT INTO chat_messages (conversation_id, author_id, on_behalf_of, body, reply_to, pos, created_at)
  VALUES (iid, me.id, me.on_behalf_of, body_, reply, n, at)
  RETURNING * INTO m;
  INSERT INTO chat_read_markers (conversation_id, principal_id, pos, updated_at) VALUES (iid, me.id, n, at)
  ON CONFLICT (conversation_id, principal_id) DO UPDATE SET pos = greatest(chat_read_markers.pos, n), updated_at = at;
  RETURN m;
END $$;

CREATE OR REPLACE FUNCTION hagane_chat_may_change(m chat_messages, edit boolean) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT m.deleted_at IS NULL AND CASE hagane_chat_access(m.conversation_id)
    WHEN 'moderate' THEN edit = false OR m.author_id = hagane_current_principal() OR m.on_behalf_of = hagane_current_principal()
    WHEN 'write' THEN m.author_id = hagane_current_principal() OR m.on_behalf_of = hagane_current_principal()
    ELSE false END
$$;
-- +goose StatementEnd

DROP FUNCTION hagane_chat_notice(uuid, text, timestamptz);
ALTER TABLE orgs DROP COLUMN chat_private_channel_tasks;
DROP INDEX agent_tasks_source;
DELETE FROM chat_messages WHERE notice;
ALTER TABLE chat_messages DROP CONSTRAINT chat_messages_notice;
ALTER TABLE chat_messages DROP COLUMN notice;
