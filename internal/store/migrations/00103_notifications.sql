-- +goose Up
-- The inbox (docs/design/collaboration.md §3): one row per person and issue
-- or pull request, made by a worker that follows the outbox (00035). A row
-- keeps no title or text: those are read live, under RLS, so a thread its
-- reader may no longer see isn't listed.
CREATE TABLE notifications (
  principal_id uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
  issue_id     uuid NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
  reason       text NOT NULL,
  state        text NOT NULL DEFAULT 'unread' CHECK (state IN ('unread', 'read', 'done')),
  -- The newest thing that happened: its event type, who did it, and the
  -- comment, review or line comment it was, if one.
  event        text NOT NULL,
  actor_id     uuid REFERENCES principals(id) ON DELETE SET NULL,
  part         text NOT NULL DEFAULT '' CHECK (part IN ('', 'comment', 'review', 'line')),
  part_id      uuid,
  updated_at   timestamptz NOT NULL,
  PRIMARY KEY (principal_id, issue_id),
  CHECK ((part = '') = (part_id IS NULL))
);
CREATE INDEX notifications_inbox ON notifications (principal_id, updated_at DESC, issue_id DESC);
CREATE INDEX notifications_unread ON notifications (principal_id, updated_at DESC) WHERE state = 'unread';
CREATE INDEX notifications_issue ON notifications (issue_id);

-- What someone chose for a thread or a repo; no row is the default.
CREATE TABLE issue_subscriptions (
  principal_id uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
  issue_id     uuid NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
  level        text NOT NULL CHECK (level IN ('subscribed', 'muted')),
  at           timestamptz NOT NULL,
  PRIMARY KEY (principal_id, issue_id)
);
CREATE INDEX issue_subscriptions_issue ON issue_subscriptions (issue_id);
CREATE TABLE repo_subscriptions (
  principal_id uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
  repo_id      uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  level        text NOT NULL CHECK (level IN ('watching', 'ignored')),
  at           timestamptz NOT NULL,
  PRIMARY KEY (principal_id, repo_id)
);
CREATE INDEX repo_subscriptions_repo ON repo_subscriptions (repo_id);

ALTER TABLE notifications ENABLE ROW LEVEL SECURITY;
CREATE POLICY notifications_own ON notifications FOR SELECT TO hagane_app USING (principal_id = hagane_current_principal());
CREATE POLICY notifications_mark ON notifications FOR UPDATE TO hagane_app
  USING (principal_id = hagane_current_principal()) WITH CHECK (principal_id = hagane_current_principal());
GRANT SELECT, UPDATE (state) ON notifications TO hagane_app;

ALTER TABLE issue_subscriptions ENABLE ROW LEVEL SECURITY;
CREATE POLICY issue_subscriptions_own ON issue_subscriptions FOR ALL TO hagane_app
  USING (principal_id = hagane_current_principal())
  WITH CHECK (principal_id = hagane_current_principal() AND EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id));
GRANT SELECT, INSERT, UPDATE, DELETE ON issue_subscriptions TO hagane_app;

ALTER TABLE repo_subscriptions ENABLE ROW LEVEL SECURITY;
CREATE POLICY repo_subscriptions_own ON repo_subscriptions FOR ALL TO hagane_app
  USING (principal_id = hagane_current_principal())
  WITH CHECK (principal_id = hagane_current_principal() AND EXISTS (SELECT 1 FROM repos r WHERE r.id = repo_id));
GRANT SELECT, INSERT, UPDATE, DELETE ON repo_subscriptions TO hagane_app;

CREATE TABLE notification_cursors (
  enterprise_id uuid PRIMARY KEY REFERENCES enterprises ON DELETE CASCADE,
  seq           bigint NOT NULL
);
ALTER TABLE notification_cursors ENABLE ROW LEVEL SECURITY;

