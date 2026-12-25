-- +goose Up
-- Chat, CH1 (docs/design/chat.md): conversations and their messages, with
-- edits kept, reactions and read markers. CH1 makes only threads: one per
-- issue or pull request, whose id is the issue's, so a thread exists as
-- soon as its issue does and nothing is written to read one. Channels
-- (CH2), direct conversations (CH3) and agent tasks' threads (CH5) use the
-- same tables.
--
-- Who reads a conversation is decided when it is read, by
-- hagane_chat_reads: for a thread, whoever reads its issue (confidential
-- ones included), in an org whose chat is on. Writes go through the
-- hagane_chat_* functions, which check the same and number the messages.
-- Every change sends NOTIFY hagane_chat with the conversation, which wakes
-- the streams and sockets following it.

-- An org's owners can turn chat off (decided 2026-12-25): its threads are
-- hidden and take no messages; nothing is deleted.
ALTER TABLE orgs ADD COLUMN chat_enabled boolean NOT NULL DEFAULT true;

CREATE TABLE conversations (
  id            uuid PRIMARY KEY,
  kind          text NOT NULL CHECK (kind IN ('thread', 'channel', 'direct')),
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  org_id        uuid REFERENCES orgs ON DELETE CASCADE,
  repo_id       uuid REFERENCES repos ON DELETE CASCADE,
  issue_id      uuid UNIQUE REFERENCES issues ON DELETE CASCADE,
  agent_task_id uuid UNIQUE REFERENCES agent_tasks ON DELETE CASCADE,
  team_id       uuid REFERENCES teams ON DELETE CASCADE,
  name          text NOT NULL DEFAULT '' CHECK (length(name) <= 80),
  topic         text NOT NULL DEFAULT '' CHECK (length(topic) <= 250),
  private       boolean NOT NULL DEFAULT false,
  -- The last message's pos: the next is one more.
  last_pos      bigint NOT NULL DEFAULT 0,
  created_at    timestamptz NOT NULL,
  archived_at   timestamptz,
  -- A thread is its issue's, and has its id.
  CHECK (kind <> 'thread' OR (issue_id IS NOT NULL AND id = issue_id AND repo_id IS NOT NULL AND org_id IS NOT NULL))
);

-- Every change to a message takes the next number, so a follower asks for
-- what changed after the last it saw. Changes to one conversation hold its
-- row's lock while they number, so its numbers commit in order: a follower
-- keeps one cursor per conversation.
CREATE SEQUENCE chat_seq;

CREATE TABLE chat_messages (
  id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  conversation_id uuid NOT NULL REFERENCES conversations ON DELETE CASCADE,
  author_id       uuid REFERENCES principals ON DELETE SET NULL,
  on_behalf_of    uuid REFERENCES principals ON DELETE SET NULL,
  body            text NOT NULL CHECK (length(body) BETWEEN 1 AND 16384),
  reply_to        uuid REFERENCES chat_messages ON DELETE SET NULL,
  pos             bigint NOT NULL,
  seq             bigint NOT NULL DEFAULT nextval('chat_seq'),
  created_at      timestamptz NOT NULL,
  edited_at       timestamptz,
  deleted_at      timestamptz,
  deleted_by      uuid REFERENCES principals ON DELETE SET NULL,
  UNIQUE (conversation_id, pos)
);
CREATE INDEX chat_messages_seq ON chat_messages (conversation_id, seq);
CREATE INDEX chat_messages_author ON chat_messages (author_id);

-- What a message said before each edit; readers see it, as GitHub shows a
-- comment's edits. A deleted message's history is hidden with it.
CREATE TABLE chat_message_edits (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  message_id uuid NOT NULL REFERENCES chat_messages ON DELETE CASCADE,
  body       text NOT NULL,
  -- When this text was replaced.
  replaced_at timestamptz NOT NULL
);
CREATE INDEX chat_message_edits_message ON chat_message_edits (message_id, replaced_at);

