-- +goose Up
-- Chat, CH3 (docs/design/chat.md): direct conversations between two to
-- nine people of one enterprise, invitations to them, who may message you,
-- and blocking.
--
-- A direct conversation has no org: its enterprise owns it, and its
-- members (conversation_members, 00184) are the only ones who read it.
-- Nobody else reads one in the app, an enterprise's owners included: they
-- export them for a legal hold (CH6). Its members write while none of the
-- others has blocked them; nobody manages one, and each member can leave.
-- When the last member leaves it stays, for retention and holds.
--
-- Only people (principals of kind user) take part: agents aren't members
-- of direct conversations in v1, and bots never message people directly.
-- A person takes part while they are of the enterprise: a member of one of
-- its orgs (or of a team), one of its enterprise members, or a repo
-- collaborator outside the orgs whose org's owners let them
-- (orgs.chat_outside_direct, off by default).
--
-- Who may message you (chat_user_settings.direct_from): people who share
-- an org with you (the default), anyone of your enterprise, or nobody.
-- Whoever isn't let in at once sends an invitation instead, which you
-- accept or decline. Blocking someone stops either of you starting a
-- direct conversation with the other or adding the other to one, drops
-- the invitations between you, stops them writing in the direct
-- conversations you share, and hides their messages there from you.

ALTER TABLE orgs ADD COLUMN chat_outside_direct boolean NOT NULL DEFAULT false;
ALTER TABLE chat_user_settings ADD COLUMN direct_from text NOT NULL DEFAULT 'orgs'
  CHECK (direct_from IN ('orgs', 'enterprise', 'nobody'));
ALTER TABLE conversations ADD CONSTRAINT conversations_direct
  CHECK (kind <> 'direct' OR (org_id IS NULL AND repo_id IS NULL AND issue_id IS NULL AND team_id IS NULL AND agent_task_id IS NULL));

-- Who blocked whom. Only the blocker sees it.
CREATE TABLE chat_blocks (
  blocker_id uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  blocked_id uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  created_at timestamptz NOT NULL,
  PRIMARY KEY (blocker_id, blocked_id),
  CHECK (blocker_id <> blocked_id)
);
CREATE INDEX chat_blocks_blocked ON chat_blocks (blocked_id);

-- Who was in a direct conversation and left, and when: a legal hold on any
-- member keeps its messages (CH6), former ones included. Nobody reads it
-- in the app.
CREATE TABLE conversation_departures (
  conversation_id uuid NOT NULL REFERENCES conversations ON DELETE CASCADE,
  principal_id    uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  joined_at       timestamptz NOT NULL,
  left_at         timestamptz NOT NULL
);
CREATE INDEX conversation_departures_conversation ON conversation_departures (conversation_id);
CREATE INDEX conversation_departures_principal ON conversation_departures (principal_id);

-- +goose StatementBegin
-- Whether principal p takes part in enterprise eid's direct conversations:
-- a person (not a bot or an agent) of the enterprise who is a member of
-- one of its orgs or teams, one of its enterprise members, or a repo
-- collaborator outside the orgs on a repo of an org that lets them.
CREATE FUNCTION hagane_chat_direct_eligible(p uuid, eid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM principals x WHERE x.id = p AND x.deleted_at IS NULL AND x.kind = 'user' AND x.enterprise_id = eid)
    AND (EXISTS (SELECT 1 FROM enterprise_members em WHERE em.enterprise_id = eid AND em.principal_id = p)
      OR EXISTS (SELECT 1 FROM org_members m JOIN orgs o ON o.id = m.org_id AND o.enterprise_id = eid AND o.deleted_at IS NULL
        WHERE m.principal_id = p)
      OR EXISTS (SELECT 1 FROM team_membership m JOIN orgs o ON o.id = m.org_id AND o.enterprise_id = eid AND o.deleted_at IS NULL
        WHERE m.principal_id = p)
      OR EXISTS (SELECT 1 FROM repo_grants g JOIN repos r ON r.id = g.repo_id AND r.deleted_at IS NULL AND r.enterprise_id = eid
        JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL AND o.chat_outside_direct
        WHERE g.principal_id = p))