-- +goose StatementBegin
-- The next events of each enterprise after the notifier's cursor, with a
-- payload only for those of types. An enterprise seen for the first time
-- starts at its latest event.
CREATE FUNCTION hagane_notify_events(types text[], lim int)
RETURNS TABLE (enterprise_id uuid, seq bigint, type text, repo_id uuid, actor_id uuid, payload jsonb, at timestamptz)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO notification_cursors (enterprise_id, seq)
  SELECT e.id, coalesce((SELECT max(v.seq) FROM events v WHERE v.enterprise_id = e.id), 0) FROM enterprises e
  ON CONFLICT DO NOTHING;
  RETURN QUERY SELECT x.enterprise_id, x.seq, x.type, x.repo_id, x.actor_id,
    CASE WHEN x.type = ANY(types) AND x.repo_id IS NOT NULL THEN x.payload END, x.at
  FROM notification_cursors c CROSS JOIN LATERAL (
    SELECT v.* FROM events v WHERE v.enterprise_id = c.enterprise_id AND v.seq > c.seq ORDER BY v.seq LIMIT lim) x
  ORDER BY x.enterprise_id, x.seq;
END $$;

-- Moves the cursor to upto; false if it is there or past it already.
CREATE FUNCTION hagane_notify_advance(eid uuid, upto bigint) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE notification_cursors c SET seq = upto WHERE c.enterprise_id = eid AND c.seq < upto;
  RETURN FOUND;
END $$;

-- The bodies of a submitted review's line comments, for what they mention:
-- its event carries only the review's own.
CREATE FUNCTION hagane_notify_review_texts(rid uuid) RETURNS SETOF text
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT l.body FROM pull_review_comments l WHERE l.review_id = rid AND NOT l.pending AND l.deleted_at IS NULL ORDER BY l.pos;
END $$;

-- Whether p may read an issue or pull request and, in it, the comment,
-- review or line comment part_id (part says which; '' is none). Everything
-- that tells someone of a thread they didn't ask for goes through this.
CREATE FUNCTION hagane_reads_thread(p uuid, iid uuid, part text, part_id uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM issues i JOIN repos r ON r.id = i.repo_id AND r.deleted_at IS NULL
    JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
    WHERE i.id = iid AND i.deleted_at IS NULL AND hagane_reads_kind(hagane_effective_repo_perms(p, NULL, i.repo_id), i.kind))
$$;

-- The people in live teams tids and the teams below them. Bots and agents
-- aren't paged through a team.
CREATE FUNCTION hagane_team_people(tids uuid[]) RETURNS SETOF uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH RECURSIVE below(team_id, n) AS (
    SELECT t.id, 1 FROM teams t WHERE t.id = ANY(tids) AND t.deleted_at IS NULL
    UNION
    SELECT c.id, below.n + 1 FROM below JOIN teams c ON c.parent_id = below.team_id AND c.deleted_at IS NULL
    WHERE below.n < 16
  )
  SELECT DISTINCT m.principal_id FROM below JOIN team_membership m ON m.team_id = below.team_id
  JOIN principals p ON p.id = m.principal_id AND p.deleted_at IS NULL AND p.kind = 'user'
$$;

-- Reasons, the most personal first.
CREATE FUNCTION hagane_reason_rank(reason text) RETURNS int
LANGUAGE sql IMMUTABLE AS $$
  SELECT array_position(ARRAY['mention', 'team_mention', 'review_requested', 'assigned', 'author', 'participating', 'subscribed', 'watching'], reason)
$$;

-- Notifies people of event seq_ of enterprise eid, once: it moves the
-- cursor too. The thread is issue number num of repo rid.
--   people, teams   whom its text newly mentions: logins, and org/slug, in
--                   lower case
--   assignee, reviewer, review_team   whom it asked, by login or slug
--   opened          also the thread's assignees and requested reviewers
--   everyone        also its author, who took part, and who subscribed
-- Not whoever did it, nor who can't read it, muted it or ignores the repo.
-- Bots and agents are told only when named, assigned or asked.
CREATE FUNCTION hagane_notify(eid uuid, seq_ bigint, rid uuid, num bigint, actor uuid, typ text, part_ text, part_id_ uuid,
  people text[], teams_ text[], assignee text, reviewer text, review_team text, opened boolean, everyone boolean, now_at timestamptz)
RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i issues; oid uuid; pages boolean; n int;
BEGIN
  IF NOT hagane_notify_advance(eid, seq_) THEN RETURN 0; END IF;
  SELECT s.* INTO i FROM issues s WHERE s.repo_id = rid AND s.number = num AND s.deleted_at IS NULL;
  IF NOT FOUND THEN RETURN 0; END IF;
  SELECT r.org_id INTO oid FROM repos r WHERE r.id = rid;
  -- Only people and bots of the repo's enterprise page a team: not an agent,
  -- whose text someone else may have steered, nor a passer-by.
  pages := EXISTS (SELECT 1 FROM principals a JOIN repos r ON r.id = rid AND r.enterprise_id = a.enterprise_id
    WHERE a.id = actor AND a.kind <> 'agent');
  WITH cand(pid, reason) AS (
    SELECT p.id, 'mention' FROM principals p WHERE lower(p.login) = ANY(people)
    UNION ALL
    SELECT hagane_team_people(ARRAY(SELECT t.id FROM teams t JOIN orgs o ON o.id = t.org_id
      WHERE t.org_id = oid AND t.deleted_at IS NULL AND lower(o.login) || '/' || t.slug = ANY(teams_))), 'team_mention'
    WHERE pages AND cardinality(teams_) > 0
    UNION ALL
    SELECT p.id, 'review_requested' FROM principals p WHERE reviewer <> '' AND lower(p.login) = lower(reviewer)
    UNION ALL
    SELECT hagane_team_people(ARRAY(SELECT t.id FROM teams t WHERE t.org_id = oid AND t.slug = lower(review_team))), 'review_requested'
    WHERE review_team <> ''
    UNION ALL
    SELECT q.principal_id, 'review_requested' FROM pull_review_requests q WHERE opened AND q.issue_id = i.id
    UNION ALL
    SELECT hagane_team_people(ARRAY(SELECT q.team_id FROM pull_review_team_requests q WHERE q.issue_id = i.id)), 'review_requested'
    WHERE opened
    UNION ALL
    SELECT p.id, 'assigned' FROM principals p WHERE assignee <> '' AND lower(p.login) = lower(assignee)
    UNION ALL
    SELECT a.principal_id, 'assigned' FROM issue_assignees a WHERE opened AND a.issue_id = i.id
    UNION ALL
    SELECT unnest(ARRAY[i.author_id, i.on_behalf_of]), 'author' WHERE everyone
    UNION ALL
    SELECT unnest(ARRAY[c.author_id, c.on_behalf_of]), 'participating' FROM issue_comments c
    WHERE everyone AND c.issue_id = i.id AND c.deleted_at IS NULL
    UNION ALL
    SELECT unnest(ARRAY[v.author_id, v.on_behalf_of]), 'participating' FROM pull_reviews v
    WHERE everyone AND v.issue_id = i.id AND v.state <> 'pending'
    UNION ALL
    SELECT unnest(ARRAY[l.author_id, l.on_behalf_of]), 'participating' FROM pull_review_comments l
    WHERE everyone AND l.issue_id = i.id AND NOT l.pending AND l.deleted_at IS NULL
    UNION ALL
    SELECT a.principal_id, 'participating' FROM issue_assignees a WHERE everyone AND a.issue_id = i.id
    UNION ALL
    SELECT s.principal_id, 'subscribed' FROM issue_subscriptions s WHERE everyone AND s.issue_id = i.id AND s.level = 'subscribed'
    UNION ALL
    SELECT s.principal_id, 'watching' FROM repo_subscriptions s WHERE everyone AND s.repo_id = rid AND s.level = 'watching'
  ),
  best AS MATERIALIZED (
    SELECT DISTINCT ON (c.pid) c.pid, c.reason
    FROM cand c JOIN principals p ON p.id = c.pid AND p.deleted_at IS NULL
      AND (p.kind = 'user' OR c.reason IN ('mention', 'review_requested', 'assigned'))
    LEFT JOIN issue_subscriptions s ON s.principal_id = c.pid AND s.issue_id = i.id
    LEFT JOIN repo_subscriptions w ON w.principal_id = c.pid AND w.repo_id = rid
    WHERE c.pid IS DISTINCT FROM actor AND s.level IS DISTINCT FROM 'muted'
      AND (w.level IS DISTINCT FROM 'ignored' OR s.level = 'subscribed')
    ORDER BY c.pid, hagane_reason_rank(c.reason)
  )
  INSERT INTO notifications AS x (principal_id, issue_id, reason, event, actor_id, part, part_id, updated_at)
  SELECT b.pid, i.id, b.reason, typ, (SELECT a.id FROM principals a WHERE a.id = actor), part_, part_id_, now_at
  FROM best b WHERE hagane_reads_thread(b.pid, i.id, part_, part_id_)
  ON CONFLICT (principal_id, issue_id) DO UPDATE SET
    -- What wasn't read yet keeps the more personal reason.
    reason = CASE WHEN x.state = 'unread' AND hagane_reason_rank(x.reason) < hagane_reason_rank(excluded.reason)
      THEN x.reason ELSE excluded.reason END,
    state = 'unread', event = excluded.event, actor_id = excluded.actor_id, part = excluded.part, part_id = excluded.part_id,
    updated_at = excluded.updated_at;
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n;
END $$;

