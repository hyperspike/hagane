-- +goose Up
-- Chat in the inbox and email (docs/design/chat.md, CH4 part one). The
-- inbox gains a second subject beside the issue: a channel or a direct
-- conversation. A thread's messages are told on its issue's entry, as its
-- comments are. Chat writes no events, so a queue of messages to tell of
-- takes the outbox's place, drained by the same worker.

-- The inbox, its mail and its unsubscribe links: an issue's or a
-- conversation's, exactly one. The key is the subject; each kind keeps a
-- unique key of its own for ON CONFLICT, and its cascade.
ALTER TABLE notifications DROP CONSTRAINT notifications_pkey;
ALTER TABLE notifications ALTER COLUMN issue_id DROP NOT NULL;
ALTER TABLE notifications ADD COLUMN conversation_id uuid REFERENCES conversations ON DELETE CASCADE;
ALTER TABLE notifications ADD CONSTRAINT notifications_subject CHECK (num_nonnulls(issue_id, conversation_id) = 1);
ALTER TABLE notifications ADD COLUMN subject uuid GENERATED ALWAYS AS (coalesce(issue_id, conversation_id)) STORED;
ALTER TABLE notifications ADD PRIMARY KEY (principal_id, subject);
CREATE UNIQUE INDEX notifications_issue_key ON notifications (principal_id, issue_id);
CREATE UNIQUE INDEX notifications_conversation_key ON notifications (principal_id, conversation_id);
CREATE INDEX notifications_conversation ON notifications (conversation_id);
DROP INDEX notifications_inbox;
CREATE INDEX notifications_inbox ON notifications (principal_id, updated_at DESC, subject DESC);
-- A thread's message is part chat of its issue's entry.
ALTER TABLE notifications DROP CONSTRAINT notifications_part_check;
ALTER TABLE notifications ADD CONSTRAINT notifications_part_check CHECK (part IN ('', 'comment', 'review', 'line', 'chat'));

ALTER TABLE email_queue ALTER COLUMN issue_id DROP NOT NULL;
ALTER TABLE email_queue ADD COLUMN conversation_id uuid REFERENCES conversations ON DELETE CASCADE;
ALTER TABLE email_queue ADD CONSTRAINT email_queue_subject CHECK (num_nonnulls(issue_id, conversation_id) = 1);
CREATE INDEX email_queue_conversation ON email_queue (principal_id, conversation_id);
CREATE INDEX email_queue_conversation_fk ON email_queue (conversation_id);

ALTER TABLE email_unsubscribes ALTER COLUMN issue_id DROP NOT NULL;
ALTER TABLE email_unsubscribes ADD COLUMN conversation_id uuid REFERENCES conversations ON DELETE CASCADE;
ALTER TABLE email_unsubscribes ADD CONSTRAINT email_unsubscribes_subject CHECK (num_nonnulls(issue_id, conversation_id) = 1);
ALTER TABLE email_unsubscribes ADD CONSTRAINT email_unsubscribes_conversation_key UNIQUE (principal_id, conversation_id);
CREATE INDEX email_unsubscribes_conversation ON email_unsubscribes (conversation_id);

-- Reasons for chat: a message in a direct conversation you're in, and
-- @channel in a channel you're in. @here is told too (reason here), and
-- never mailed, so it isn't one to choose.
ALTER TABLE email_preferences DROP CONSTRAINT email_preferences_reasons_check;
ALTER TABLE email_preferences ADD CONSTRAINT email_preferences_reasons_check
  CHECK (reasons <@ ARRAY['mention', 'team_mention', 'direct', 'review_requested', 'assigned', 'channel', 'author', 'participating', 'subscribed', 'watching']);

-- A muted channel or direct conversation tells you only when you're named.
-- A thread is muted through its issue.
ALTER TABLE conversation_members ADD COLUMN muted boolean NOT NULL DEFAULT false;

-- How long chat's mail waits, to be dropped if read meanwhile.
ALTER TABLE chat_user_settings ADD COLUMN email_delay int NOT NULL DEFAULT 120 CHECK (email_delay BETWEEN 0 AND 3600);

