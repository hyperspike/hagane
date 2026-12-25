-- +goose Up
-- Chat, CH2 (docs/design/chat.md): conversations of every kind, not only
-- threads, and the org's and teams' channels.
--
-- The generic part, which direct conversations (CH3) reuse: a
-- conversation's members and their role, invitations to one, and
-- hagane_chat_reads, hagane_chat_access and hagane_chat_manages deciding
-- by kind. The hagane_chat_* writes of 00169 now take any conversation's
-- id (a thread's is its issue's), check hagane_chat_access, and still
-- take the conversation's row lock before they number.
--
-- Channels: an open one is read by the org's members (a team's, by the
-- team's, nested teams included); a private one by its members only. The
-- org's owners manage every channel, archiving or deleting a private one
-- without reading it. An archived channel is read, not written. A channel
-- whose org's chat is off can't be read. Agents aren't in channels until
-- CH5; repo collaborators outside the org never are.

ALTER TABLE conversations ADD COLUMN deleted_at timestamptz,
  ADD COLUMN deleted_by uuid REFERENCES principals ON DELETE SET NULL,
  ADD COLUMN created_by uuid REFERENCES principals ON DELETE SET NULL,
  ADD CONSTRAINT conversations_channel CHECK (kind <> 'channel' OR (org_id IS NOT NULL AND name ~ '^[a-z0-9][a-z0-9_-]{0,79}$'));
-- A channel's name is the org's: one live channel by a name.
CREATE UNIQUE INDEX conversations_channel_name ON conversations (org_id, name) WHERE kind = 'channel' AND deleted_at IS NULL;
CREATE INDEX conversations_team ON conversations (team_id) WHERE team_id IS NOT NULL;

-- A channel's or a direct conversation's people. A thread has none: its
-- readers are its issue's. For an open channel, membership is whom it is
-- listed for and who joined; reading it needs none.
CREATE TABLE conversation_members (
  conversation_id uuid NOT NULL REFERENCES conversations ON DELETE CASCADE,
  principal_id    uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  role            text NOT NULL DEFAULT 'member' CHECK (role IN ('member', 'admin')),
  joined_at       timestamptz NOT NULL,
  -- Who added them; themselves when they joined or accepted.
  added_by        uuid REFERENCES principals ON DELETE SET NULL,
  PRIMARY KEY (conversation_id, principal_id)
);
CREATE INDEX conversation_members_principal ON conversation_members (principal_id);

-- Invitations to a conversation (a private channel's, and CH3's direct
-- ones). One pending per person and conversation; each lasts 14 days.
-- Declining tells the inviter only that it wasn't accepted.
CREATE TABLE chat_invitations (
  id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  conversation_id uuid NOT NULL REFERENCES conversations ON DELETE CASCADE,
  invitee_id      uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  inviter_id      uuid REFERENCES principals ON DELETE SET NULL,
  role            text NOT NULL DEFAULT 'member' CHECK (role IN ('member', 'admin')),
  state           text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'accepted', 'declined', 'withdrawn')),
  created_at      timestamptz NOT NULL,
  expires_at      timestamptz NOT NULL,
  decided_at      timestamptz
);
CREATE UNIQUE INDEX chat_invitations_pending ON chat_invitations (conversation_id, invitee_id) WHERE state = 'pending';
CREATE INDEX chat_invitations_invitee ON chat_invitations (invitee_id) WHERE state = 'pending';

-- +goose StatementBegin
-- Whether the request's principal is a person or bot (not an agent: they
-- take part through tasks, CH5) whose credential lets it use chat: a
-- narrowed token must name perm (chat.read or chat.write).
CREATE FUNCTION hagane_chat_person(perm text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM principals p WHERE p.id = hagane_current_principal() AND p.deleted_at IS NULL AND p.kind <> 'agent')
    AND coalesce((SELECT c.permissions IS NULL OR perm = ANY(c.permissions) FROM credentials c WHERE c.id = hagane_current_credential()), true)
$$;

