-- +goose Up
-- Chat, CH6 (docs/design/chat.md, Retention, legal hold and export): how
-- long an org keeps its channels' and its threads' messages, and how long
-- an enterprise keeps its direct conversations'; a worker that deletes
-- what has expired; legal holds that beat both; and a user's purge taking
-- their messages with it.
--
-- Keep forever is the default and is null. A number of days, 1 to 3650,
-- deletes messages (deleted ones included), their edits, their reactions
-- and their attachment links that many days after they were written;
-- unlinked attachments then expire as any do. A setting applies to what
-- exists already, at the worker's next round.
--
-- A legal hold on the enterprise, the org, the repo or anyone who is or was in
-- a conversation keeps the whole conversation: hagane_chat_conversation_held.

ALTER TABLE orgs ADD COLUMN chat_retention_channel_days int CHECK (chat_retention_channel_days BETWEEN 1 AND 3650),
  ADD COLUMN chat_retention_thread_days int CHECK (chat_retention_thread_days BETWEEN 1 AND 3650);
ALTER TABLE enterprises ADD COLUMN chat_retention_direct_days int CHECK (chat_retention_direct_days BETWEEN 1 AND 3650);

CREATE INDEX chat_messages_created ON chat_messages (conversation_id, created_at);
CREATE INDEX chat_messages_deleted ON chat_messages (conversation_id) WHERE deleted_at IS NOT NULL;

-- +goose StatementBegin
-- How many days conversation v's messages are kept, or null for ever: a
-- channel's and a thread's by their org's setting, a direct
-- conversation's by its enterprise's.
CREATE FUNCTION hagane_chat_retention_days(v conversations) RETURNS int
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE v.kind
    WHEN 'thread' THEN (SELECT o.chat_retention_thread_days FROM orgs o WHERE o.id = v.org_id)
    WHEN 'channel' THEN (SELECT o.chat_retention_channel_days FROM orgs o WHERE o.id = v.org_id)
    WHEN 'direct' THEN (SELECT e.chat_retention_direct_days FROM enterprises e WHERE e.id = v.enterprise_id)
  END
$$;

-- Whether an active legal hold keeps conversation c: one on its
-- enterprise, its org or its repo (hagane_hold_covers, which also follows
-- a repo transferred away from a held org), or on anyone who is or was of
-- it (00185's hagane_chat_people: its members, those who left, those
-- invited, its authors and those an agent wrote for), each through
-- hagane_principal_held, which also covers a held org's bots and agents.
-- Deleted messages count: their authors are still its authors.
CREATE FUNCTION hagane_chat_conversation_held(c uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM conversations v WHERE v.id = c
    AND (hagane_hold_covers(v.enterprise_id, v.org_id, v.repo_id)
      OR EXISTS (SELECT 1 FROM hagane_chat_people(c) p(pid) WHERE hagane_principal_held(p.pid))))
$$;