CREATE TABLE chat_reactions (
  message_id   uuid NOT NULL REFERENCES chat_messages ON DELETE CASCADE,
  principal_id uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  content      text NOT NULL CHECK (content IN ('+1', '-1', 'laugh', 'hooray', 'confused', 'heart', 'rocket', 'eyes')),
  created_at   timestamptz NOT NULL,
  PRIMARY KEY (message_id, principal_id, content)
);

-- How far each person has read a conversation. Only its owner sees it.
CREATE TABLE chat_read_markers (
  conversation_id uuid NOT NULL REFERENCES conversations ON DELETE CASCADE,
  principal_id    uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  pos             bigint NOT NULL DEFAULT 0,
  updated_at      timestamptz NOT NULL,
  PRIMARY KEY (conversation_id, principal_id)
);

-- Each person's own chat settings (your settings page): what CH1 needs.
-- Where notifications go is CH4's, and who may message you CH3's.
CREATE TABLE chat_user_settings (
  principal_id  uuid PRIMARY KEY REFERENCES principals ON DELETE CASCADE,
  enter_sends   boolean NOT NULL DEFAULT true,
  inline_images boolean NOT NULL DEFAULT true,
  -- Hides chat from your screens; threads stay readable on their issues.
  chat_off      boolean NOT NULL DEFAULT false,
  updated_at    timestamptz NOT NULL
);

-- +goose StatementBegin
-- Whether org oid's chat is on.
CREATE FUNCTION hagane_chat_on(oid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT o.chat_enabled FROM orgs o WHERE o.id = oid AND o.deleted_at IS NULL), false)
$$;

-- Whether the request reads issue iid's thread: it reads the issue (an
-- issue's or a pull request's permission, and a confidential one's), in an
-- org whose chat is on. A thread needn't have a row yet.
CREATE FUNCTION hagane_chat_reads_issue(iid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM issues i JOIN repos r ON r.id = i.repo_id AND r.deleted_at IS NULL
    WHERE i.id = iid AND i.deleted_at IS NULL AND hagane_reads_kind(hagane_request_repo_perms(i.repo_id), i.kind)
      AND hagane_sees_issue(i.id) AND hagane_chat_on(r.org_id))
$$;

