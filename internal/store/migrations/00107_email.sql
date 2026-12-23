-- +goose Up
-- Email (docs/design/collaboration.md §6): what reaches an inbox (00103) is
-- also mailed, if its reader wants that reason mailed. It waits two
-- minutes, and is dropped if it's read meanwhile.

-- A person's address is their identity provider's: SCIM's (scim_users), or
-- the verified one of their last OIDC sign-in, kept here. Nobody types one.
ALTER TABLE external_identities ADD COLUMN email text NOT NULL DEFAULT '';

-- What an org's mail says: link is who, where and why; full adds the title
-- and the text. Confidential issues are link whatever this is.
ALTER TABLE orgs ADD COLUMN email_content text NOT NULL DEFAULT 'link' CHECK (email_content IN ('link', 'full'));

-- The reasons someone wants mailed; no row is the default
-- (hagane_email_reasons).
CREATE TABLE email_preferences (
  principal_id uuid PRIMARY KEY REFERENCES principals(id) ON DELETE CASCADE,
  reasons      text[] NOT NULL CHECK (reasons <@ ARRAY['mention', 'team_mention', 'review_requested', 'assigned', 'author', 'participating', 'subscribed', 'watching'])
);
ALTER TABLE email_preferences ENABLE ROW LEVEL SECURITY;
CREATE POLICY email_preferences_own ON email_preferences FOR ALL TO hagane_app
  USING (principal_id = hagane_current_principal()) WITH CHECK (principal_id = hagane_current_principal());
GRANT SELECT, INSERT, UPDATE, DELETE ON email_preferences TO hagane_app;

-- What is to be mailed, one row for each thing that happened. What is due
-- for one person and thread goes in one message. No text is kept: it's read
-- when it's sent.
CREATE TABLE email_queue (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  seq          bigint GENERATED ALWAYS AS IDENTITY,
  principal_id uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
  issue_id     uuid NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
  reason       text NOT NULL,
  event        text NOT NULL,
  actor_id     uuid REFERENCES principals(id) ON DELETE SET NULL,
  part         text NOT NULL,
  part_id      uuid,
  due_at       timestamptz NOT NULL,
  attempts     int NOT NULL DEFAULT 0
);
CREATE INDEX email_queue_due ON email_queue (due_at);
CREATE INDEX email_queue_thread ON email_queue (principal_id, issue_id);
CREATE INDEX email_queue_issue ON email_queue (issue_id);
ALTER TABLE email_queue ENABLE ROW LEVEL SECURITY;

-- The token of the link that mutes one thread for one person, and does
-- nothing else.
CREATE TABLE email_unsubscribes (
  token        uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  principal_id uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
  issue_id     uuid NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
  UNIQUE (principal_id, issue_id)
);
CREATE INDEX email_unsubscribes_issue ON email_unsubscribes (issue_id);
ALTER TABLE email_unsubscribes ENABLE ROW LEVEL SECURITY;

-- +goose StatementBegin
CREATE FUNCTION hagane_email_reasons(p uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT reasons FROM email_preferences WHERE principal_id = p),
    ARRAY['mention', 'team_mention', 'review_requested', 'assigned'])
$$;

-- Queues each notification its reader wants mailed. It fires before the
-- insert, so for one that turns into an update as well (hagane_notify's ON
-- CONFLICT), and sees the reason of this event rather than the row's, which
-- keeps an older and more personal one.
CREATE FUNCTION hagane_email_enqueue() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.state = 'unread' AND NEW.reason = ANY(hagane_email_reasons(NEW.principal_id))
     AND EXISTS (SELECT 1 FROM principals WHERE id = NEW.principal_id AND kind = 'user' AND deleted_at IS NULL) THEN
    INSERT INTO email_queue (principal_id, issue_id, reason, event, actor_id, part, part_id, due_at)
    VALUES (NEW.principal_id, NEW.issue_id, NEW.reason, NEW.event, NEW.actor_id, NEW.part, NEW.part_id, NEW.updated_at + interval '2 minutes');
  END IF;
  RETURN NEW;