-- Sets org oid's chat retention for its owners (org.channels.admin):
-- null keeps for ever. Returns what it was, for the audit record.
CREATE FUNCTION hagane_set_org_chat_retention(oid uuid, channel_days int, thread_days int,
  OUT channel_was int, OUT thread_was int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF hagane_current_principal() IS NULL OR NOT 'org.channels.admin' = ANY(hagane_request_org_perms(oid)) THEN
    RAISE EXCEPTION 'only org.channels.admin sets an org''s chat retention' USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT o.chat_retention_channel_days, o.chat_retention_thread_days INTO channel_was, thread_was
  FROM orgs o WHERE o.id = oid AND o.deleted_at IS NULL FOR UPDATE;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such org' USING ERRCODE = 'no_data_found';
  END IF;
  UPDATE orgs SET chat_retention_channel_days = channel_days, chat_retention_thread_days = thread_days WHERE id = oid;
END $$;

-- Sets how long enterprise eid keeps direct conversations, for those who
-- set its retention (enterprise.retention.write). ok is false when the
-- caller may not; was is what it was.
CREATE FUNCTION hagane_set_enterprise_chat_retention(eid uuid, days int, OUT ok boolean, OUT was int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  ok := false;
  IF eid IS DISTINCT FROM hagane_current_enterprise()
     OR NOT 'enterprise.retention.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid)) THEN
    RETURN;
  END IF;
  SELECT e.chat_retention_direct_days INTO was FROM enterprises e WHERE e.id = eid FOR UPDATE;
  UPDATE enterprises SET chat_retention_direct_days = days WHERE id = eid;
  ok := true;
END $$;

-- For the expiry worker: deletes up to lim messages written before their
-- conversation's retention, deleted ones included, in conversations no
-- hold keeps. Their edits, reactions and attachment links go with them
-- (ON DELETE CASCADE), and an attachment nothing else links to is
-- unlinked, to expire as any does. Each enterprise is done under its hold
-- lock, so a hold placed meanwhile waits and then counts. Each
-- conversation's batch is audited by count. Also unlinks the attachments
-- of deleted messages no hold keeps any longer. Returns how many messages
-- it deleted.
CREATE FUNCTION hagane_chat_expire(at timestamptz, lim int) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE eid uuid; total bigint := 0; n bigint;
BEGIN
  PERFORM hagane_worker_only();
  FOR eid IN SELECT e.id FROM enterprises e ORDER BY e.id LOOP
    EXIT WHEN total >= lim;
    IF NOT EXISTS (SELECT 1 FROM conversations v WHERE v.enterprise_id = eid) THEN
      CONTINUE;
    END IF;
    PERFORM hagane_hold_lock(eid);
    WITH conv AS MATERIALIZED (
      SELECT v.id, v.kind, v.org_id, v.repo_id, d.days, at - make_interval(days => d.days) AS before
      FROM conversations v CROSS JOIN LATERAL (SELECT hagane_chat_retention_days(v) AS days) d
      WHERE v.enterprise_id = eid AND d.days IS NOT NULL
        AND EXISTS (SELECT 1 FROM chat_messages m WHERE m.conversation_id = v.id AND m.created_at < at - make_interval(days => d.days))
        AND NOT hagane_chat_conversation_held(v.id)),
    due AS (
      SELECT m.id FROM chat_messages m JOIN conv ON conv.id = m.conversation_id
      WHERE m.created_at < conv.before
      ORDER BY m.created_at LIMIT lim - total FOR UPDATE OF m SKIP LOCKED),
    gone AS (DELETE FROM chat_messages m USING due WHERE m.id = due.id RETURNING m.conversation_id, m.deleted_at IS NOT NULL AS was_deleted),
    counts AS (SELECT g.conversation_id, count(*) AS n, count(*) FILTER (WHERE g.was_deleted) AS deleted FROM gone g GROUP BY g.conversation_id),
    logged AS (
      INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_login, actor_kind, resource, detail)
      SELECT eid, conv.org_id, at, 'chat.expired', 'retention', 'hagane', 'system', 'conversation:' || conv.id,
        jsonb_build_object('conversation_id', conv.id, 'kind', conv.kind, 'repo_id', conv.repo_id, 'messages', c.n,
          'deleted_messages', c.deleted, 'retention_days', conv.days, 'before', conv.before)
      FROM counts c JOIN conv ON conv.id = c.conversation_id
      RETURNING 1)
    SELECT coalesce(sum(c.n), 0) INTO n FROM counts c;
    total := total + n;
    -- A deleted message's attachments stay linked only while a hold keeps
    -- its conversation; once released, they expire as any unlinked one.
    DELETE FROM attachment_links l USING chat_messages m, conversations v
    WHERE l.chat_message_id = m.id AND m.deleted_at IS NOT NULL AND v.id = m.conversation_id AND v.enterprise_id = eid
      AND NOT hagane_chat_conversation_held(v.id);
  END LOOP;
  RETURN total;
END $$;

-- Deleting a message unlinks its attachments, which then expire as any
-- unlinked one does, unless a hold keeps its conversation: then they stay
-- linked, hidden with the message, until the hold is released (and the
-- expiry worker unlinks them) or retention deletes the message.
CREATE OR REPLACE FUNCTION hagane_chat_unlink_deleted() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_chat_conversation_held(NEW.conversation_id) THEN
    DELETE FROM attachment_links WHERE chat_message_id = NEW.id;
  END IF;
  RETURN NULL;
END $$;

-- 00024's, which now also removes the principal's chat messages (with
-- their edits, reactions and attachment links) and reactions, except in
-- conversations a legal hold keeps, and their read markers and chat
-- settings. The principal itself isn't held, or it wouldn't be purged.
CREATE OR REPLACE FUNCTION hagane_purge_principal(pid uuid, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  p principals;
  messages bigint;
  kept bigint;
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN false;
  END IF;
  SELECT * INTO p FROM principals WHERE id = pid AND deleted_at IS NOT NULL AND purged_at IS NULL FOR UPDATE;
  IF NOT FOUND THEN
    RETURN false;
  END IF;
  DELETE FROM credentials WHERE principal_id = pid;
  DELETE FROM external_identities WHERE principal_id = pid;
  DELETE FROM scim_users WHERE principal_id = pid;
  DELETE FROM idp_group_members WHERE principal_id = pid;
  DELETE FROM team_members WHERE principal_id = pid;
  DELETE FROM org_members WHERE principal_id = pid;
  DELETE FROM enterprise_members WHERE principal_id = pid;
  DELETE FROM repo_grants WHERE principal_id = pid;
  DELETE FROM idempotency_keys WHERE principal_id = pid;
  DELETE FROM chat_messages m WHERE m.author_id = pid AND NOT hagane_chat_conversation_held(m.conversation_id);
  GET DIAGNOSTICS messages = ROW_COUNT;
  SELECT count(*) INTO kept FROM chat_messages m WHERE m.author_id = pid;
  DELETE FROM chat_reactions x USING chat_messages m
  WHERE x.principal_id = pid AND m.id = x.message_id AND NOT hagane_chat_conversation_held(m.conversation_id);
  DELETE FROM chat_read_markers WHERE principal_id = pid;
  DELETE FROM chat_user_settings WHERE principal_id = pid;
  UPDATE principals SET login = 'deleted-' || id, display_name = '', description = '', spiffe_id = NULL,
    gitdb_id = NULL, gitdb_issuer = NULL, purged_at = at
  WHERE id = pid;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
  VALUES (p.enterprise_id, at, 'principal.purged', 'retention', 'hagane', 'system', 'principal:' || pid,
    jsonb_build_object('kind', p.kind, 'deleted_at', p.deleted_at, 'gitdb_id', p.gitdb_id,
      'chat_messages', messages, 'chat_messages_held', kept));
  RETURN true;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_chat_retention_days(conversations), hagane_chat_conversation_held(uuid),
  hagane_set_org_chat_retention(uuid, int, int), hagane_set_enterprise_chat_retention(uuid, int),
  hagane_chat_expire(timestamptz, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_set_org_chat_retention(uuid, int, int), hagane_set_enterprise_chat_retention(uuid, int),
  hagane_chat_expire(timestamptz, int) TO hagane_app;

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_purge_principal(pid uuid, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  p principals;
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN false;
  END IF;
  SELECT * INTO p FROM principals WHERE id = pid AND deleted_at IS NOT NULL AND purged_at IS NULL FOR UPDATE;
  IF NOT FOUND THEN
    RETURN false;
  END IF;
  DELETE FROM credentials WHERE principal_id = pid;
  DELETE FROM external_identities WHERE principal_id = pid;
  DELETE FROM scim_users WHERE principal_id = pid;
  DELETE FROM idp_group_members WHERE principal_id = pid;
  DELETE FROM team_members WHERE principal_id = pid;
  DELETE FROM org_members WHERE principal_id = pid;
  DELETE FROM enterprise_members WHERE principal_id = pid;
  DELETE FROM repo_grants WHERE principal_id = pid;
  DELETE FROM idempotency_keys WHERE principal_id = pid;
  UPDATE principals SET login = 'deleted-' || id, display_name = '', description = '', spiffe_id = NULL,
    gitdb_id = NULL, gitdb_issuer = NULL, purged_at = at
  WHERE id = pid;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
  VALUES (p.enterprise_id, at, 'principal.purged', 'retention', 'hagane', 'system', 'principal:' || pid,
    jsonb_build_object('kind', p.kind, 'deleted_at', p.deleted_at, 'gitdb_id', p.gitdb_id));
  RETURN true;
END $$;

CREATE OR REPLACE FUNCTION hagane_chat_unlink_deleted() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM attachment_links WHERE chat_message_id = NEW.id;
  RETURN NULL;
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_chat_expire(timestamptz, int), hagane_set_enterprise_chat_retention(uuid, int),
  hagane_set_org_chat_retention(uuid, int, int), hagane_chat_conversation_held(uuid), hagane_chat_retention_days(conversations);
DROP INDEX chat_messages_deleted, chat_messages_created;
ALTER TABLE enterprises DROP COLUMN chat_retention_direct_days;
ALTER TABLE orgs DROP COLUMN chat_retention_channel_days, DROP COLUMN chat_retention_thread_days;