$$;

-- Whether a and b are both of one org (or its teams).
CREATE FUNCTION hagane_chat_share_org(a uuid, b uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM (SELECT m.org_id FROM org_members m WHERE m.principal_id = a
      UNION SELECT t.org_id FROM team_membership t WHERE t.principal_id = a) x
    JOIN orgs o ON o.id = x.org_id AND o.deleted_at IS NULL
    WHERE hagane_is_org_member(b, x.org_id))
$$;

-- Whether either of a and b has blocked the other.
CREATE FUNCTION hagane_chat_blocked_between(a uuid, b uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM chat_blocks k WHERE (k.blocker_id = a AND k.blocked_id = b) OR (k.blocker_id = b AND k.blocked_id = a))
$$;

-- How principal p may be brought into a direct conversation by from_:
-- 'member' at once, as p's settings let from_; 'invite', an invitation p
-- answers; or '' not at all (p takes no part in from_'s enterprise's
-- direct conversations, is from_, or one of them blocked the other).
CREATE FUNCTION hagane_chat_direct_admits(p uuid, from_ uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE
    WHEN p IS NULL OR from_ IS NULL OR p = from_ OR hagane_chat_blocked_between(p, from_)
      OR NOT hagane_chat_direct_eligible(p, (SELECT x.enterprise_id FROM principals x WHERE x.id = from_)) THEN ''
    WHEN s.direct_from = 'enterprise' THEN 'member'
    WHEN s.direct_from = 'orgs' AND hagane_chat_share_org(p, from_) THEN 'member'
    ELSE 'invite' END
  FROM (SELECT coalesce((SELECT u.direct_from FROM chat_user_settings u WHERE u.principal_id = p), 'orgs') AS direct_from) s
$$;

-- Whether the request reads direct conversation c: one of its members,
-- still taking part in its enterprise's direct conversations, with a
-- credential that may read chat.
CREATE FUNCTION hagane_chat_reads_direct(c uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM conversations v JOIN conversation_members m ON m.conversation_id = v.id
      AND m.principal_id = hagane_current_principal()
    WHERE v.id = c AND v.kind = 'direct' AND v.deleted_at IS NULL AND hagane_chat_direct_eligible(m.principal_id, v.enterprise_id))
    AND hagane_chat_person('chat.read')
$$;

-- What the request may do in direct conversation c: 'write' while it reads
-- it and no other member has blocked it, else ''. Nobody moderates one.
CREATE FUNCTION hagane_chat_direct_access(c uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN hagane_chat_reads_direct(c) AND hagane_chat_person('chat.write')
      AND NOT EXISTS (SELECT 1 FROM conversation_members m JOIN chat_blocks k ON k.blocker_id = m.principal_id
        AND k.blocked_id = hagane_current_principal() WHERE m.conversation_id = c)
    THEN 'write' ELSE '' END
$$;

-- Whether a message of conversation c written by author is hidden from the
-- request: in a direct conversation, the request blocked its author.
CREATE FUNCTION hagane_chat_hides(c uuid, author uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT author IS NOT NULL
    AND EXISTS (SELECT 1 FROM chat_blocks k WHERE k.blocker_id = hagane_current_principal() AND k.blocked_id = author)
    AND EXISTS (SELECT 1 FROM conversations v WHERE v.id = c AND v.kind = 'direct')
$$;

-- Everyone who is or was of direct conversation c: its members, those who
-- left, those invited, and its messages' authors. For CH6: a legal hold on
-- any of them keeps the conversation. Not granted to the app.
CREATE FUNCTION hagane_chat_people(c uuid) RETURNS SETOF uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT m.principal_id FROM conversation_members m WHERE m.conversation_id = c
  UNION SELECT d.principal_id FROM conversation_departures d WHERE d.conversation_id = c
  UNION SELECT i.invitee_id FROM chat_invitations i WHERE i.conversation_id = c
  UNION SELECT x.author_id FROM chat_messages x WHERE x.conversation_id = c AND x.author_id IS NOT NULL
  UNION SELECT x.on_behalf_of FROM chat_messages x WHERE x.conversation_id = c AND x.on_behalf_of IS NOT NULL
$$;

-- The dispatchers of 00184, with 'direct' added. The other kinds are as
-- they were.
CREATE OR REPLACE FUNCTION hagane_chat_reads(c uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE coalesce((SELECT v.kind FROM conversations v WHERE v.id = c), 'thread')
    WHEN 'thread' THEN hagane_chat_reads_issue(c)
    WHEN 'channel' THEN hagane_chat_reads_channel(c)
    WHEN 'direct' THEN hagane_chat_reads_direct(c)
    ELSE false END
$$;

-- Nobody manages a direct conversation: each member can leave it.
CREATE OR REPLACE FUNCTION hagane_chat_manages(c uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE coalesce((SELECT v.kind FROM conversations v WHERE v.id = c), 'thread')
    WHEN 'channel' THEN hagane_chat_manages_channel(c)
    WHEN 'direct' THEN false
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

-- Brings principal p into direct conversation c for the request: as a
-- member, or with an invitation (renewing an expired one). Returns which,
-- and the invitation. The caller has checked the request may.
CREATE FUNCTION hagane_chat_direct_bring(c uuid, p uuid, how text, at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); iid uuid;
BEGIN
  IF how = 'member' THEN
    INSERT INTO conversation_members (conversation_id, principal_id, role, joined_at, added_by) VALUES (c, p, 'member', at, me)
    ON CONFLICT DO NOTHING;
    UPDATE chat_invitations SET state = 'accepted', decided_at = at WHERE conversation_id = c AND invitee_id = p AND state = 'pending';
    RETURN NULL;
  END IF;
  UPDATE chat_invitations SET inviter_id = me, created_at = at, expires_at = at + interval '14 days'
  WHERE conversation_id = c AND invitee_id = p AND state = 'pending' RETURNING id INTO iid;
  IF iid IS NULL THEN
    INSERT INTO chat_invitations (conversation_id, invitee_id, inviter_id, role, created_at, expires_at)
    VALUES (c, p, me, 'member', at, at + interval '14 days') RETURNING id INTO iid;
  END IF;
  RETURN iid;
END $$;

-- Starts a direct conversation between the request's principal and
-- people (one to eight others), or finds the one they already have: the
-- same people, counting those still invited. Each is let in at once or
-- invited, as their settings say; anyone who can't be (blocked either way,
-- or not of the enterprise's direct conversations) refuses the lot with
-- 42501, naming them no differently from anyone else. A caller invited
-- to the conversation it finds joins it. Returns the conversation and
-- whether it was there already.
CREATE FUNCTION hagane_chat_start_direct(people uuid[], at timestamptz) RETURNS TABLE (id uuid, existing boolean)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); eid uuid; others uuid[]; everyone uuid[]; p uuid; how text; found_ uuid;
BEGIN
  SELECT x.enterprise_id INTO eid FROM principals x WHERE x.id = me;
  IF me IS NULL OR NOT hagane_chat_person('chat.write') OR NOT hagane_chat_direct_eligible(me, eid) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  others := ARRAY(SELECT DISTINCT x FROM unnest(people) x WHERE x IS NOT NULL AND x <> me ORDER BY x);
  IF cardinality(others) < 1 OR cardinality(others) > 8 THEN
    RAISE EXCEPTION 'A direct conversation has two to nine people.' USING ERRCODE = '22023';
  END IF;
  FOREACH p IN ARRAY others LOOP
    IF hagane_chat_direct_admits(p, me) = '' THEN
      RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
    END IF;
  END LOOP;
  everyone := ARRAY(SELECT x FROM unnest(others || me) x ORDER BY x);
  -- One at a time per set of people, so the same set isn't made twice.
  PERFORM pg_advisory_xact_lock(hashtextextended('hagane_chat_direct:' || array_to_string(everyone, ','), 0));
  SELECT v.id INTO found_ FROM conversations v
  WHERE v.kind = 'direct' AND v.deleted_at IS NULL AND v.enterprise_id = eid
    AND ARRAY(SELECT s.x FROM (SELECT m.principal_id AS x FROM conversation_members m WHERE m.conversation_id = v.id
        UNION SELECT i.invitee_id FROM chat_invitations i WHERE i.conversation_id = v.id AND i.state = 'pending' AND i.expires_at > at) s
      ORDER BY s.x) = everyone
    AND (EXISTS (SELECT 1 FROM conversation_members m WHERE m.conversation_id = v.id AND m.principal_id = me)
      OR EXISTS (SELECT 1 FROM chat_invitations i WHERE i.conversation_id = v.id AND i.invitee_id = me AND i.state = 'pending'))
  ORDER BY v.created_at, v.id LIMIT 1;
  IF found_ IS NOT NULL THEN
    IF NOT EXISTS (SELECT 1 FROM conversation_members m WHERE m.conversation_id = found_ AND m.principal_id = me) THEN
      INSERT INTO conversation_members (conversation_id, principal_id, role, joined_at, added_by)
      SELECT found_, me, 'member', at, i.inviter_id FROM chat_invitations i
      WHERE i.conversation_id = found_ AND i.invitee_id = me AND i.state = 'pending';
      UPDATE chat_invitations SET state = 'accepted', decided_at = at WHERE conversation_id = found_ AND invitee_id = me AND state = 'pending';
    END IF;
    RETURN QUERY SELECT found_, true;
    RETURN;
  END IF;
  INSERT INTO conversations (id, kind, enterprise_id, created_at, created_by) VALUES (gen_random_uuid(), 'direct', eid, at, me)
  RETURNING conversations.id INTO found_;
  INSERT INTO conversation_members (conversation_id, principal_id, role, joined_at, added_by) VALUES (found_, me, 'member', at, me);
  FOREACH p IN ARRAY others LOOP
    how := hagane_chat_direct_admits(p, me);
    PERFORM hagane_chat_direct_bring(found_, p, how, at);
  END LOOP;
  RETURN QUERY SELECT found_, false;
END $$;

-- Adds principal p to direct conversation c, as a member at once or with
-- an invitation, as p's settings let the request. The request must write
-- in c; p must not be in it, nor have blocked or been blocked by any of
-- its members; and it holds at most nine people, counting those invited.
-- Returns the invitation, or null when p joined at once. Raises 42501 when
-- the request may not, 22023 when p is in it or it is full.
CREATE FUNCTION hagane_chat_direct_add(c uuid, p uuid, at timestamptz) RETURNS TABLE (invitation uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); how text;
BEGIN
  PERFORM 1 FROM conversations v WHERE v.id = c AND v.kind = 'direct' FOR UPDATE;
  IF NOT FOUND OR hagane_chat_direct_access(c) <> 'write' THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  IF EXISTS (SELECT 1 FROM conversation_members m WHERE m.conversation_id = c AND m.principal_id = p) THEN
    RAISE EXCEPTION 'They are in the conversation already.' USING ERRCODE = '22023';
  END IF;
  IF (SELECT count(*) FROM (SELECT m.principal_id FROM conversation_members m WHERE m.conversation_id = c
      UNION SELECT i.invitee_id FROM chat_invitations i WHERE i.conversation_id = c AND i.state = 'pending' AND i.expires_at > at
        AND i.invitee_id <> p) s) >= 9 THEN
    RAISE EXCEPTION 'A direct conversation has at most nine people.' USING ERRCODE = '22023';
  END IF;
  how := hagane_chat_direct_admits(p, me);
  IF how = '' OR EXISTS (SELECT 1 FROM conversation_members m WHERE m.conversation_id = c AND hagane_chat_blocked_between(m.principal_id, p)) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  RETURN QUERY SELECT hagane_chat_direct_bring(c, p, how, at);
END $$;

-- Accepts (accept) or declines the request's pending invitation iid to a
-- direct conversation. Accepting needs the request still of the
-- enterprise's direct conversations, no block between it and any member,
-- and room. Raises P0002 for no such invitation, 22023 for one answered,
-- withdrawn or expired, 42501 when it can't join.
CREATE FUNCTION hagane_chat_direct_answer(iid uuid, accept boolean, at timestamptz) RETURNS chat_invitations
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); inv chat_invitations; v conversations;
BEGIN
  SELECT * INTO inv FROM chat_invitations x WHERE x.id = iid AND x.invitee_id = me FOR UPDATE;
  SELECT * INTO v FROM conversations x WHERE x.id = inv.conversation_id FOR UPDATE;
  IF inv.id IS NULL OR v.kind <> 'direct' OR NOT hagane_chat_person('chat.write') THEN
    RAISE EXCEPTION 'no such invitation' USING ERRCODE = 'P0002';
  END IF;
  IF inv.state <> 'pending' OR inv.expires_at <= at THEN
    RAISE EXCEPTION 'The invitation was answered, withdrawn or has expired.' USING ERRCODE = '22023';
  END IF;
  IF NOT accept THEN
    UPDATE chat_invitations SET state = 'declined', decided_at = at WHERE id = iid RETURNING * INTO inv;
    RETURN inv;
  END IF;
  IF v.deleted_at IS NOT NULL OR NOT hagane_chat_direct_eligible(me, v.enterprise_id)
     OR NOT EXISTS (SELECT 1 FROM conversation_members m WHERE m.conversation_id = v.id)
     OR EXISTS (SELECT 1 FROM conversation_members m WHERE m.conversation_id = v.id AND hagane_chat_blocked_between(m.principal_id, me)) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  IF (SELECT count(*) FROM conversation_members m WHERE m.conversation_id = v.id) >= 9 THEN
    RAISE EXCEPTION 'A direct conversation has at most nine people.' USING ERRCODE = '22023';
  END IF;
  INSERT INTO conversation_members (conversation_id, principal_id, role, joined_at, added_by) VALUES (v.id, me, 'member', at, inv.inviter_id)
  ON CONFLICT DO NOTHING;
  UPDATE chat_invitations SET state = 'accepted', decided_at = at WHERE id = iid RETURNING * INTO inv;
  RETURN inv;
END $$;

-- Withdraws pending invitation iid to a direct conversation: its inviter
-- may. Raises P0002 for none the request sent, 22023 for one answered.
CREATE FUNCTION hagane_chat_direct_withdraw(iid uuid, at timestamptz) RETURNS chat_invitations
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE inv chat_invitations;
BEGIN
  SELECT * INTO inv FROM chat_invitations x WHERE x.id = iid AND x.inviter_id = hagane_current_principal() FOR UPDATE;
  IF inv.id IS NULL OR NOT hagane_chat_person('chat.write')
     OR NOT EXISTS (SELECT 1 FROM conversations v WHERE v.id = inv.conversation_id AND v.kind = 'direct') THEN
    RAISE EXCEPTION 'no such invitation' USING ERRCODE = 'P0002';
  END IF;
  IF inv.state <> 'pending' THEN
    RAISE EXCEPTION 'The invitation was answered or withdrawn already.' USING ERRCODE = '22023';
  END IF;
  UPDATE chat_invitations SET state = 'withdrawn', decided_at = at WHERE id = iid RETURNING * INTO inv;
  RETURN inv;
END $$;

-- Takes the request out of direct conversation c, remembering that it was
-- there. When the last member leaves, its pending invitations are
-- withdrawn; the conversation and its messages stay for retention and
-- holds. Returns whether the request was a member.
CREATE FUNCTION hagane_chat_direct_leave(c uuid, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); was conversation_members;
BEGIN
  PERFORM 1 FROM conversations v WHERE v.id = c AND v.kind = 'direct' FOR UPDATE;
  IF NOT FOUND OR me IS NULL OR NOT hagane_chat_person('chat.write') THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  DELETE FROM conversation_members m WHERE m.conversation_id = c AND m.principal_id = me RETURNING * INTO was;
  IF was.principal_id IS NULL THEN
    RETURN false;
  END IF;
  INSERT INTO conversation_departures (conversation_id, principal_id, joined_at, left_at) VALUES (c, me, was.joined_at, at);
  IF NOT EXISTS (SELECT 1 FROM conversation_members m WHERE m.conversation_id = c) THEN
    UPDATE chat_invitations SET state = 'withdrawn', decided_at = at WHERE conversation_id = c AND state = 'pending';
  END IF;
  RETURN true;
END $$;

-- The request's pending invitations to direct conversations, with who is
-- in each (which the invitee can't read yet). Those from people it
-- blocked are left out.
CREATE FUNCTION hagane_chat_direct_invitations(at timestamptz)
RETURNS TABLE (id uuid, conversation_id uuid, inviter_id uuid, created_at timestamptz, expires_at timestamptz, members uuid[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT x.id, v.id, x.inviter_id, x.created_at, x.expires_at,
    ARRAY(SELECT m.principal_id FROM conversation_members m WHERE m.conversation_id = v.id ORDER BY m.joined_at, m.principal_id)
  FROM chat_invitations x JOIN conversations v ON v.id = x.conversation_id AND v.kind = 'direct' AND v.deleted_at IS NULL
  WHERE x.invitee_id = hagane_current_principal() AND x.state = 'pending' AND x.expires_at > at
    AND hagane_chat_person('chat.read') AND hagane_chat_direct_eligible(x.invitee_id, v.enterprise_id)
    AND NOT EXISTS (SELECT 1 FROM chat_blocks k WHERE k.blocker_id = x.invitee_id AND k.blocked_id = x.inviter_id)
  ORDER BY x.created_at DESC LIMIT 100
$$;

-- The pending invitations of direct conversation c, for its readers.
CREATE FUNCTION hagane_chat_direct_pending(c uuid, at timestamptz)
RETURNS TABLE (id uuid, invitee_id uuid, inviter_id uuid, created_at timestamptz, expires_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT x.id, x.invitee_id, x.inviter_id, x.created_at, x.expires_at FROM chat_invitations x
  WHERE x.conversation_id = c AND x.state = 'pending' AND x.expires_at > at AND hagane_chat_reads_direct(c)
  ORDER BY x.created_at, x.id
$$;

-- Blocks principal p for the request: a person of its enterprise, not
-- itself. Drops the pending invitations between them, either way, to
-- direct conversations. Returns whether it is new; raises P0002 for no
-- such person, 42501 when the request may not.
CREATE FUNCTION hagane_chat_block(p uuid, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); n int;
BEGIN
  IF me IS NULL OR NOT hagane_chat_person('chat.write') THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  IF p = me OR NOT EXISTS (SELECT 1 FROM principals x WHERE x.id = p AND x.deleted_at IS NULL AND x.kind = 'user'
      AND x.enterprise_id = (SELECT y.enterprise_id FROM principals y WHERE y.id = me)) THEN
    RAISE EXCEPTION 'no such person' USING ERRCODE = 'P0002';
  END IF;
  INSERT INTO chat_blocks (blocker_id, blocked_id, created_at) VALUES (me, p, at) ON CONFLICT DO NOTHING;
  GET DIAGNOSTICS n = ROW_COUNT;
  -- Declining tells the inviter only that it wasn't accepted.
  UPDATE chat_invitations x SET state = 'declined', decided_at = at
  WHERE x.state = 'pending' AND x.inviter_id = p AND x.invitee_id = me
    AND EXISTS (SELECT 1 FROM conversations v WHERE v.id = x.conversation_id AND v.kind = 'direct');
  UPDATE chat_invitations x SET state = 'withdrawn', decided_at = at
  WHERE x.state = 'pending' AND x.inviter_id = me AND x.invitee_id = p
    AND EXISTS (SELECT 1 FROM conversations v WHERE v.id = x.conversation_id AND v.kind = 'direct');
  RETURN n > 0;
END $$;

-- Unblocks principal p for the request; returns whether it was blocked.
CREATE FUNCTION hagane_chat_unblock(p uuid) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF hagane_current_principal() IS NULL OR NOT hagane_chat_person('chat.write') THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  DELETE FROM chat_blocks WHERE blocker_id = hagane_current_principal() AND blocked_id = p;
  RETURN FOUND;
END $$;

-- Whether org oid lets its repos' collaborators from outside the org take
-- part in direct conversations, for its owners to change; returns what it
-- was.
CREATE FUNCTION hagane_set_org_chat_outside_direct(oid uuid, allowed boolean) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); was boolean;
BEGIN
  IF me IS NULL OR NOT 'org.channels.admin' = ANY(hagane_request_org_perms(oid)) THEN
    RAISE EXCEPTION 'only org.channels.admin lets outside collaborators message directly' USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT chat_outside_direct INTO was FROM orgs WHERE id = oid AND deleted_at IS NULL FOR UPDATE;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such org' USING ERRCODE = 'no_data_found';
  END IF;
  UPDATE orgs SET chat_outside_direct = allowed WHERE id = oid;
  RETURN was;
END $$;

-- CH2's answer to an invitation (00184) takes a direct conversation's too,
-- as hagane_chat_direct_answer does, so listChatInvitations' entries can
-- all be answered there. Its channel part is as it was.
CREATE OR REPLACE FUNCTION hagane_chat_answer_invitation(iid uuid, accept boolean, at timestamptz) RETURNS chat_invitations
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); inv chat_invitations; v conversations;
BEGIN
  -- CH3: a direct conversation's invitation is answered by its own rules.
  IF (SELECT k.kind FROM chat_invitations x JOIN conversations k ON k.id = x.conversation_id WHERE x.id = iid AND x.invitee_id = me) = 'direct' THEN
    RETURN hagane_chat_direct_answer(iid, accept, at);
  END IF;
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
-- +goose StatementEnd

-- A blocked person's messages in direct conversations are hidden from the
-- blocker, as row security, so every read (pages, the stream, replies,
-- edits and reactions) leaves them out.
DROP POLICY chat_messages_read ON chat_messages;
CREATE POLICY chat_messages_read ON chat_messages FOR SELECT TO hagane_app
  USING (hagane_chat_reads(conversation_id) AND NOT hagane_chat_hides(conversation_id, author_id));

ALTER TABLE chat_blocks ENABLE ROW LEVEL SECURITY;
ALTER TABLE conversation_departures ENABLE ROW LEVEL SECURITY;
CREATE POLICY chat_blocks_own ON chat_blocks FOR SELECT TO hagane_app USING (blocker_id = hagane_current_principal());
GRANT SELECT ON chat_blocks TO hagane_app;

REVOKE ALL ON FUNCTION hagane_chat_direct_eligible(uuid, uuid), hagane_chat_share_org(uuid, uuid), hagane_chat_blocked_between(uuid, uuid),
  hagane_chat_direct_admits(uuid, uuid), hagane_chat_reads_direct(uuid), hagane_chat_direct_access(uuid), hagane_chat_hides(uuid, uuid),
  hagane_chat_people(uuid), hagane_chat_direct_bring(uuid, uuid, text, timestamptz), hagane_chat_start_direct(uuid[], timestamptz),
  hagane_chat_direct_add(uuid, uuid, timestamptz), hagane_chat_direct_answer(uuid, boolean, timestamptz),
  hagane_chat_direct_withdraw(uuid, timestamptz), hagane_chat_direct_leave(uuid, timestamptz), hagane_chat_direct_invitations(timestamptz),
  hagane_chat_direct_pending(uuid, timestamptz), hagane_chat_block(uuid, timestamptz), hagane_chat_unblock(uuid),
  hagane_set_org_chat_outside_direct(uuid, boolean) FROM PUBLIC;
-- The policies call hagane_chat_hides; the rest are writes and reads for
-- the handlers. Whom someone admits and who blocked whom stay inside.
GRANT EXECUTE ON FUNCTION hagane_chat_hides(uuid, uuid), hagane_chat_start_direct(uuid[], timestamptz),
  hagane_chat_direct_add(uuid, uuid, timestamptz), hagane_chat_direct_answer(uuid, boolean, timestamptz),
  hagane_chat_direct_withdraw(uuid, timestamptz), hagane_chat_direct_leave(uuid, timestamptz), hagane_chat_direct_invitations(timestamptz),
  hagane_chat_direct_pending(uuid, timestamptz), hagane_chat_block(uuid, timestamptz), hagane_chat_unblock(uuid),
  hagane_set_org_chat_outside_direct(uuid, boolean) TO hagane_app;

-- +goose Down
DROP POLICY chat_messages_read ON chat_messages;
CREATE POLICY chat_messages_read ON chat_messages FOR SELECT TO hagane_app USING (hagane_chat_reads(conversation_id));
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_chat_reads(c uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE coalesce((SELECT v.kind FROM conversations v WHERE v.id = c), 'thread')
    WHEN 'thread' THEN hagane_chat_reads_issue(c)
    WHEN 'channel' THEN hagane_chat_reads_channel(c)
    -- 'direct': CH3.
    ELSE false END
$$;

CREATE OR REPLACE FUNCTION hagane_chat_manages(c uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE coalesce((SELECT v.kind FROM conversations v WHERE v.id = c), 'thread')
    WHEN 'channel' THEN hagane_chat_manages_channel(c)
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
    ELSE '' END
$$;
CREATE OR REPLACE FUNCTION hagane_chat_answer_invitation(iid uuid, accept boolean, at timestamptz) RETURNS chat_invitations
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
-- +goose StatementEnd
DROP FUNCTION hagane_set_org_chat_outside_direct(uuid, boolean), hagane_chat_unblock(uuid), hagane_chat_block(uuid, timestamptz),
  hagane_chat_direct_pending(uuid, timestamptz), hagane_chat_direct_invitations(timestamptz), hagane_chat_direct_leave(uuid, timestamptz),
  hagane_chat_direct_withdraw(uuid, timestamptz), hagane_chat_direct_answer(uuid, boolean, timestamptz),
  hagane_chat_direct_add(uuid, uuid, timestamptz), hagane_chat_start_direct(uuid[], timestamptz),
  hagane_chat_direct_bring(uuid, uuid, text, timestamptz), hagane_chat_people(uuid), hagane_chat_hides(uuid, uuid),
  hagane_chat_direct_access(uuid), hagane_chat_reads_direct(uuid), hagane_chat_direct_admits(uuid, uuid),
  hagane_chat_blocked_between(uuid, uuid), hagane_chat_share_org(uuid, uuid), hagane_chat_direct_eligible(uuid, uuid);
DROP TABLE conversation_departures, chat_blocks;
DELETE FROM conversations WHERE kind = 'direct';
ALTER TABLE conversations DROP CONSTRAINT conversations_direct;
ALTER TABLE chat_user_settings DROP COLUMN direct_from;
ALTER TABLE orgs DROP COLUMN chat_outside_direct;