-- Whom the request may mention in repo rid, by the start of a login or a
-- word of a name: principals and teams of the repo's enterprise that can
-- read its issues. Someone from outside the enterprise is given none.
CREATE FUNCTION hagane_mentionable(rid uuid, term text, lim int) RETURNS TABLE (login text, name text, kind text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH r AS (
    SELECT x.* FROM repos x WHERE x.id = rid AND x.enterprise_id = hagane_current_enterprise()
      AND 'repo.issues.read' = ANY(hagane_request_repo_perms(rid))
  ),
  f AS (SELECT lower(replace(replace(replace(term, '\', '\\'), '%', '\%'), '_', '\_')) AS t),
  c AS MATERIALIZED (
    SELECT p.id, p.login, p.display_name, p.kind FROM r CROSS JOIN f
    JOIN principals p ON p.enterprise_id = r.enterprise_id AND p.deleted_at IS NULL
      AND (lower(p.login) LIKE f.t || '%' OR lower(p.display_name) LIKE f.t || '%' OR lower(p.display_name) LIKE '% ' || f.t || '%')
    ORDER BY lower(p.login) LIMIT 200
  )
  (SELECT c.login, c.display_name, c.kind FROM c
   WHERE 'repo.issues.read' = ANY(hagane_effective_repo_perms(c.id, NULL, rid)) ORDER BY lower(c.login) LIMIT lim)
  UNION ALL
  (SELECT o.login || '/' || t.slug, t.name, 'team' FROM r CROSS JOIN f JOIN orgs o ON o.id = r.org_id
   JOIN teams t ON t.org_id = o.id AND t.deleted_at IS NULL
     AND (t.slug LIKE f.t || '%' OR lower(t.name) LIKE f.t || '%' OR lower(o.login) || '/' || t.slug LIKE f.t || '%')
   ORDER BY t.slug LIMIT lim)
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_notify_events(text[], int), hagane_notify_advance(uuid, bigint), hagane_reads_thread(uuid, uuid, text, uuid),
  hagane_notify_review_texts(uuid),
  hagane_team_people(uuid[]), hagane_notify(uuid, bigint, uuid, bigint, uuid, text, text, uuid, text[], text[], text, text, text, boolean, boolean, timestamptz),
  hagane_mentionable(uuid, text, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_notify_events(text[], int), hagane_notify_advance(uuid, bigint), hagane_notify_review_texts(uuid),
  hagane_notify(uuid, bigint, uuid, bigint, uuid, text, text, uuid, text[], text[], text, text, text, boolean, boolean, timestamptz),
  hagane_mentionable(uuid, text, int) TO hagane_app;

-- The inbox's page (as 00084).
INSERT INTO namespaces (name, kind, owner_id) VALUES ('notifications', 'reserved', '00000000-0000-0000-0000-000000000000')
ON CONFLICT (name) DO NOTHING;

-- +goose Down
DELETE FROM namespaces WHERE kind = 'reserved' AND name = 'notifications';
DROP FUNCTION hagane_mentionable(uuid, text, int);
DROP FUNCTION hagane_notify(uuid, bigint, uuid, bigint, uuid, text, text, uuid, text[], text[], text, text, text, boolean, boolean, timestamptz);
DROP FUNCTION hagane_reason_rank(text);
DROP FUNCTION hagane_team_people(uuid[]);
DROP FUNCTION hagane_reads_thread(uuid, uuid, text, uuid);
DROP FUNCTION hagane_notify_review_texts(uuid);
DROP FUNCTION hagane_notify_advance(uuid, bigint);
DROP FUNCTION hagane_notify_events(text[], int);
DROP TABLE notification_cursors;
DROP TABLE repo_subscriptions;
DROP TABLE issue_subscriptions;
DROP TABLE notifications;