-- Whether the request reads conversation c; an issue's id names its
-- thread before anyone writes in it. CH2 and CH3 add channels and direct
-- conversations here.
CREATE FUNCTION hagane_chat_reads(c uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE coalesce((SELECT v.kind FROM conversations v WHERE v.id = c), 'thread')
    WHEN 'thread' THEN hagane_chat_reads_issue(c)
    ELSE false END
$$;

-- What the request may do in issue iid's thread: '' (nothing), 'write'
-- (post, and edit or delete its own), or 'triage' (also delete others',
-- and write in a locked one). Writing is commenting's permission.
CREATE FUNCTION hagane_chat_thread_access(iid uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE
    WHEN NOT hagane_chat_reads_issue(iid) OR hagane_current_principal() IS NULL THEN ''
    WHEN 'repo.issues.triage' = ANY(p.perms) THEN 'triage'
    WHEN i.locked_at IS NULL AND ('repo.issues.create' = ANY(p.perms) OR (i.kind = 'pull' AND 'repo.pulls.create' = ANY(p.perms))) THEN 'write'
    ELSE '' END
  FROM issues i, LATERAL (SELECT hagane_request_repo_perms(i.repo_id) AS perms) p
  WHERE i.id = iid
$$;

-- Posts a message in issue iid's thread as the request's principal, making
-- the thread's row on the first. reply must be a message of the same
-- thread. Returns the message, or raises: 42501 when the caller may not,
-- 22023 for a bad reply.
CREATE FUNCTION hagane_chat_post(iid uuid, body_ text, reply uuid, at timestamptz) RETURNS chat_messages
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me principals; i issues; r repos; n bigint; m chat_messages;
BEGIN
  IF hagane_chat_thread_access(iid) = '' THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  SELECT * INTO me FROM principals WHERE id = hagane_current_principal();
  SELECT * INTO i FROM issues WHERE id = iid;
  SELECT * INTO r FROM repos WHERE id = i.repo_id;
  INSERT INTO conversations (id, kind, enterprise_id, org_id, repo_id, issue_id, created_at)
  VALUES (iid, 'thread', r.enterprise_id, r.org_id, r.id, iid, at)
  ON CONFLICT (id) DO NOTHING;
  IF reply IS NOT NULL AND NOT EXISTS (SELECT 1 FROM chat_messages x WHERE x.id = reply AND x.conversation_id = iid) THEN
    RAISE EXCEPTION 'reply_to is not a message of this thread' USING ERRCODE = '22023';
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

-- Whether the request may change message m: its own (as its author, or
-- the human an agent author acted for) while it may write, or anyone's
-- with triage for deletes (edit false).
CREATE FUNCTION hagane_chat_may_change(m chat_messages, edit boolean) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT m.deleted_at IS NULL AND CASE hagane_chat_thread_access((SELECT v.issue_id FROM conversations v WHERE v.id = m.conversation_id))
    WHEN 'triage' THEN edit = false OR m.author_id = hagane_current_principal() OR m.on_behalf_of = hagane_current_principal()
    WHEN 'write' THEN m.author_id = hagane_current_principal() OR m.on_behalf_of = hagane_current_principal()
    ELSE false END
$$;

-- Edits message mid, keeping what it said. Raises 42501 when the caller
-- may not; an unchanged body changes nothing.
CREATE FUNCTION hagane_chat_edit(mid uuid, body_ text, at timestamptz) RETURNS chat_messages
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE m chat_messages;
BEGIN
  -- The conversation's lock first: its changes number in commit order.
  PERFORM 1 FROM conversations v WHERE v.id = (SELECT x.conversation_id FROM chat_messages x WHERE x.id = mid) FOR UPDATE;
  SELECT * INTO m FROM chat_messages WHERE id = mid FOR UPDATE;
  IF m.id IS NULL OR NOT hagane_chat_may_change(m, true) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  IF m.body = body_ THEN
    RETURN m;
  END IF;
  INSERT INTO chat_message_edits (message_id, body, replaced_at) VALUES (m.id, m.body, at);
  UPDATE chat_messages SET body = body_, edited_at = at, seq = nextval('chat_seq') WHERE id = mid RETURNING * INTO m;
  RETURN m;
END $$;

-- Deletes message mid: its text is hidden from readers at once, and kept
-- for legal hold and retention (CH6). Raises 42501 when the caller may not.
CREATE FUNCTION hagane_chat_delete(mid uuid, at timestamptz) RETURNS chat_messages
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE m chat_messages;
BEGIN
  -- The conversation's lock first: its changes number in commit order.
  PERFORM 1 FROM conversations v WHERE v.id = (SELECT x.conversation_id FROM chat_messages x WHERE x.id = mid) FOR UPDATE;
  SELECT * INTO m FROM chat_messages WHERE id = mid FOR UPDATE;
  IF m.id IS NULL OR NOT hagane_chat_may_change(m, false) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  UPDATE chat_messages SET deleted_at = at, deleted_by = hagane_current_principal(), seq = nextval('chat_seq')
  WHERE id = mid RETURNING * INTO m;
  DELETE FROM chat_reactions WHERE message_id = mid;
  RETURN m;
END $$;

-- Adds (on) or takes away the request's reaction to message mid. Raises
-- 42501 when it may not write in the thread, or the message is deleted.
CREATE FUNCTION hagane_chat_react(mid uuid, content_ text, on_ boolean, at timestamptz) RETURNS chat_messages
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE m chat_messages; me uuid := hagane_current_principal();
BEGIN
  -- The conversation's lock first: its changes number in commit order.
  PERFORM 1 FROM conversations v WHERE v.id = (SELECT x.conversation_id FROM chat_messages x WHERE x.id = mid) FOR UPDATE;
  SELECT * INTO m FROM chat_messages WHERE id = mid FOR UPDATE;
  IF m.id IS NULL OR m.deleted_at IS NOT NULL
     OR hagane_chat_thread_access((SELECT v.issue_id FROM conversations v WHERE v.id = m.conversation_id)) = '' THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  IF on_ THEN
    INSERT INTO chat_reactions (message_id, principal_id, content, created_at) VALUES (mid, me, content_, at) ON CONFLICT DO NOTHING;
  ELSE
    DELETE FROM chat_reactions WHERE message_id = mid AND principal_id = me AND content = content_;
  END IF;
  -- Followers hear of it as a change to the message.
  UPDATE chat_messages SET seq = nextval('chat_seq') WHERE id = mid RETURNING * INTO m;
  RETURN m;
END $$;

-- Moves the request's read marker in conversation c forward to pos (never
-- back, and never past the last message). Raises 42501 when it can't read c.
CREATE FUNCTION hagane_chat_mark_read(c uuid, pos_ bigint, at timestamptz) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE last bigint; got bigint; me uuid := hagane_current_principal();
BEGIN
  IF me IS NULL OR NOT hagane_chat_reads(c) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  SELECT v.last_pos INTO last FROM conversations v WHERE v.id = c;
  INSERT INTO chat_read_markers (conversation_id, principal_id, pos, updated_at) VALUES (c, me, least(pos_, last), at)
  ON CONFLICT (conversation_id, principal_id) DO UPDATE
    SET pos = greatest(chat_read_markers.pos, least(pos_, last)), updated_at = at
  RETURNING pos INTO got;
  RETURN got;
END $$;

-- What org oid's chat is, for its owners to see and change; it returns
-- what it was.
CREATE FUNCTION hagane_set_org_chat(oid uuid, enabled boolean) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); was boolean;
BEGIN
  IF me IS NULL OR NOT 'org.channels.admin' = ANY(hagane_request_org_perms(oid)) THEN
    RAISE EXCEPTION 'only org.channels.admin turns an org''s chat on or off' USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT chat_enabled INTO was FROM orgs WHERE id = oid AND deleted_at IS NULL FOR UPDATE;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such org' USING ERRCODE = 'no_data_found';
  END IF;
  UPDATE orgs SET chat_enabled = enabled WHERE id = oid;
  RETURN was;