-- Whether the request takes part in org oid's chat: a person of the org
-- (a member, or of one of its teams), its sign-in, address and token
-- policy as the org requires, and the org's chat on. A repo collaborator
-- outside the org never does.
CREATE FUNCTION hagane_chat_of_org(oid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT hagane_chat_person('chat.read') AND hagane_chat_on(oid)
    AND hagane_is_org_member(hagane_current_principal(), oid)
    AND hagane_sso_unmet(hagane_current_principal(), hagane_current_credential(), oid) = ''
$$;

-- Whether the request reads channel c: of its org; of its team, nested
-- teams included, for a team's; and a member of a private one. A deleted
-- channel is read by nobody.
CREATE FUNCTION hagane_chat_reads_channel(c uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM conversations v WHERE v.id = c AND v.kind = 'channel' AND v.deleted_at IS NULL
    AND hagane_chat_of_org(v.org_id)
    AND (v.team_id IS NULL OR hagane_current_principal() IN (SELECT hagane_team_people(ARRAY[v.team_id])))
    AND (NOT v.private OR EXISTS (SELECT 1 FROM conversation_members m
      WHERE m.conversation_id = v.id AND m.principal_id = hagane_current_principal())))
$$;

-- Whether the request manages channel c (renames it, archives or deletes
-- it, adds and removes people): the org's owners (org.channels.admin), a
-- team's maintainers for its channels, and the channel's admins while they
-- read it. Managing a private channel is not reading it.
CREATE FUNCTION hagane_chat_manages_channel(c uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM conversations v WHERE v.id = c AND v.kind = 'channel' AND v.deleted_at IS NULL
    AND hagane_chat_person('chat.read') AND hagane_chat_on(v.org_id)
    AND ('org.channels.admin' = ANY(hagane_request_org_perms(v.org_id))
      OR (v.team_id IS NOT NULL AND hagane_chat_of_org(v.org_id)
        AND 'team.settings.write' = ANY(hagane_principal_team_perms(hagane_current_principal(), v.team_id)))
      OR (EXISTS (SELECT 1 FROM conversation_members m WHERE m.conversation_id = v.id
          AND m.principal_id = hagane_current_principal() AND m.role = 'admin')
        AND hagane_chat_reads_channel(c))))
$$;

-- Whether the request reads conversation c, by its kind; an issue's id
-- names its thread before anyone writes in it. CH3 adds 'direct'.
CREATE OR REPLACE FUNCTION hagane_chat_reads(c uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE coalesce((SELECT v.kind FROM conversations v WHERE v.id = c), 'thread')
    WHEN 'thread' THEN hagane_chat_reads_issue(c)
    WHEN 'channel' THEN hagane_chat_reads_channel(c)
    -- 'direct': CH3.
    ELSE false END
$$;

-- Whether the request manages conversation c. A thread is managed through
-- its issue (locking it), so never here. CH3 adds 'direct' (nobody).
CREATE FUNCTION hagane_chat_manages(c uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE coalesce((SELECT v.kind FROM conversations v WHERE v.id = c), 'thread')
    WHEN 'channel' THEN hagane_chat_manages_channel(c)
    ELSE false END
$$;

-- What the request may do in conversation c: '' (nothing), 'write' (post,
-- react, and edit or delete its own), or 'moderate' (also delete others').
-- A thread's is hagane_chat_thread_access's, triage being moderate. In a
-- channel, its readers write while it isn't archived, and its managers
-- moderate. CH3 adds 'direct'.
CREATE FUNCTION hagane_chat_access(c uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE coalesce((SELECT v.kind FROM conversations v WHERE v.id = c), 'thread')
    WHEN 'thread' THEN CASE hagane_chat_thread_access(c) WHEN 'triage' THEN 'moderate' WHEN 'write' THEN 'write' ELSE '' END
    WHEN 'channel' THEN CASE
      WHEN hagane_current_principal() IS NULL OR NOT hagane_chat_reads_channel(c) OR NOT hagane_chat_person('chat.write')
        OR (SELECT v.archived_at FROM conversations v WHERE v.id = c) IS NOT NULL THEN ''
      WHEN hagane_chat_manages_channel(c) THEN 'moderate'
      ELSE 'write' END
    ELSE '' END
$$;

-- Posts a message in conversation iid (a thread's id is its issue's) as
-- the request's principal, making a thread's row on its first. reply must
-- be a message of the same conversation. Returns the message, or raises:
-- 42501 when the caller may not, 22023 for a bad reply.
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
  IF reply IS NOT NULL AND NOT EXISTS (SELECT 1 FROM chat_messages x WHERE x.id = reply AND x.conversation_id = iid) THEN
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

-- Whether the request may change message m: its own (as its author, or
-- the human an agent author acted for) while it may write, or anyone's
-- when it moderates, for deletes (edit false).
CREATE OR REPLACE FUNCTION hagane_chat_may_change(m chat_messages, edit boolean) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT m.deleted_at IS NULL AND CASE hagane_chat_access(m.conversation_id)
    WHEN 'moderate' THEN edit = false OR m.author_id = hagane_current_principal() OR m.on_behalf_of = hagane_current_principal()
    WHEN 'write' THEN m.author_id = hagane_current_principal() OR m.on_behalf_of = hagane_current_principal()
    ELSE false END
$$;

-- Adds (on) or takes away the request's reaction to message mid. Raises
-- 42501 when it may not write in the conversation, or the message is
-- deleted.
CREATE OR REPLACE FUNCTION hagane_chat_react(mid uuid, content_ text, on_ boolean, at timestamptz) RETURNS chat_messages
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE m chat_messages; me uuid := hagane_current_principal();
BEGIN
  -- The conversation's lock first: its changes number in commit order.
  PERFORM 1 FROM conversations v WHERE v.id = (SELECT x.conversation_id FROM chat_messages x WHERE x.id = mid) FOR UPDATE;
  SELECT * INTO m FROM chat_messages WHERE id = mid FOR UPDATE;
  IF m.id IS NULL OR m.deleted_at IS NOT NULL OR hagane_chat_access(m.conversation_id) = '' THEN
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

-- Records which attachments chat message mid, just written by the caller,
-- links to. A thread's attachments are its issue's repo's; other kinds
-- own none yet, so their messages link nothing.
CREATE OR REPLACE FUNCTION hagane_set_chat_attachments(mid uuid, named uuid[], seen uuid[]) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE m chat_messages; v conversations;
BEGIN
  SELECT * INTO m FROM chat_messages WHERE id = mid;
  SELECT * INTO v FROM conversations WHERE id = m.conversation_id;
  IF m.id IS NULL OR NOT hagane_chat_may_change(m, true) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  IF v.kind <> 'thread' THEN
    RETURN;
  END IF;
  DELETE FROM attachment_links x WHERE x.chat_message_id = mid AND NOT x.attachment_id = ANY(named);
  INSERT INTO attachment_links (attachment_id, issue_id, chat_message_id)
  SELECT a.id, v.issue_id, mid FROM attachments a WHERE a.id = ANY(named) AND a.id = ANY(seen) AND a.repo_id = v.repo_id
  ON CONFLICT DO NOTHING;
  UPDATE attachments a SET unlinked_at = NULL
  WHERE a.id = ANY(named) AND a.unlinked_at IS NOT NULL AND EXISTS (SELECT 1 FROM attachment_links l WHERE l.attachment_id = a.id);
END $$;

-- Conversation c as the request may see it: readable, or a channel it
-- manages without reading (an org owner's private channel), with what it
-- may do there. A thread nobody has written in yet is made up from its
-- issue. Nothing when the request may neither read nor manage it.
CREATE FUNCTION hagane_chat_conversation(c uuid)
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
-- +goose StatementEnd

-- Members are seen by whoever reads the conversation; invitations by
-- their invitee and the conversation's managers who read it.
ALTER TABLE conversation_members ENABLE ROW LEVEL SECURITY;
ALTER TABLE chat_invitations ENABLE ROW LEVEL SECURITY;
CREATE POLICY conversation_members_read ON conversation_members FOR SELECT TO hagane_app USING (hagane_chat_reads(conversation_id));
CREATE POLICY chat_invitations_read ON chat_invitations FOR SELECT TO hagane_app
  USING (invitee_id = hagane_current_principal()
    OR (hagane_chat_reads(conversation_id) AND hagane_chat_manages(conversation_id)));
GRANT SELECT ON conversation_members, chat_invitations TO hagane_app;

REVOKE ALL ON FUNCTION hagane_chat_person(text), hagane_chat_of_org(uuid), hagane_chat_reads_channel(uuid), hagane_chat_manages_channel(uuid),
  hagane_chat_manages(uuid), hagane_chat_access(uuid), hagane_chat_conversation(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_chat_person(text), hagane_chat_of_org(uuid), hagane_chat_reads_channel(uuid), hagane_chat_manages_channel(uuid),
  hagane_chat_manages(uuid), hagane_chat_access(uuid), hagane_chat_conversation(uuid) TO hagane_app;

-- Channels (the second half of CH2). Every write is one of these
-- functions: they check who may, as the request's principal, and raise
-- 42501 when it may not, 22023 for a bad argument (its message says
-- which), 23505 for a name taken, P0002 for nothing there.
-- +goose StatementBegin
-- Whether principal p may be in channel c's org (and team): a person or
-- bot of the org, of the team, nested teams included, for a team's.
CREATE FUNCTION hagane_chat_channel_eligible(c uuid, p uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM conversations v JOIN principals x ON x.id = p AND x.deleted_at IS NULL AND x.kind <> 'agent'
    WHERE v.id = c AND v.kind = 'channel' AND hagane_is_org_member(p, v.org_id)
      AND (v.team_id IS NULL OR p IN (SELECT hagane_team_people(ARRAY[v.team_id]))))
$$;

-- Whether the request is an admin of channel c who reads it: what changes
-- a channel's privacy and invites to it. Managing without that (an org's
-- owner, a team's maintainer) is not enough, so managing a private
-- channel never becomes reading it.
CREATE FUNCTION hagane_chat_channel_admin(c uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT hagane_chat_person('chat.write') AND hagane_chat_reads_channel(c)
    AND EXISTS (SELECT 1 FROM conversation_members m WHERE m.conversation_id = c
      AND m.principal_id = hagane_current_principal() AND m.role = 'admin')
$$;

-- The repo of org oid named repo_ that the request reads, for a channel's
-- default; raises 22023 for one it doesn't.
CREATE FUNCTION hagane_chat_channel_repo(oid uuid, repo_ text) RETURNS uuid
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE rid uuid;
BEGIN
  SELECT r.id INTO rid FROM repos r WHERE r.org_id = oid AND lower(r.name) = lower(repo_) AND r.deleted_at IS NULL
    AND 'repo.metadata.read' = ANY(hagane_request_repo_perms(r.id));
  IF rid IS NULL THEN
    RAISE EXCEPTION 'The org has no repository % that you can see.', repo_ USING ERRCODE = '22023';
  END IF;
  RETURN rid;
END $$;

-- Creates a channel of org oid (of its team team_, when not empty) as the
-- request's principal, who becomes its admin. Needs org.channels.create,
-- and for a team's, being of the team or managing it.
CREATE FUNCTION hagane_chat_create_channel(oid uuid, team_ text, name_ text, topic_ text, private_ boolean, repo_ text, at timestamptz)
RETURNS conversations
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); tid uuid; rid uuid; v conversations;
BEGIN
  IF me IS NULL OR NOT hagane_chat_person('chat.write') OR NOT hagane_chat_of_org(oid)
     OR NOT 'org.channels.create' = ANY(hagane_request_org_perms(oid)) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  IF team_ <> '' THEN
    SELECT t.id INTO tid FROM teams t WHERE t.org_id = oid AND t.slug = lower(team_) AND t.deleted_at IS NULL;
    IF tid IS NULL THEN
      RAISE EXCEPTION 'The org has no team %.', team_ USING ERRCODE = '22023';
    END IF;
    IF NOT (me IN (SELECT hagane_team_people(ARRAY[tid])) OR 'team.settings.write' = ANY(hagane_principal_team_perms(me, tid))) THEN
      RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
    END IF;
  END IF;
  IF repo_ <> '' THEN
    rid := hagane_chat_channel_repo(oid, repo_);
  END IF;
  INSERT INTO conversations (id, kind, enterprise_id, org_id, team_id, repo_id, name, topic, private, created_at, created_by)
  SELECT gen_random_uuid(), 'channel', o.enterprise_id, o.id, tid, rid, name_, topic_, private_, at, me FROM orgs o WHERE o.id = oid
  RETURNING * INTO v;
  INSERT INTO conversation_members (conversation_id, principal_id, role, joined_at, added_by) VALUES (v.id, me, 'admin', at, me);
  RETURN v;
END $$;

-- Changes channel c: each argument that isn't null. Its managers rename
-- it, set its topic and default repo ('' for none), and archive it (or
-- bring it back); only its admins change its privacy. Returns what it was.
CREATE FUNCTION hagane_chat_update_channel(c uuid, name_ text, topic_ text, private_ boolean, repo_ text, archived boolean, at timestamptz)
RETURNS conversations
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE was conversations; rid uuid;
BEGIN
  SELECT * INTO was FROM conversations WHERE id = c AND kind = 'channel' AND deleted_at IS NULL FOR UPDATE;
  IF was.id IS NULL OR NOT hagane_chat_person('chat.write') OR NOT hagane_chat_manages_channel(c) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  IF private_ IS NOT NULL AND private_ <> was.private AND NOT hagane_chat_channel_admin(c) THEN
    RAISE EXCEPTION 'Only the channel''s admins change whether it is private.' USING ERRCODE = '42501';
  END IF;
  rid := was.repo_id;
  IF repo_ = '' THEN
    rid := NULL;
  ELSIF repo_ IS NOT NULL THEN
    rid := hagane_chat_channel_repo(was.org_id, repo_);
  END IF;
  UPDATE conversations SET name = coalesce(name_, name), topic = coalesce(topic_, topic), private = coalesce(private_, private),
    repo_id = rid,
    archived_at = CASE WHEN archived IS NULL THEN archived_at WHEN archived THEN coalesce(archived_at, at) END
  WHERE id = c;
  RETURN was;
END $$;

-- Deletes channel c: nobody reads it any more, and its messages stay for
-- legal holds and retention (CH6). Its managers may.
CREATE FUNCTION hagane_chat_delete_channel(c uuid, at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM 1 FROM conversations WHERE id = c AND kind = 'channel' AND deleted_at IS NULL FOR UPDATE;
  IF NOT FOUND OR NOT hagane_chat_person('chat.write') OR NOT hagane_chat_manages_channel(c) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  UPDATE conversations SET deleted_at = at, deleted_by = hagane_current_principal() WHERE id = c;
  UPDATE chat_invitations SET state = 'withdrawn', decided_at = at WHERE conversation_id = c AND state = 'pending';
END $$;

-- Puts principal p in channel c with role_, returning the role it had (''
-- for none). Anyone who reads an open channel joins it as a member; its
-- managers add people of the org (of the team, for a team's) and set
-- roles. A private channel's admins set its members' roles, and add
-- people only by inviting them. An archived channel takes nobody new.
CREATE FUNCTION hagane_chat_set_member(c uuid, p uuid, role_ text, at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); v conversations; was text;
BEGIN
  SELECT * INTO v FROM conversations WHERE id = c AND kind = 'channel' AND deleted_at IS NULL FOR UPDATE;
  IF v.id IS NULL OR NOT hagane_chat_person('chat.write') THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  SELECT m.role INTO was FROM conversation_members m WHERE m.conversation_id = c AND m.principal_id = p;
  was := coalesce(was, '');
  IF was = role_ THEN
    RETURN was;
  END IF;
  IF p = me AND was = '' AND role_ = 'member' AND NOT v.private AND hagane_chat_reads_channel(c) THEN
    NULL; -- joining an open channel
  ELSIF v.private AND NOT hagane_chat_channel_admin(c) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  ELSIF NOT v.private AND NOT hagane_chat_manages_channel(c) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  ELSIF v.private AND was = '' THEN
    RAISE EXCEPTION 'People join a private channel by accepting an invitation.' USING ERRCODE = '22023';
  END IF;
  IF was = '' AND v.archived_at IS NOT NULL THEN
    RAISE EXCEPTION 'The channel is archived.' USING ERRCODE = '22023';
  END IF;
  IF was = '' AND NOT hagane_chat_channel_eligible(c, p) THEN
    RAISE EXCEPTION 'Only people of the channel''s org (and team) can be in it.' USING ERRCODE = '22023';
  END IF;
  INSERT INTO conversation_members (conversation_id, principal_id, role, joined_at, added_by) VALUES (c, p, role_, at, me)
  ON CONFLICT (conversation_id, principal_id) DO UPDATE SET role = EXCLUDED.role;
  RETURN was;
END $$;

-- Takes principal p out of channel c: anyone leaves; an open channel's
-- managers, or a private one's admins, remove others. Returns whether p
-- was a member.
CREATE FUNCTION hagane_chat_remove_member(c uuid, p uuid) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); v conversations;
BEGIN
  SELECT * INTO v FROM conversations WHERE id = c AND kind = 'channel' AND deleted_at IS NULL FOR UPDATE;
  IF v.id IS NULL OR me IS NULL OR NOT hagane_chat_person('chat.write')
     OR (p <> me AND NOT CASE WHEN v.private THEN hagane_chat_channel_admin(c) ELSE hagane_chat_manages_channel(c) END) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  DELETE FROM conversation_members WHERE conversation_id = c AND principal_id = p;
  RETURN FOUND;
END $$;

-- Invites principal p to private channel c with role_: its admins may,
-- while it isn't archived, someone of its org (and team) who isn't in it.
-- One already pending is returned as it is; an expired one is renewed.
CREATE FUNCTION hagane_chat_invite(c uuid, p uuid, role_ text, at timestamptz) RETURNS chat_invitations
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); v conversations; inv chat_invitations;
BEGIN
  SELECT * INTO v FROM conversations WHERE id = c AND deleted_at IS NULL FOR UPDATE;
  IF v.id IS NULL OR v.kind <> 'channel' OR NOT hagane_chat_channel_admin(c) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  IF NOT v.private THEN
    RAISE EXCEPTION 'Anyone of the org can join an open channel: add them instead.' USING ERRCODE = '22023';
  END IF;
  IF v.archived_at IS NOT NULL THEN
    RAISE EXCEPTION 'The channel is archived.' USING ERRCODE = '22023';
  END IF;
  IF EXISTS (SELECT 1 FROM conversation_members m WHERE m.conversation_id = c AND m.principal_id = p) THEN
    RAISE EXCEPTION 'They are in the channel already.' USING ERRCODE = '22023';
  END IF;
  IF NOT hagane_chat_channel_eligible(c, p) THEN
    RAISE EXCEPTION 'Only people of the channel''s org (and team) can be in it.' USING ERRCODE = '22023';
  END IF;
  SELECT * INTO inv FROM chat_invitations x WHERE x.conversation_id = c AND x.invitee_id = p AND x.state = 'pending' FOR UPDATE;
  IF inv.id IS NOT NULL AND inv.expires_at > at THEN
    RETURN inv;
  ELSIF inv.id IS NOT NULL THEN
    UPDATE chat_invitations SET inviter_id = me, role = role_, created_at = at, expires_at = at + interval '14 days'
    WHERE id = inv.id RETURNING * INTO inv;
    RETURN inv;
  END IF;
  INSERT INTO chat_invitations (conversation_id, invitee_id, inviter_id, role, created_at, expires_at)
  VALUES (c, p, me, role_, at, at + interval '14 days') RETURNING * INTO inv;
  RETURN inv;
END $$;

-- Withdraws pending invitation iid: its inviter, or an admin of its
-- channel, may.
CREATE FUNCTION hagane_chat_withdraw_invitation(iid uuid, at timestamptz) RETURNS chat_invitations
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE inv chat_invitations;
BEGIN
  SELECT * INTO inv FROM chat_invitations WHERE id = iid FOR UPDATE;
  IF inv.id IS NULL OR NOT hagane_chat_person('chat.write')
     OR NOT (hagane_chat_channel_admin(inv.conversation_id)
       OR (inv.inviter_id = hagane_current_principal() AND hagane_chat_reads(inv.conversation_id))) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  IF inv.state <> 'pending' THEN
    RAISE EXCEPTION 'The invitation was answered or withdrawn already.' USING ERRCODE = '22023';
  END IF;
  UPDATE chat_invitations SET state = 'withdrawn', decided_at = at WHERE id = iid RETURNING * INTO inv;
  RETURN inv;
END $$;

-- Accepts (accept) or declines the request's pending invitation iid. To
-- accept, the invitee must still be of the channel's org (and team), and
-- the channel open to new people; they join with the invitation's role.
CREATE FUNCTION hagane_chat_answer_invitation(iid uuid, accept boolean, at timestamptz) RETURNS chat_invitations
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); inv chat_invitations; v conversations;
BEGIN
  SELECT * INTO inv FROM chat_invitations WHERE id = iid AND invitee_id = me FOR UPDATE;
  IF inv.id IS NULL OR NOT hagane_chat_person('chat.write') THEN
    RAISE EXCEPTION 'no such invitation' USING ERRCODE = 'P0002';
  END IF;
  IF inv.state <> 'pending' OR inv.expires_at <= at THEN
    RAISE EXCEPTION 'The invitation was answered, withdrawn or has expired.' USING ERRCODE = '22023';
  END IF;
  SELECT * INTO v FROM conversations WHERE id = inv.conversation_id FOR UPDATE;
  IF NOT accept THEN
    UPDATE chat_invitations SET state = 'declined', decided_at = at WHERE id = iid RETURNING * INTO inv;
    RETURN inv;
  END IF;
  IF v.deleted_at IS NOT NULL OR v.archived_at IS NOT NULL THEN
    RAISE EXCEPTION 'The channel is archived or deleted.' USING ERRCODE = '22023';
  END IF;
  IF v.kind <> 'channel' OR NOT hagane_chat_channel_eligible(v.id, me) OR NOT hagane_chat_of_org(v.org_id) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  INSERT INTO conversation_members (conversation_id, principal_id, role, joined_at, added_by) VALUES (v.id, me, inv.role, at, inv.inviter_id)
  ON CONFLICT (conversation_id, principal_id) DO NOTHING;
  UPDATE chat_invitations SET state = 'accepted', decided_at = at WHERE id = iid RETURNING * INTO inv;
  RETURN inv;
END $$;

-- The request's pending invitations, with what the invitee needs to
-- decide: its channel's name and org, which they can't read yet.
CREATE FUNCTION hagane_chat_my_invitations(at timestamptz)
RETURNS TABLE (id uuid, conversation_id uuid, kind text, org text, team text, name text, topic text, inviter_id uuid, role text,
  created_at timestamptz, expires_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT x.id, v.id, v.kind, coalesce(o.login, ''), coalesce(t.slug, ''), v.name, v.topic, x.inviter_id, x.role, x.created_at, x.expires_at
  FROM chat_invitations x JOIN conversations v ON v.id = x.conversation_id AND v.deleted_at IS NULL
  LEFT JOIN orgs o ON o.id = v.org_id LEFT JOIN teams t ON t.id = v.team_id
  WHERE x.invitee_id = hagane_current_principal() AND x.state = 'pending' AND x.expires_at > at AND hagane_chat_person('chat.read')
    AND (v.org_id IS NULL OR hagane_chat_of_org(v.org_id))
  ORDER BY x.created_at DESC LIMIT 100
$$;

-- Org oid's channels the request reads or manages, by name.
CREATE FUNCTION hagane_chat_org_channels(oid uuid)
RETURNS TABLE (id uuid, team text, name text, topic text, private boolean, archived_at timestamptz, created_at timestamptz,
  last_pos bigint, members int, role text, reads boolean, access text, manages boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT v.id, coalesce(t.slug, ''), v.name, v.topic, v.private, v.archived_at, v.created_at,
    CASE WHEN hagane_chat_reads_channel(v.id) THEN v.last_pos ELSE 0 END,
    (SELECT count(*) FROM conversation_members m WHERE m.conversation_id = v.id)::int,
    coalesce((SELECT m.role FROM conversation_members m WHERE m.conversation_id = v.id AND m.principal_id = hagane_current_principal()), ''),
    hagane_chat_reads_channel(v.id), hagane_chat_access(v.id), hagane_chat_manages_channel(v.id)
  FROM conversations v LEFT JOIN teams t ON t.id = v.team_id
  WHERE v.org_id = oid AND v.kind = 'channel' AND v.deleted_at IS NULL
    AND (hagane_chat_reads_channel(v.id) OR hagane_chat_manages_channel(v.id))
  ORDER BY v.name
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_chat_channel_eligible(uuid, uuid), hagane_chat_channel_admin(uuid), hagane_chat_channel_repo(uuid, text),
  hagane_chat_create_channel(uuid, text, text, text, boolean, text, timestamptz),
  hagane_chat_update_channel(uuid, text, text, boolean, text, boolean, timestamptz), hagane_chat_delete_channel(uuid, timestamptz),
  hagane_chat_set_member(uuid, uuid, text, timestamptz), hagane_chat_remove_member(uuid, uuid), hagane_chat_invite(uuid, uuid, text, timestamptz),
  hagane_chat_withdraw_invitation(uuid, timestamptz), hagane_chat_answer_invitation(uuid, boolean, timestamptz),
  hagane_chat_my_invitations(timestamptz), hagane_chat_org_channels(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_chat_channel_eligible(uuid, uuid), hagane_chat_channel_admin(uuid), hagane_chat_channel_repo(uuid, text),
  hagane_chat_create_channel(uuid, text, text, text, boolean, text, timestamptz),
  hagane_chat_update_channel(uuid, text, text, boolean, text, boolean, timestamptz), hagane_chat_delete_channel(uuid, timestamptz),
  hagane_chat_set_member(uuid, uuid, text, timestamptz), hagane_chat_remove_member(uuid, uuid), hagane_chat_invite(uuid, uuid, text, timestamptz),
  hagane_chat_withdraw_invitation(uuid, timestamptz), hagane_chat_answer_invitation(uuid, boolean, timestamptz),
  hagane_chat_my_invitations(timestamptz), hagane_chat_org_channels(uuid) TO hagane_app;

-- The chat list's page, /chat (as 00084).
INSERT INTO namespaces (name, kind, owner_id) VALUES ('chat', 'reserved', '00000000-0000-0000-0000-000000000000')
ON CONFLICT (name) DO NOTHING;

-- +goose Down
DELETE FROM namespaces WHERE kind = 'reserved' AND name = 'chat';
DROP FUNCTION hagane_chat_org_channels(uuid), hagane_chat_my_invitations(timestamptz),
  hagane_chat_answer_invitation(uuid, boolean, timestamptz), hagane_chat_withdraw_invitation(uuid, timestamptz),
  hagane_chat_invite(uuid, uuid, text, timestamptz), hagane_chat_remove_member(uuid, uuid), hagane_chat_set_member(uuid, uuid, text, timestamptz),
  hagane_chat_delete_channel(uuid, timestamptz), hagane_chat_update_channel(uuid, text, text, boolean, text, boolean, timestamptz),
  hagane_chat_create_channel(uuid, text, text, text, boolean, text, timestamptz), hagane_chat_channel_repo(uuid, text),
  hagane_chat_channel_admin(uuid), hagane_chat_channel_eligible(uuid, uuid);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_set_chat_attachments(mid uuid, named uuid[], seen uuid[]) RETURNS void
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

CREATE OR REPLACE FUNCTION hagane_chat_react(mid uuid, content_ text, on_ boolean, at timestamptz) RETURNS chat_messages
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE m chat_messages; me uuid := hagane_current_principal();
BEGIN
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
  UPDATE chat_messages SET seq = nextval('chat_seq') WHERE id = mid RETURNING * INTO m;
  RETURN m;
END $$;

CREATE OR REPLACE FUNCTION hagane_chat_may_change(m chat_messages, edit boolean) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT m.deleted_at IS NULL AND CASE hagane_chat_thread_access((SELECT v.issue_id FROM conversations v WHERE v.id = m.conversation_id))
    WHEN 'triage' THEN edit = false OR m.author_id = hagane_current_principal() OR m.on_behalf_of = hagane_current_principal()
    WHEN 'write' THEN m.author_id = hagane_current_principal() OR m.on_behalf_of = hagane_current_principal()
    ELSE false END
$$;

CREATE OR REPLACE FUNCTION hagane_chat_post(iid uuid, body_ text, reply uuid, at timestamptz) RETURNS chat_messages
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
  INSERT INTO chat_read_markers (conversation_id, principal_id, pos, updated_at) VALUES (iid, me.id, n, at)
  ON CONFLICT (conversation_id, principal_id) DO UPDATE SET pos = greatest(chat_read_markers.pos, n), updated_at = at;
  RETURN m;
END $$;

CREATE OR REPLACE FUNCTION hagane_chat_reads(c uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE coalesce((SELECT v.kind FROM conversations v WHERE v.id = c), 'thread')
    WHEN 'thread' THEN hagane_chat_reads_issue(c)
    ELSE false END
$$;
-- +goose StatementEnd
DROP POLICY chat_invitations_read ON chat_invitations;
DROP POLICY conversation_members_read ON conversation_members;
DROP FUNCTION hagane_chat_conversation(uuid), hagane_chat_access(uuid), hagane_chat_manages(uuid), hagane_chat_manages_channel(uuid),
  hagane_chat_reads_channel(uuid), hagane_chat_of_org(uuid), hagane_chat_person(text);
DROP TABLE chat_invitations, conversation_members;
DELETE FROM conversations WHERE kind <> 'thread';
DROP INDEX conversations_team;
DROP INDEX conversations_channel_name;
ALTER TABLE conversations DROP CONSTRAINT conversations_channel, DROP COLUMN created_by, DROP COLUMN deleted_by, DROP COLUMN deleted_at;