END $$;

-- What was read isn't mailed.
CREATE FUNCTION hagane_email_read() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM email_queue WHERE principal_id = NEW.principal_id AND issue_id = NEW.issue_id;
  RETURN NULL;
END $$;

-- Where to mail p about what is in org oid, or ''. An org that requires a
-- sign-in provider has its mail sent only to the address that provider
-- gives.
CREATE FUNCTION hagane_email_address(p uuid, oid uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH need AS (SELECT (SELECT sso_provider_id FROM orgs WHERE id = oid) AS idp)
  SELECT coalesce((
    SELECT a.email FROM (
      SELECT e->>'value' AS email, 0 AS src, coalesce(e->>'primary', '') <> 'true' AS secondary, u.provider_id, n.n
      FROM scim_users u CROSS JOIN LATERAL jsonb_array_elements(u.emails) WITH ORDINALITY n(e, n) WHERE u.principal_id = p
      UNION ALL
      SELECT x.email, 1, false, x.provider_id, 0 FROM external_identities x WHERE x.principal_id = p
    ) a JOIN identity_providers ip ON ip.id = a.provider_id AND ip.disabled_at IS NULL
    CROSS JOIN need
    WHERE coalesce(a.email, '') <> '' AND (need.idp IS NULL OR need.idp = a.provider_id)
    ORDER BY a.src, a.secondary, a.provider_id, a.n LIMIT 1), '')
$$;

-- The request's own address and the reasons it wants mailed.
CREATE FUNCTION hagane_my_email() RETURNS TABLE (address text, reasons text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT hagane_email_address(hagane_current_principal(), NULL), hagane_email_reasons(hagane_current_principal())
$$;

-- Keeps the address an OIDC sign-in gave, '' for none it verified.
CREATE FUNCTION hagane_login_email(provider uuid, sub text, address text) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE external_identities SET email = address WHERE provider_id = provider AND subject = sub AND email <> address
$$;

-- Takes the next message due: its rows, one for each thing that happened.
-- They're put off as if sending had failed, so a sender that dies leaves
-- them to be tried again; hagane_email_done removes them. Rows whose reader
-- may no longer read the thread, muted it, or has no address are dropped.
CREATE FUNCTION hagane_email_take(now_at timestamptz)
RETURNS TABLE (id uuid, reason text, event text, actor text, part text, part_id uuid, text_ text, address text, token uuid,
  issue_id uuid, owner text, repo text, number bigint, kind text, title text, confidential boolean)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE q email_queue; i issues; r repos; o orgs; addr text; tok uuid; full_ boolean;
BEGIN
  PERFORM hagane_worker_only();
  -- One at a time, so two servers don't each take part of a message.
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
    -- The title and the text leave the database only when they may be sent.
    full_ := o.email_content = 'full' AND NOT i.confidential;
    RETURN QUERY SELECT e.id, e.reason, e.event, coalesce((SELECT a.login FROM principals a WHERE a.id = e.actor_id), ''), e.part, e.part_id,
      CASE WHEN NOT full_ THEN ''
        WHEN e.part = 'comment' THEN (SELECT c.body FROM issue_comments c WHERE c.id = e.part_id)
        WHEN e.part = 'line' THEN (SELECT l.body FROM pull_review_comments l WHERE l.id = e.part_id)
        WHEN e.part = 'review' THEN (SELECT v.body FROM pull_reviews v WHERE v.id = e.part_id)
        WHEN e.event IN ('issue.opened', 'pull.opened', 'issue.edited', 'pull.edited') THEN i.body
        ELSE '' END,
      addr, tok, i.id, o.login, r.name, i.number::bigint, i.kind, CASE WHEN full_ THEN i.title ELSE '' END, i.confidential
    FROM email_queue e WHERE e.principal_id = q.principal_id AND e.issue_id = i.id ORDER BY e.seq;
    RETURN;
  END LOOP;
END $$;

-- Removes rows that were sent, or never will be.
CREATE FUNCTION hagane_email_done(ids uuid[]) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  DELETE FROM email_queue WHERE id = ANY(ids);
END $$;

-- Empties the queue, on a server that sends no mail.
CREATE FUNCTION hagane_email_discard() RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  DELETE FROM email_queue;
END $$;

-- Mutes the thread tok is for, for the person it was mailed to; false when
-- it is no such token. Whoever holds the link needn't be signed in.
CREATE FUNCTION hagane_email_unsubscribe(tok uuid, ip text, ua text, now_at timestamptz) RETURNS boolean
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

-- What org oid's mail says; it returns what it was.
CREATE FUNCTION hagane_set_org_email(oid uuid, content text) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); was text;
BEGIN
  IF me IS NULL OR NOT 'org.email.write' = ANY(hagane_principal_org_perms(me, oid)) THEN
    RAISE EXCEPTION 'only org.email.write sets what an org''s mail says' USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT email_content INTO was FROM orgs WHERE id = oid AND deleted_at IS NULL FOR UPDATE;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such org' USING ERRCODE = 'no_data_found';
  END IF;
  UPDATE orgs SET email_content = content WHERE id = oid;
  RETURN was;
END $$;
-- +goose StatementEnd
CREATE TRIGGER notifications_email BEFORE INSERT ON notifications FOR EACH ROW EXECUTE FUNCTION hagane_email_enqueue();
CREATE TRIGGER notifications_email_read AFTER UPDATE OF state ON notifications FOR EACH ROW
  WHEN (NEW.state <> 'unread') EXECUTE FUNCTION hagane_email_read();

REVOKE ALL ON FUNCTION hagane_email_reasons(uuid), hagane_email_enqueue(), hagane_email_read(), hagane_email_address(uuid, uuid),
  hagane_my_email(), hagane_login_email(uuid, text, text), hagane_email_take(timestamptz), hagane_email_done(uuid[]), hagane_email_discard(),
  hagane_email_unsubscribe(uuid, text, text, timestamptz), hagane_set_org_email(uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_my_email(), hagane_login_email(uuid, text, text), hagane_email_take(timestamptz), hagane_email_done(uuid[]),
  hagane_email_discard(), hagane_email_unsubscribe(uuid, text, text, timestamptz), hagane_set_org_email(uuid, text) TO hagane_app;

-- The unsubscribe link's path (as 00084).
INSERT INTO namespaces (name, kind, owner_id) VALUES ('unsubscribe', 'reserved', '00000000-0000-0000-0000-000000000000')
ON CONFLICT (name) DO NOTHING;

-- +goose Down
DELETE FROM namespaces WHERE kind = 'reserved' AND name = 'unsubscribe';
DROP TRIGGER notifications_email_read ON notifications;
DROP TRIGGER notifications_email ON notifications;
DROP FUNCTION hagane_set_org_email(uuid, text);
DROP FUNCTION hagane_email_unsubscribe(uuid, text, text, timestamptz);
DROP FUNCTION hagane_email_discard();
DROP FUNCTION hagane_email_done(uuid[]);
DROP FUNCTION hagane_email_take(timestamptz);
DROP FUNCTION hagane_login_email(uuid, text, text);
DROP FUNCTION hagane_my_email();
DROP FUNCTION hagane_email_address(uuid, uuid);
DROP FUNCTION hagane_email_read();
DROP FUNCTION hagane_email_enqueue();
DROP FUNCTION hagane_email_reasons(uuid);
DROP TABLE email_unsubscribes;
DROP TABLE email_queue;
DROP TABLE email_preferences;
ALTER TABLE orgs DROP COLUMN email_content;
ALTER TABLE external_identities DROP COLUMN email;