END $$;

-- Wakes whoever follows the conversation a message or marker belongs to.
CREATE FUNCTION hagane_chat_notify() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  PERFORM pg_notify('hagane_chat', NEW.conversation_id::text);
  RETURN NULL;
END $$;
-- +goose StatementEnd

CREATE TRIGGER chat_messages_notify AFTER INSERT OR UPDATE ON chat_messages FOR EACH ROW EXECUTE FUNCTION hagane_chat_notify();
CREATE TRIGGER chat_read_markers_notify AFTER INSERT OR UPDATE ON chat_read_markers FOR EACH ROW EXECUTE FUNCTION hagane_chat_notify();

-- Reads, under row security. Writes only through the functions above.
ALTER TABLE conversations ENABLE ROW LEVEL SECURITY;
ALTER TABLE chat_messages ENABLE ROW LEVEL SECURITY;
ALTER TABLE chat_message_edits ENABLE ROW LEVEL SECURITY;
ALTER TABLE chat_reactions ENABLE ROW LEVEL SECURITY;
ALTER TABLE chat_read_markers ENABLE ROW LEVEL SECURITY;
ALTER TABLE chat_user_settings ENABLE ROW LEVEL SECURITY;
CREATE POLICY conversations_read ON conversations FOR SELECT TO hagane_app USING (hagane_chat_reads(id));
CREATE POLICY chat_messages_read ON chat_messages FOR SELECT TO hagane_app USING (hagane_chat_reads(conversation_id));
CREATE POLICY chat_message_edits_read ON chat_message_edits FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM chat_messages m WHERE m.id = message_id AND m.deleted_at IS NULL));
CREATE POLICY chat_reactions_read ON chat_reactions FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM chat_messages m WHERE m.id = message_id));
CREATE POLICY chat_read_markers_own ON chat_read_markers FOR SELECT TO hagane_app
  USING (principal_id = hagane_current_principal() AND hagane_chat_reads(conversation_id));