-- Messages to tell people of: queued by a post, and by an edit that
-- changed the text (with what it said before, so only whom it newly names
-- is told). The first edit's old text is kept until the worker comes.
CREATE TABLE chat_notify_queue (
  message_id uuid PRIMARY KEY REFERENCES chat_messages ON DELETE CASCADE,
  old_body   text,
  queued_at  timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE chat_notify_queue ENABLE ROW LEVEL SECURITY;

-- @here and @channel name no one.
INSERT INTO namespaces (name, kind, owner_id) VALUES
  ('here', 'reserved', '00000000-0000-0000-0000-000000000000'),
  ('channel', 'reserved', '00000000-0000-0000-0000-000000000000')
ON CONFLICT (name) DO NOTHING;

-- +goose StatementBegin
CREATE FUNCTION hagane_chat_notify_enqueue() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    INSERT INTO chat_notify_queue (message_id, old_body) VALUES (NEW.id, NULL) ON CONFLICT DO NOTHING;
  ELSIF NEW.deleted_at IS NULL AND NEW.body IS DISTINCT FROM OLD.body THEN
    INSERT INTO chat_notify_queue (message_id, old_body) VALUES (NEW.id, OLD.body) ON CONFLICT DO NOTHING;
  END IF;
  RETURN NULL;
END $$;

-- Reasons, the most personal first.
CREATE OR REPLACE FUNCTION hagane_reason_rank(reason text) RETURNS int
LANGUAGE sql IMMUTABLE AS $$
  SELECT array_position(ARRAY['mention', 'team_mention', 'direct', 'review_requested', 'assigned', 'channel', 'here', 'author', 'participating', 'subscribed', 'watching'], reason)
$$;

-- Whether principal p reads conversation c, as hagane_chat_reads says for
-- the request: a thread as its issue, in an org whose chat is on; a
-- channel as one of its org (of its team, for a team's; a member, for a
-- private one); a direct conversation as one of its members. Everything
-- that tells someone of a conversation goes through this.
CREATE FUNCTION hagane_chat_reads_as(p uuid, c uuid) RETURNS boolean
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

-- Whether the request may page channel c with @channel or @here: never an
-- agent, and in a channel of more than 50 members only who manages it.
-- Anywhere else they name no one, so there is nothing to refuse.
CREATE FUNCTION hagane_chat_may_page(c uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM conversations v WHERE v.id = c AND v.kind = 'channel') THEN true
    WHEN EXISTS (SELECT 1 FROM principals x WHERE x.id = hagane_current_principal() AND x.kind = 'agent') THEN false
    WHEN (SELECT count(*) FROM conversation_members m WHERE m.conversation_id = c) <= 50 THEN true
    ELSE hagane_chat_manages(c) END
$$;

-- The next messages to tell of, oldest first, with whatever the worker
-- needs to find whom they name.
CREATE FUNCTION hagane_chat_notify_next(lim int)
RETURNS TABLE (message_id uuid, kind text, body text, old_body text, author_kind text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT q.message_id, v.kind, m.body, q.old_body, coalesce(a.kind, '')
  FROM chat_notify_queue q JOIN chat_messages m ON m.id = q.message_id JOIN conversations v ON v.id = m.conversation_id
  LEFT JOIN principals a ON a.id = m.author_id
  ORDER BY q.queued_at, q.message_id LIMIT lim;
END $$;

-- Tells people of message mid, once: it takes the message off the queue.
--   people, teams   whom it newly names: logins, and org/slug, in lower case
--   paged           'channel' or 'here' when it newly says @channel or
--                   @here, else '' (a channel's only)
--   edit            an edit: only whom it newly names (or pages) is told
-- In a thread on an issue, the issue's entry is told, part chat, by the
-- comment rules: whom it names, its author, who took part, who
-- subscribed. In a channel: whom it names, and its members when paged. In a
-- direct conversation: every member, and whom it names. Not its author,
-- nor who can't read it, has read past it already, or muted it (unless
-- named); in a direct conversation, not who blocked its author.
CREATE FUNCTION hagane_chat_notify_message(mid uuid, people text[], teams_ text[], paged text, edit boolean, now_at timestamptz)
RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE m chat_messages; v conversations; i issues; pages boolean; ev text; n int;
BEGIN
  PERFORM hagane_worker_only();
  DELETE FROM chat_notify_queue q WHERE q.message_id = mid;
  IF NOT FOUND THEN RETURN 0; END IF;
  SELECT x.* INTO m FROM chat_messages x WHERE x.id = mid AND x.deleted_at IS NULL;
  IF NOT FOUND THEN RETURN 0; END IF;
  SELECT x.* INTO v FROM conversations x WHERE x.id = m.conversation_id AND x.deleted_at IS NULL;
  IF NOT FOUND THEN RETURN 0; END IF;
  ev := CASE WHEN edit THEN 'chat.message.edited' ELSE 'chat.message.created' END;
  -- Only people and bots of the conversation's enterprise page a team, as
  -- in comments: not an agent.
  pages := EXISTS (SELECT 1 FROM principals a WHERE a.id = m.author_id AND a.kind <> 'agent' AND a.enterprise_id = v.enterprise_id);

  IF v.kind = 'thread' THEN
    SELECT x.* INTO i FROM issues x WHERE x.id = v.issue_id AND x.deleted_at IS NULL;
    IF NOT FOUND THEN RETURN 0; END IF;
    WITH cand(pid, reason) AS (
      SELECT p.id, 'mention' FROM principals p WHERE lower(p.login) = ANY(people)
      UNION ALL
      SELECT hagane_team_people(ARRAY(SELECT t.id FROM teams t JOIN orgs o ON o.id = t.org_id
        WHERE t.org_id = v.org_id AND t.deleted_at IS NULL AND lower(o.login) || '/' || t.slug = ANY(teams_))), 'team_mention'
      WHERE pages AND cardinality(teams_) > 0
      UNION ALL
      SELECT unnest(ARRAY[i.author_id, i.on_behalf_of]), 'author' WHERE NOT edit
      UNION ALL
      SELECT unnest(ARRAY[c.author_id, c.on_behalf_of]), 'participating' FROM issue_comments c
      WHERE NOT edit AND c.issue_id = i.id AND c.deleted_at IS NULL
      UNION ALL
      SELECT unnest(ARRAY[x.author_id, x.on_behalf_of]), 'participating' FROM chat_messages x
      WHERE NOT edit AND x.conversation_id = v.id AND x.deleted_at IS NULL
      UNION ALL
      SELECT a.principal_id, 'participating' FROM issue_assignees a WHERE NOT edit AND a.issue_id = i.id
      UNION ALL
      SELECT s.principal_id, 'subscribed' FROM issue_subscriptions s WHERE NOT edit AND s.issue_id = i.id AND s.level = 'subscribed'
    ),
    best AS MATERIALIZED (
      SELECT DISTINCT ON (c.pid) c.pid, c.reason
      FROM cand c JOIN principals p ON p.id = c.pid AND p.deleted_at IS NULL AND (p.kind = 'user' OR c.reason = 'mention')
      LEFT JOIN issue_subscriptions s ON s.principal_id = c.pid AND s.issue_id = i.id
      LEFT JOIN repo_subscriptions w ON w.principal_id = c.pid AND w.repo_id = i.repo_id
      LEFT JOIN chat_read_markers k ON k.conversation_id = v.id AND k.principal_id = c.pid
      WHERE c.pid IS DISTINCT FROM m.author_id AND c.pid IS DISTINCT FROM m.on_behalf_of
        AND s.level IS DISTINCT FROM 'muted' AND (w.level IS DISTINCT FROM 'ignored' OR s.level = 'subscribed')
        AND coalesce(k.pos, 0) < m.pos
      ORDER BY c.pid, hagane_reason_rank(c.reason)
    )
    INSERT INTO notifications AS x (principal_id, issue_id, reason, event, actor_id, part, part_id, updated_at)
    SELECT b.pid, i.id, b.reason, ev, m.author_id, 'chat', m.id, now_at
    FROM best b WHERE hagane_chat_reads_as(b.pid, v.id)
    ON CONFLICT (principal_id, issue_id) DO UPDATE SET
      reason = CASE WHEN x.state = 'unread' AND hagane_reason_rank(x.reason) < hagane_reason_rank(excluded.reason)
        THEN x.reason ELSE excluded.reason END,
      state = 'unread', event = excluded.event, actor_id = excluded.actor_id, part = excluded.part, part_id = excluded.part_id,
      updated_at = excluded.updated_at;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
  END IF;

  WITH cand(pid, reason) AS (
    SELECT p.id, 'mention' FROM principals p WHERE lower(p.login) = ANY(people) AND p.enterprise_id = v.enterprise_id
    UNION ALL
    SELECT hagane_team_people(ARRAY(SELECT t.id FROM teams t JOIN orgs o ON o.id = t.org_id
      WHERE t.org_id = v.org_id AND t.deleted_at IS NULL AND lower(o.login) || '/' || t.slug = ANY(teams_))), 'team_mention'
    WHERE pages AND v.kind = 'channel' AND cardinality(teams_) > 0
    UNION ALL
    SELECT mb.principal_id, 'direct' FROM conversation_members mb WHERE v.kind = 'direct' AND NOT edit AND mb.conversation_id = v.id
    UNION ALL
    SELECT mb.principal_id, paged FROM conversation_members mb WHERE v.kind = 'channel' AND paged IN ('channel', 'here') AND mb.conversation_id = v.id
  ),
  best AS MATERIALIZED (
    SELECT DISTINCT ON (c.pid) c.pid, c.reason
    FROM cand c JOIN principals p ON p.id = c.pid AND p.deleted_at IS NULL AND (p.kind = 'user' OR c.reason = 'mention')
    LEFT JOIN conversation_members mb ON mb.conversation_id = v.id AND mb.principal_id = c.pid
    LEFT JOIN chat_read_markers k ON k.conversation_id = v.id AND k.principal_id = c.pid
    WHERE c.pid IS DISTINCT FROM m.author_id AND c.pid IS DISTINCT FROM m.on_behalf_of
      AND (NOT coalesce(mb.muted, false) OR c.reason = 'mention')
      AND coalesce(k.pos, 0) < m.pos
      AND NOT (v.kind = 'direct' AND EXISTS (SELECT 1 FROM chat_blocks b WHERE b.blocker_id = c.pid
        AND b.blocked_id IN (m.author_id, m.on_behalf_of)))
    ORDER BY c.pid, hagane_reason_rank(c.reason)
  )
  INSERT INTO notifications AS x (principal_id, conversation_id, reason, event, actor_id, part, part_id, updated_at)
  SELECT b.pid, v.id, b.reason, ev, m.author_id, 'chat', m.id, now_at
  FROM best b WHERE hagane_chat_reads_as(b.pid, v.id)
  ON CONFLICT (principal_id, conversation_id) DO UPDATE SET
    reason = CASE WHEN x.state = 'unread' AND hagane_reason_rank(x.reason) < hagane_reason_rank(excluded.reason)
      THEN x.reason ELSE excluded.reason END,
    state = 'unread', event = excluded.event, actor_id = excluded.actor_id, part = excluded.part, part_id = excluded.part_id,
    updated_at = excluded.updated_at;
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n;
END $$;

-- Reading in chat is reading: a read marker past the message an entry was
-- made for marks it read, which drops its mail (hagane_email_read).
CREATE FUNCTION hagane_chat_read_notifications() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  UPDATE notifications n SET state = 'read'
  WHERE n.principal_id = NEW.principal_id AND n.state = 'unread' AND n.part = 'chat'
    AND n.subject = (SELECT coalesce(v.issue_id, v.id) FROM conversations v WHERE v.id = NEW.conversation_id)
    AND EXISTS (SELECT 1 FROM chat_messages m WHERE m.id = n.part_id AND m.conversation_id = NEW.conversation_id AND m.pos <= NEW.pos);
  RETURN NULL;
END $$;

-- Mutes or unmutes conversation c for the request, a member of it; it
-- returns what it was. A thread is muted through its issue.
CREATE FUNCTION hagane_chat_mute(c uuid, on_ boolean) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE was boolean;
BEGIN
  IF NOT hagane_chat_reads(c) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  SELECT m.muted INTO was FROM conversation_members m WHERE m.conversation_id = c AND m.principal_id = hagane_current_principal() FOR UPDATE;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'only a member mutes a conversation' USING ERRCODE = '55000';
  END IF;
  UPDATE conversation_members m SET muted = on_ WHERE m.conversation_id = c AND m.principal_id = hagane_current_principal();
  IF on_ THEN
    DELETE FROM email_queue e WHERE e.principal_id = hagane_current_principal() AND e.conversation_id = c AND e.reason <> 'mention';
  END IF;
  RETURN was;
END $$;

CREATE OR REPLACE FUNCTION hagane_email_reasons(p uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT reasons FROM email_preferences WHERE principal_id = p),
    ARRAY['mention', 'team_mention', 'direct', 'review_requested', 'assigned'])
$$;

-- As 00107's, for either subject. Chat's mail waits for its reader's
-- quiet period.
CREATE OR REPLACE FUNCTION hagane_email_enqueue() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE wait interval := interval '2 minutes';
BEGIN
  IF NEW.state = 'unread' AND NEW.reason = ANY(hagane_email_reasons(NEW.principal_id))
     AND EXISTS (SELECT 1 FROM principals WHERE id = NEW.principal_id AND kind = 'user' AND deleted_at IS NULL) THEN
    IF NEW.part = 'chat' THEN
      wait := make_interval(secs => coalesce((SELECT s.email_delay FROM chat_user_settings s WHERE s.principal_id = NEW.principal_id), 120));
    END IF;
    INSERT INTO email_queue (principal_id, issue_id, conversation_id, reason, event, actor_id, part, part_id, due_at)
    VALUES (NEW.principal_id, NEW.issue_id, NEW.conversation_id, NEW.reason, NEW.event, NEW.actor_id, NEW.part, NEW.part_id, NEW.updated_at + wait);
  END IF;
  RETURN NEW;
END $$;

CREATE OR REPLACE FUNCTION hagane_email_read() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM email_queue WHERE principal_id = NEW.principal_id
    AND (issue_id = NEW.issue_id OR conversation_id = NEW.conversation_id);
  RETURN NULL;
END $$;

-- As 00193's, for an issue's mail only (hagane_email_take_chat sends a
-- conversation's), and a thread's messages as its parts.
CREATE OR REPLACE FUNCTION hagane_email_take(now_at timestamptz)
RETURNS TABLE (id uuid, reason text, event text, actor text, part text, part_id uuid, text_ text, address text, token uuid,
  issue_id uuid, owner text, repo text, number bigint, kind text, title text, confidential boolean)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE q email_queue; i issues; r repos; o orgs; addr text; tok uuid; full_ boolean;
BEGIN
  PERFORM hagane_worker_only();
  -- One at a time, so two servers don't each take part of a message.
  PERFORM pg_advisory_xact_lock(hashtext('hagane_email_take'));
  LOOP
    SELECT e.* INTO q FROM email_queue e WHERE e.due_at <= now_at AND e.issue_id IS NOT NULL ORDER BY e.due_at, e.seq LIMIT 1;
    IF NOT FOUND THEN RETURN; END IF;
    SELECT x.* INTO i FROM issues x WHERE x.id = q.issue_id;
    SELECT x.* INTO r FROM repos x WHERE x.id = i.repo_id;
    SELECT x.* INTO o FROM orgs x WHERE x.id = r.org_id;
    addr := hagane_email_address(q.principal_id, o.id);
    IF addr = '' OR q.attempts >= 8
       OR NOT EXISTS (SELECT 1 FROM principals p WHERE p.id = q.principal_id AND p.deleted_at IS NULL)
       OR NOT EXISTS (SELECT 1 FROM notifications n WHERE n.principal_id = q.principal_id AND n.issue_id = i.id AND n.state = 'unread')
       OR EXISTS (SELECT 1 FROM issue_subscriptions s WHERE s.principal_id = q.principal_id AND s.issue_id = i.id AND s.level = 'muted')
       OR NOT hagane_reads_thread(q.principal_id, i.id, '', NULL) THEN
      DELETE FROM email_queue e WHERE e.principal_id = q.principal_id AND e.issue_id = i.id;
      CONTINUE;
    END IF;
    DELETE FROM email_queue e WHERE e.principal_id = q.principal_id AND e.issue_id = i.id
      AND (NOT hagane_reads_thread(q.principal_id, i.id, e.part, e.part_id)
        OR e.part = 'comment' AND NOT EXISTS (SELECT 1 FROM issue_comments c WHERE c.id = e.part_id AND c.deleted_at IS NULL)
        OR e.part = 'line' AND NOT EXISTS (SELECT 1 FROM pull_review_comments l WHERE l.id = e.part_id AND l.deleted_at IS NULL AND NOT l.pending)
        OR e.part = 'review' AND NOT EXISTS (SELECT 1 FROM pull_reviews v WHERE v.id = e.part_id AND v.state <> 'pending')
        OR e.part = 'chat' AND NOT (EXISTS (SELECT 1 FROM chat_messages m WHERE m.id = e.part_id AND m.deleted_at IS NULL)
          AND hagane_chat_reads_as(q.principal_id, i.id)));
    IF NOT EXISTS (SELECT 1 FROM email_queue e WHERE e.principal_id = q.principal_id AND e.issue_id = i.id) THEN CONTINUE; END IF;
    UPDATE email_queue e SET attempts = q.attempts + 1, due_at = now_at + interval '5 minutes' * (1 << q.attempts)
    WHERE e.principal_id = q.principal_id AND e.issue_id = i.id;
    INSERT INTO email_unsubscribes AS u (principal_id, issue_id) VALUES (q.principal_id, i.id)
    ON CONFLICT ON CONSTRAINT email_unsubscribes_principal_id_issue_id_key DO UPDATE SET issue_id = excluded.issue_id
    RETURNING u.token INTO tok;
    -- The title and the text leave the database only when they may be sent.
    full_ := o.email_content = 'full' AND NOT i.confidential;
    RETURN QUERY SELECT e.id, e.reason, e.event, coalesce((SELECT a.login FROM principals a WHERE a.id = e.actor_id), ''), e.part, e.part_id,
      CASE WHEN NOT full_ THEN ''
        WHEN e.part = 'comment' THEN (SELECT CASE WHEN c.confidential THEN '' ELSE c.body END FROM issue_comments c WHERE c.id = e.part_id)
        WHEN e.part = 'line' THEN (SELECT l.body FROM pull_review_comments l WHERE l.id = e.part_id)
        WHEN e.part = 'review' THEN (SELECT v.body FROM pull_reviews v WHERE v.id = e.part_id)
        WHEN e.part = 'chat' THEN (SELECT m.body FROM chat_messages m WHERE m.id = e.part_id)
        WHEN e.event IN ('issue.opened', 'pull.opened', 'issue.edited', 'pull.edited') THEN i.body
        ELSE '' END,
      addr, tok, i.id, o.login, r.name, i.number::bigint, i.kind, CASE WHEN full_ THEN i.title ELSE '' END, i.confidential
    FROM email_queue e WHERE e.principal_id = q.principal_id AND e.issue_id = i.id ORDER BY e.seq;
    RETURN;
  END LOOP;
END $$;

-- Takes the next message due about a channel or direct conversation, as
-- hagane_email_take does an issue's. A channel's mail has the text when
-- its org's mail does (full); a direct conversation's, which no org owns,
-- never. A channel's name is where, as an issue's repo is.
CREATE FUNCTION hagane_email_take_chat(now_at timestamptz)
RETURNS TABLE (id uuid, reason text, event text, actor text, part_id uuid, text_ text, address text, token uuid,
  conversation_id uuid, kind text, name text, owner text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE q email_queue; v conversations; o orgs; addr text; tok uuid; full_ boolean;
BEGIN
  PERFORM hagane_worker_only();
  PERFORM pg_advisory_xact_lock(hashtext('hagane_email_take'));
  LOOP
    SELECT e.* INTO q FROM email_queue e WHERE e.due_at <= now_at AND e.conversation_id IS NOT NULL ORDER BY e.due_at, e.seq LIMIT 1;
    IF NOT FOUND THEN RETURN; END IF;
    SELECT x.* INTO v FROM conversations x WHERE x.id = q.conversation_id;
    SELECT x.* INTO o FROM orgs x WHERE x.id = v.org_id;
    addr := hagane_email_address(q.principal_id, v.org_id);
    IF addr = '' OR q.attempts >= 8
       OR NOT EXISTS (SELECT 1 FROM notifications n WHERE n.principal_id = q.principal_id AND n.conversation_id = v.id AND n.state = 'unread')
       OR NOT hagane_chat_reads_as(q.principal_id, v.id) THEN
      DELETE FROM email_queue e WHERE e.principal_id = q.principal_id AND e.conversation_id = v.id;
      CONTINUE;
    END IF;
    DELETE FROM email_queue e WHERE e.principal_id = q.principal_id AND e.conversation_id = v.id
      AND (NOT EXISTS (SELECT 1 FROM chat_messages m WHERE m.id = e.part_id AND m.deleted_at IS NULL)
        OR e.reason <> 'mention' AND EXISTS (SELECT 1 FROM conversation_members mb WHERE mb.conversation_id = v.id
          AND mb.principal_id = q.principal_id AND mb.muted));
    IF NOT EXISTS (SELECT 1 FROM email_queue e WHERE e.principal_id = q.principal_id AND e.conversation_id = v.id) THEN CONTINUE; END IF;
    UPDATE email_queue e SET attempts = q.attempts + 1, due_at = now_at + interval '5 minutes' * (1 << q.attempts)
    WHERE e.principal_id = q.principal_id AND e.conversation_id = v.id;
    INSERT INTO email_unsubscribes AS u (principal_id, conversation_id) VALUES (q.principal_id, v.id)
    ON CONFLICT ON CONSTRAINT email_unsubscribes_conversation_key DO UPDATE SET conversation_id = excluded.conversation_id
    RETURNING u.token INTO tok;
    full_ := v.kind = 'channel' AND o.email_content = 'full';
    RETURN QUERY SELECT e.id, e.reason, e.event, coalesce((SELECT a.login FROM principals a WHERE a.id = e.actor_id), ''), e.part_id,
      CASE WHEN full_ THEN (SELECT m.body FROM chat_messages m WHERE m.id = e.part_id) ELSE '' END,
      addr, tok, v.id, v.kind, v.name, coalesce(o.login, '')
    FROM email_queue e WHERE e.principal_id = q.principal_id AND e.conversation_id = v.id ORDER BY e.seq;
    RETURN;
  END LOOP;
END $$;

-- As 00107's, and a conversation's link mutes it.
CREATE OR REPLACE FUNCTION hagane_email_unsubscribe(tok uuid, ip text, ua text, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE u email_unsubscribes; p principals; was text;
BEGIN
  SELECT x.* INTO u FROM email_unsubscribes x WHERE x.token = tok;
  IF NOT FOUND THEN RETURN false; END IF;
  SELECT x.* INTO p FROM principals x WHERE x.id = u.principal_id AND x.deleted_at IS NULL;
  IF NOT FOUND THEN RETURN false; END IF;
  IF u.conversation_id IS NOT NULL THEN
    UPDATE conversation_members m SET muted = true WHERE m.conversation_id = u.conversation_id AND m.principal_id = p.id AND NOT m.muted;
    IF NOT FOUND THEN RETURN true; END IF;
    DELETE FROM email_queue e WHERE e.principal_id = p.id AND e.conversation_id = u.conversation_id AND e.reason <> 'mention';
    INSERT INTO audit_log (enterprise_id, at, event, operation, actor_id, actor_login, actor_kind, resource, source_ip, user_agent, detail)
    VALUES (p.enterprise_id, now_at, 'chat.conversation.muted', 'emailUnsubscribe', p.id, p.login, p.kind, 'conversation:' || u.conversation_id,
      coalesce(ip, ''), coalesce(ua, ''), jsonb_build_object('muted', true, 'via', 'email'));
    RETURN true;
  END IF;
  SELECT s.level INTO was FROM issue_subscriptions s WHERE s.principal_id = p.id AND s.issue_id = u.issue_id;
  IF was = 'muted' THEN RETURN true; END IF;
  INSERT INTO issue_subscriptions (principal_id, issue_id, level, at) VALUES (p.id, u.issue_id, 'muted', now_at)
  ON CONFLICT (principal_id, issue_id) DO UPDATE SET level = 'muted', at = excluded.at;
  DELETE FROM email_queue e WHERE e.principal_id = p.id AND e.issue_id = u.issue_id;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_id, actor_login, actor_kind, resource, source_ip, user_agent, detail)
  VALUES (p.enterprise_id, now_at, 'user.subscription.updated', 'emailUnsubscribe', p.id, p.login, p.kind, 'issue:' || u.issue_id,
    coalesce(ip, ''), coalesce(ua, ''), jsonb_build_object('level', 'muted', 'via', 'email'));
  RETURN true;
END $$;

-- Whom the request may mention in conversation c, as hagane_mentionable
-- does in a repo: principals and teams of its enterprise that read it.
CREATE FUNCTION hagane_chat_mentionable(c uuid, term text, lim int) RETURNS TABLE (login text, name text, kind text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH v AS (
    SELECT x.* FROM conversations x WHERE x.id = c AND x.enterprise_id = hagane_current_enterprise() AND hagane_chat_reads(c)
  ),
  f AS (SELECT lower(replace(replace(replace(term, '\', '\\'), '%', '\%'), '_', '\_')) AS t),
  cand AS MATERIALIZED (
    SELECT p.id, p.login, p.display_name, p.kind FROM v CROSS JOIN f
    JOIN principals p ON p.enterprise_id = v.enterprise_id AND p.deleted_at IS NULL
      AND (lower(p.login) LIKE f.t || '%' OR lower(p.display_name) LIKE f.t || '%' OR lower(p.display_name) LIKE '% ' || f.t || '%')
    ORDER BY lower(p.login) LIMIT 200
  )
  (SELECT cand.login, cand.display_name, cand.kind FROM cand CROSS JOIN v
   WHERE hagane_chat_reads_as(cand.id, v.id) ORDER BY lower(cand.login) LIMIT lim)
  UNION ALL
  (SELECT o.login || '/' || t.slug, t.name, 'team' FROM v CROSS JOIN f JOIN orgs o ON o.id = v.org_id
   JOIN teams t ON t.org_id = o.id AND t.deleted_at IS NULL
     AND (t.slug LIKE f.t || '%' OR lower(t.name) LIKE f.t || '%' OR lower(o.login) || '/' || t.slug LIKE f.t || '%')
   WHERE v.kind = 'channel' ORDER BY t.slug LIMIT lim)
$$;
-- +goose StatementEnd

CREATE TRIGGER chat_messages_notify_queue AFTER INSERT OR UPDATE OF body ON chat_messages
  FOR EACH ROW EXECUTE FUNCTION hagane_chat_notify_enqueue();
CREATE TRIGGER chat_notify_queue_wake AFTER INSERT ON chat_notify_queue
  FOR EACH STATEMENT EXECUTE FUNCTION hagane_wake('events');
CREATE TRIGGER chat_read_markers_notifications AFTER INSERT OR UPDATE OF pos ON chat_read_markers
  FOR EACH ROW EXECUTE FUNCTION hagane_chat_read_notifications();

REVOKE ALL ON FUNCTION hagane_chat_reads_as(uuid, uuid), hagane_chat_may_page(uuid), hagane_chat_notify_next(int),
  hagane_chat_notify_message(uuid, text[], text[], text, boolean, timestamptz), hagane_chat_mute(uuid, boolean),
  hagane_email_take_chat(timestamptz), hagane_chat_mentionable(uuid, text, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_chat_may_page(uuid), hagane_chat_notify_next(int),
  hagane_chat_notify_message(uuid, text[], text[], text, boolean, timestamptz), hagane_chat_mute(uuid, boolean),
  hagane_email_take_chat(timestamptz), hagane_chat_mentionable(uuid, text, int) TO hagane_app;

-- +goose Down
DROP TRIGGER chat_read_markers_notifications ON chat_read_markers;
DROP TRIGGER chat_notify_queue_wake ON chat_notify_queue;
DROP TRIGGER chat_messages_notify_queue ON chat_messages;
DROP FUNCTION hagane_chat_mentionable(uuid, text, int);
DROP FUNCTION hagane_email_take_chat(timestamptz);
DROP FUNCTION hagane_chat_mute(uuid, boolean);
DROP FUNCTION hagane_chat_read_notifications();
DROP FUNCTION hagane_chat_notify_message(uuid, text[], text[], text, boolean, timestamptz);
DROP FUNCTION hagane_chat_notify_next(int);
DROP FUNCTION hagane_chat_may_page(uuid);
DROP FUNCTION hagane_chat_reads_as(uuid, uuid);
DROP FUNCTION hagane_chat_notify_enqueue();
DELETE FROM namespaces WHERE kind = 'reserved' AND name IN ('here', 'channel');
DROP TABLE chat_notify_queue;
ALTER TABLE chat_user_settings DROP COLUMN email_delay;
ALTER TABLE conversation_members DROP COLUMN muted;

DELETE FROM email_unsubscribes WHERE conversation_id IS NOT NULL;
DELETE FROM email_queue WHERE conversation_id IS NOT NULL;
DELETE FROM notifications WHERE conversation_id IS NOT NULL OR part = 'chat';
UPDATE email_preferences SET reasons = array_remove(array_remove(reasons, 'direct'), 'channel');
UPDATE notifications SET reason = 'participating' WHERE reason IN ('direct', 'channel', 'here');

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_reason_rank(reason text) RETURNS int
LANGUAGE sql IMMUTABLE AS $$
  SELECT array_position(ARRAY['mention', 'team_mention', 'review_requested', 'assigned', 'author', 'participating', 'subscribed', 'watching'], reason)
$$;

CREATE OR REPLACE FUNCTION hagane_email_reasons(p uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT reasons FROM email_preferences WHERE principal_id = p),
    ARRAY['mention', 'team_mention', 'review_requested', 'assigned'])
$$;

CREATE OR REPLACE FUNCTION hagane_email_enqueue() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.state = 'unread' AND NEW.reason = ANY(hagane_email_reasons(NEW.principal_id))
     AND EXISTS (SELECT 1 FROM principals WHERE id = NEW.principal_id AND kind = 'user' AND deleted_at IS NULL) THEN
    INSERT INTO email_queue (principal_id, issue_id, reason, event, actor_id, part, part_id, due_at)
    VALUES (NEW.principal_id, NEW.issue_id, NEW.reason, NEW.event, NEW.actor_id, NEW.part, NEW.part_id, NEW.updated_at + interval '2 minutes');
  END IF;
  RETURN NEW;
END $$;

CREATE OR REPLACE FUNCTION hagane_email_read() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM email_queue WHERE principal_id = NEW.principal_id AND issue_id = NEW.issue_id;
  RETURN NULL;
END $$;

CREATE OR REPLACE FUNCTION hagane_email_take(now_at timestamptz)
RETURNS TABLE (id uuid, reason text, event text, actor text, part text, part_id uuid, text_ text, address text, token uuid,
  issue_id uuid, owner text, repo text, number bigint, kind text, title text, confidential boolean)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE q email_queue; i issues; r repos; o orgs; addr text; tok uuid; full_ boolean;
BEGIN
  PERFORM hagane_worker_only();
  PERFORM pg_advisory_xact_lock(hashtext('hagane_email_take'));
  LOOP
    SELECT e.* INTO q FROM email_queue e WHERE e.due_at <= now_at ORDER BY e.due_at, e.seq LIMIT 1;
    IF NOT FOUND THEN RETURN; END IF;
    SELECT x.* INTO i FROM issues x WHERE x.id = q.issue_id;
    SELECT x.* INTO r FROM repos x WHERE x.id = i.repo_id;
    SELECT x.* INTO o FROM orgs x WHERE x.id = r.org_id;
    addr := hagane_email_address(q.principal_id, o.id);
    IF addr = '' OR q.attempts >= 8
       OR NOT EXISTS (SELECT 1 FROM principals p WHERE p.id = q.principal_id AND p.deleted_at IS NULL)
       OR NOT EXISTS (SELECT 1 FROM notifications n WHERE n.principal_id = q.principal_id AND n.issue_id = i.id AND n.state = 'unread')
       OR EXISTS (SELECT 1 FROM issue_subscriptions s WHERE s.principal_id = q.principal_id AND s.issue_id = i.id AND s.level = 'muted')
       OR NOT hagane_reads_thread(q.principal_id, i.id, '', NULL) THEN
      DELETE FROM email_queue e WHERE e.principal_id = q.principal_id AND e.issue_id = i.id;
      CONTINUE;
    END IF;
    DELETE FROM email_queue e WHERE e.principal_id = q.principal_id AND e.issue_id = i.id
      AND (NOT hagane_reads_thread(q.principal_id, i.id, e.part, e.part_id)
        OR e.part = 'comment' AND NOT EXISTS (SELECT 1 FROM issue_comments c WHERE c.id = e.part_id AND c.deleted_at IS NULL)
        OR e.part = 'line' AND NOT EXISTS (SELECT 1 FROM pull_review_comments l WHERE l.id = e.part_id AND l.deleted_at IS NULL AND NOT l.pending)
        OR e.part = 'review' AND NOT EXISTS (SELECT 1 FROM pull_reviews v WHERE v.id = e.part_id AND v.state <> 'pending'));
    IF NOT EXISTS (SELECT 1 FROM email_queue e WHERE e.principal_id = q.principal_id AND e.issue_id = i.id) THEN CONTINUE; END IF;
    UPDATE email_queue e SET attempts = q.attempts + 1, due_at = now_at + interval '5 minutes' * (1 << q.attempts)
    WHERE e.principal_id = q.principal_id AND e.issue_id = i.id;
    INSERT INTO email_unsubscribes AS u (principal_id, issue_id) VALUES (q.principal_id, i.id)
    ON CONFLICT ON CONSTRAINT email_unsubscribes_principal_id_issue_id_key DO UPDATE SET issue_id = excluded.issue_id
    RETURNING u.token INTO tok;
    full_ := o.email_content = 'full' AND NOT i.confidential;
    RETURN QUERY SELECT e.id, e.reason, e.event, coalesce((SELECT a.login FROM principals a WHERE a.id = e.actor_id), ''), e.part, e.part_id,
      CASE WHEN NOT full_ THEN ''
        WHEN e.part = 'comment' THEN (SELECT CASE WHEN c.confidential THEN '' ELSE c.body END FROM issue_comments c WHERE c.id = e.part_id)
        WHEN e.part = 'line' THEN (SELECT l.body FROM pull_review_comments l WHERE l.id = e.part_id)
        WHEN e.part = 'review' THEN (SELECT v.body FROM pull_reviews v WHERE v.id = e.part_id)
        WHEN e.event IN ('issue.opened', 'pull.opened', 'issue.edited', 'pull.edited') THEN i.body
        ELSE '' END,
      addr, tok, i.id, o.login, r.name, i.number::bigint, i.kind, CASE WHEN full_ THEN i.title ELSE '' END, i.confidential
    FROM email_queue e WHERE e.principal_id = q.principal_id AND e.issue_id = i.id ORDER BY e.seq;
    RETURN;
  END LOOP;
END $$;

CREATE OR REPLACE FUNCTION hagane_email_unsubscribe(tok uuid, ip text, ua text, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE u email_unsubscribes; p principals; was text;
BEGIN
  SELECT x.* INTO u FROM email_unsubscribes x WHERE x.token = tok;
  IF NOT FOUND THEN RETURN false; END IF;
  SELECT x.* INTO p FROM principals x WHERE x.id = u.principal_id AND x.deleted_at IS NULL;
  IF NOT FOUND THEN RETURN false; END IF;
  SELECT s.level INTO was FROM issue_subscriptions s WHERE s.principal_id = p.id AND s.issue_id = u.issue_id;
  IF was = 'muted' THEN RETURN true; END IF;
  INSERT INTO issue_subscriptions (principal_id, issue_id, level, at) VALUES (p.id, u.issue_id, 'muted', now_at)
  ON CONFLICT (principal_id, issue_id) DO UPDATE SET level = 'muted', at = excluded.at;
  DELETE FROM email_queue e WHERE e.principal_id = p.id AND e.issue_id = u.issue_id;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_id, actor_login, actor_kind, resource, source_ip, user_agent, detail)
  VALUES (p.enterprise_id, now_at, 'user.subscription.updated', 'emailUnsubscribe', p.id, p.login, p.kind, 'issue:' || u.issue_id,
    coalesce(ip, ''), coalesce(ua, ''), jsonb_build_object('level', 'muted', 'via', 'email'));
  RETURN true;
END $$;
-- +goose StatementEnd

ALTER TABLE email_preferences DROP CONSTRAINT email_preferences_reasons_check;
ALTER TABLE email_preferences ADD CONSTRAINT email_preferences_reasons_check
  CHECK (reasons <@ ARRAY['mention', 'team_mention', 'review_requested', 'assigned', 'author', 'participating', 'subscribed', 'watching']);

DROP INDEX email_unsubscribes_conversation;
ALTER TABLE email_unsubscribes DROP CONSTRAINT email_unsubscribes_conversation_key;
ALTER TABLE email_unsubscribes DROP CONSTRAINT email_unsubscribes_subject;
ALTER TABLE email_unsubscribes DROP COLUMN conversation_id;
ALTER TABLE email_unsubscribes ALTER COLUMN issue_id SET NOT NULL;

DROP INDEX email_queue_conversation_fk;
DROP INDEX email_queue_conversation;
ALTER TABLE email_queue DROP CONSTRAINT email_queue_subject;
ALTER TABLE email_queue DROP COLUMN conversation_id;
ALTER TABLE email_queue ALTER COLUMN issue_id SET NOT NULL;

ALTER TABLE notifications DROP CONSTRAINT notifications_part_check;
ALTER TABLE notifications ADD CONSTRAINT notifications_part_check CHECK (part IN ('', 'comment', 'review', 'line'));
DROP INDEX notifications_inbox;
DROP INDEX notifications_conversation;
DROP INDEX notifications_conversation_key;
DROP INDEX notifications_issue_key;
ALTER TABLE notifications DROP CONSTRAINT notifications_pkey;
ALTER TABLE notifications DROP COLUMN subject;
ALTER TABLE notifications DROP CONSTRAINT notifications_subject;
ALTER TABLE notifications DROP COLUMN conversation_id;
ALTER TABLE notifications ALTER COLUMN issue_id SET NOT NULL;
ALTER TABLE notifications ADD PRIMARY KEY (principal_id, issue_id);
CREATE INDEX notifications_inbox ON notifications (principal_id, updated_at DESC, issue_id DESC);