CREATE POLICY chat_user_settings_own ON chat_user_settings FOR ALL TO hagane_app
  USING (principal_id = hagane_current_principal()) WITH CHECK (principal_id = hagane_current_principal());
GRANT SELECT ON conversations, chat_messages, chat_message_edits, chat_reactions, chat_read_markers TO hagane_app;
GRANT SELECT, INSERT, UPDATE ON chat_user_settings TO hagane_app;

-- A chat message can link attachments, as a comment can: whoever reads the
-- message reads them (docs/design/chat.md, Attachments). A thread's
-- attachments are its issue's repo's, so the link names the issue too.
ALTER TABLE attachment_links ADD COLUMN chat_message_id uuid REFERENCES chat_messages ON DELETE CASCADE;
ALTER TABLE attachment_links DROP CONSTRAINT attachment_links_check,
  ADD CONSTRAINT attachment_links_check CHECK (num_nonnulls(comment_id, review_id, line_id, chat_message_id) <= 1);
DROP INDEX attachment_links_one;
CREATE UNIQUE INDEX attachment_links_one ON attachment_links
  (attachment_id, issue_id, coalesce(comment_id, review_id, line_id, chat_message_id, '00000000-0000-0000-0000-000000000000'));
CREATE INDEX attachment_links_chat ON attachment_links (chat_message_id) WHERE chat_message_id IS NOT NULL;
DROP POLICY attachment_links_read ON attachment_links;
CREATE POLICY attachment_links_read ON attachment_links FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.deleted_at IS NULL
      AND hagane_reads_kind(hagane_request_repo_perms(i.repo_id), i.kind))
    AND (comment_id IS NULL OR EXISTS (SELECT 1 FROM issue_comments c WHERE c.id = comment_id AND c.deleted_at IS NULL))
    AND (review_id IS NULL OR EXISTS (SELECT 1 FROM pull_reviews v WHERE v.id = review_id))
    AND (line_id IS NULL OR EXISTS (SELECT 1 FROM pull_review_comments l WHERE l.id = line_id AND l.deleted_at IS NULL))
    AND (chat_message_id IS NULL OR EXISTS (SELECT 1 FROM chat_messages m WHERE m.id = chat_message_id AND m.deleted_at IS NULL)));

-- +goose StatementBegin
-- Records which attachments chat message mid, just written by the caller,
-- links to, as hagane_set_attachments does for comments: named are all it
-- names, and seen those of them the caller can read.
CREATE FUNCTION hagane_set_chat_attachments(mid uuid, named uuid[], seen uuid[]) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE m chat_messages; v conversations;
BEGIN
  SELECT * INTO m FROM chat_messages WHERE id = mid;
  SELECT * INTO v FROM conversations WHERE id = m.conversation_id;
  IF m.id IS NULL OR v.kind <> 'thread' OR NOT hagane_chat_may_change(m, true) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  DELETE FROM attachment_links x WHERE x.chat_message_id = mid AND NOT x.attachment_id = ANY(named);
  INSERT INTO attachment_links (attachment_id, issue_id, chat_message_id)
  SELECT a.id, v.issue_id, mid FROM attachments a WHERE a.id = ANY(named) AND a.id = ANY(seen) AND a.repo_id = v.repo_id
  ON CONFLICT DO NOTHING;
  UPDATE attachments a SET unlinked_at = NULL
  WHERE a.id = ANY(named) AND a.unlinked_at IS NOT NULL AND EXISTS (SELECT 1 FROM attachment_links l WHERE l.attachment_id = a.id);
END $$;

-- Deleting a message unlinks its attachments, which then expire as any
-- unlinked one does, unless a hold keeps them.
CREATE FUNCTION hagane_chat_unlink_deleted() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM attachment_links WHERE chat_message_id = NEW.id;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER chat_messages_deleted AFTER UPDATE OF deleted_at ON chat_messages FOR EACH ROW
  WHEN (OLD.deleted_at IS NULL AND NEW.deleted_at IS NOT NULL) EXECUTE FUNCTION hagane_chat_unlink_deleted();

REVOKE ALL ON FUNCTION hagane_chat_on(uuid), hagane_chat_reads_issue(uuid), hagane_chat_reads(uuid), hagane_chat_thread_access(uuid),
  hagane_chat_post(uuid, text, uuid, timestamptz), hagane_chat_may_change(chat_messages, boolean), hagane_chat_edit(uuid, text, timestamptz),
  hagane_chat_delete(uuid, timestamptz), hagane_chat_react(uuid, text, boolean, timestamptz), hagane_chat_mark_read(uuid, bigint, timestamptz),
  hagane_set_org_chat(uuid, boolean), hagane_set_chat_attachments(uuid, uuid[], uuid[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_chat_on(uuid), hagane_chat_reads_issue(uuid), hagane_chat_reads(uuid), hagane_chat_thread_access(uuid),
  hagane_chat_post(uuid, text, uuid, timestamptz), hagane_chat_edit(uuid, text, timestamptz),
  hagane_chat_delete(uuid, timestamptz), hagane_chat_react(uuid, text, boolean, timestamptz), hagane_chat_mark_read(uuid, bigint, timestamptz),
  hagane_set_org_chat(uuid, boolean), hagane_set_chat_attachments(uuid, uuid[], uuid[]) TO hagane_app;

-- +goose Down
DROP TRIGGER chat_messages_deleted ON chat_messages;
DROP FUNCTION hagane_chat_unlink_deleted();
DROP FUNCTION hagane_set_chat_attachments(uuid, uuid[], uuid[]);
DROP POLICY attachment_links_read ON attachment_links;
CREATE POLICY attachment_links_read ON attachment_links FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.deleted_at IS NULL
      AND hagane_reads_kind(hagane_request_repo_perms(i.repo_id), i.kind))
    AND (comment_id IS NULL OR EXISTS (SELECT 1 FROM issue_comments c WHERE c.id = comment_id AND c.deleted_at IS NULL))
    AND (review_id IS NULL OR EXISTS (SELECT 1 FROM pull_reviews v WHERE v.id = review_id))
    AND (line_id IS NULL OR EXISTS (SELECT 1 FROM pull_review_comments l WHERE l.id = line_id AND l.deleted_at IS NULL)));
DELETE FROM attachment_links WHERE chat_message_id IS NOT NULL;
DROP INDEX attachment_links_chat;
DROP INDEX attachment_links_one;
ALTER TABLE attachment_links DROP CONSTRAINT attachment_links_check;
ALTER TABLE attachment_links DROP COLUMN chat_message_id;
ALTER TABLE attachment_links ADD CONSTRAINT attachment_links_check CHECK (num_nonnulls(comment_id, review_id, line_id) <= 1);
CREATE UNIQUE INDEX attachment_links_one ON attachment_links
  (attachment_id, issue_id, coalesce(comment_id, review_id, line_id, '00000000-0000-0000-0000-000000000000'));
DROP TABLE chat_user_settings, chat_read_markers, chat_reactions, chat_message_edits, chat_messages, conversations;
DROP SEQUENCE chat_seq;
DROP FUNCTION hagane_chat_notify(), hagane_set_org_chat(uuid, boolean), hagane_chat_mark_read(uuid, bigint, timestamptz),
  hagane_chat_react(uuid, text, boolean, timestamptz), hagane_chat_delete(uuid, timestamptz), hagane_chat_edit(uuid, text, timestamptz),
  hagane_chat_may_change(chat_messages, boolean), hagane_chat_post(uuid, text, uuid, timestamptz), hagane_chat_thread_access(uuid),
  hagane_chat_reads(uuid), hagane_chat_reads_issue(uuid), hagane_chat_on(uuid);
ALTER TABLE orgs DROP COLUMN chat_enabled;
