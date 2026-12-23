-- +goose Up
-- Repo and member events (docs/design/activity.md §4, F4): a repo made,
-- forked, renamed, moved, archived or shown to others, and people added to
-- and removed from orgs, teams and repos. An org's own events have no repo:
-- they are read by what a request holds on the org.

-- What the request may do on an org, as hagane_authorize_org says of one by
-- its login: the caller's permissions there, kept to the credential's and,
-- until they've signed in as the org's SSO asks, to anyone's. None on a
-- personal org, which is no org to the API, or a deleted one.
-- +goose StatementBegin
CREATE FUNCTION hagane_request_org_perms(oid uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT a.effective FROM orgs o CROSS JOIN LATERAL hagane_authorize_org(o.login) a
    WHERE o.id = oid AND o.deleted_at IS NULL AND o.personal_principal_id IS NULL), '{}')
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_request_org_perms(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_request_org_perms(uuid) TO hagane_app;

CREATE POLICY events_read_org ON events FOR SELECT TO hagane_app
  USING (repo_id IS NULL AND org_id IS NOT NULL AND perm = ANY(hagane_request_org_perms(org_id)));

-- Writes one of these events for the request that made the change. Not a
-- plain insert: the change may have taken the caller's own access away (they
-- left a private repo, or moved it to an org they aren't in), and
-- events_append asks for some. So this is their only guard: the actor is
-- always the caller; the org (and the repo, which must be in it) their
-- enterprise's, and one they (or an agent's human) are of, unless the event is
-- their own leaving; and what reads it follows
-- from the type, as listing the same thing would, never from the caller.
-- +goose StatementBegin
CREATE FUNCTION hagane_change_event(type_ text, org_ uuid, repo_ uuid, payload_ jsonb, at_ timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ent uuid := hagane_current_enterprise();
  me uuid := hagane_current_principal();
  who uuid[]; -- the caller, and for an agent its human
  perm_ text := CASE
    WHEN type_ LIKE 'repo.%' AND repo_ IS NOT NULL THEN 'repo.metadata.read'
    WHEN type_ LIKE 'member.%' AND repo_ IS NOT NULL THEN 'repo.collaborators.read'
    WHEN type_ LIKE 'member.%' THEN 'org.members.read'
    WHEN type_ LIKE 'team\_member.%' AND repo_ IS NULL THEN 'org.teams.read' END;
BEGIN
  IF perm_ IS NULL THEN
    RAISE EXCEPTION 'hagane_change_event: not for %', type_ USING ERRCODE = '42501';
  END IF;
  IF NOT EXISTS (SELECT 1 FROM orgs WHERE id = org_ AND enterprise_id = ent AND deleted_at IS NULL)
     OR (repo_ IS NOT NULL AND NOT EXISTS (SELECT 1 FROM repos WHERE id = repo_ AND org_id = org_ AND deleted_at IS NULL)) THEN
    RAISE EXCEPTION 'hagane_change_event: not the caller''s org or repo' USING ERRCODE = '42501';
  END IF;
  -- What they hold isn't the test: anyone holds something on every org (the
  -- viewer role) and on a public repo. Being of the org is; or, for a
  -- personal repo, a role on it.
  SELECT array_remove(ARRAY[p.id, p.on_behalf_of], NULL) INTO who FROM principals p WHERE p.id = me AND p.deleted_at IS NULL;
  IF NOT EXISTS (SELECT 1 FROM unnest(who) w WHERE hagane_is_org_member(w, org_))
     AND NOT EXISTS (SELECT 1 FROM repo_grants g JOIN orgs o ON o.id = org_ AND o.personal_principal_id IS NOT NULL
       WHERE g.repo_id = repo_ AND g.principal_id = ANY(who))
     AND NOT (type_ IN ('member.removed', 'team_member.removed')
       AND coalesce(payload_->'member'->>'id' = ANY(who::text[]), false)) THEN
    RAISE EXCEPTION 'hagane_change_event: the caller is not of the org' USING ERRCODE = '42501';
  END IF;
  INSERT INTO events (enterprise_id, type, org_id, repo_id, perm, actor_id, actor_login, actor_kind, on_behalf_of, on_behalf_login, payload, at)
  SELECT ent, type_, org_, repo_, perm_, p.id, p.login, p.kind, p.on_behalf_of, coalesce(h.login, ''), payload_, at_
  FROM principals p LEFT JOIN principals h ON h.id = p.on_behalf_of
  WHERE p.id = me;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'hagane_change_event: no caller' USING ERRCODE = '42501';
  END IF;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_change_event(text, uuid, uuid, jsonb, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_change_event(text, uuid, uuid, jsonb, timestamptz) TO hagane_app;

-- The feed's indexes, now over an org's own events too. A repo's
-- (events_activity_repo) has none.
DROP INDEX events_activity_org;
DROP INDEX events_activity_actor;
DROP INDEX events_activity_behalf;
CREATE INDEX events_activity_org ON events (org_id, at DESC, enterprise_id DESC, seq DESC)
  WHERE hagane_activity_type(type);
CREATE INDEX events_activity_actor ON events (actor_id, at DESC, enterprise_id DESC, seq DESC)
  WHERE hagane_activity_type(type);
CREATE INDEX events_activity_behalf ON events (on_behalf_of, at DESC, enterprise_id DESC, seq DESC)
  WHERE hagane_activity_type(type) AND on_behalf_of IS NOT NULL;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_activity(orgs_ uuid[], repo_ uuid, actor_ uuid, in_org uuid, in_repo uuid, types_ text[],
  before_at timestamptz, before_ent uuid, before_seq bigint, lim_ integer)
RETURNS TABLE (enterprise_id uuid, seq bigint, id uuid, type text, org_id uuid, repo_id uuid, actor_id uuid,
  actor_login text, actor_kind text, on_behalf_of uuid, on_behalf_login text, payload jsonb, at timestamptz, readable boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  cap CONSTANT integer := 500;
  lim integer := least(greatest(coalesce(lim_, 30), 1), 100);
  -- One index walk, in order, for a key (%s: the condition on it).
  walk CONSTANT text := $w$(SELECT e.* FROM events e
    WHERE %s AND hagane_activity_type(e.type)
      AND ($8::uuid IS NULL OR e.org_id = $8) AND ($9::uuid IS NULL OR e.repo_id = $9) AND e.type = ANY($2) AND NOT (e.type LIKE 'push.%%' AND e.actor_id IS NULL)
      AND ($3::timestamptz IS NULL OR (e.at, e.enterprise_id, e.seq) < ($3, $4, $5))
    ORDER BY e.at DESC, e.enterprise_id DESC, e.seq DESC LIMIT $6)$w$;
  src text;
BEGIN
  IF num_nonnulls(orgs_, repo_, actor_) <> 1 THEN
    RAISE EXCEPTION 'hagane_activity: exactly one of orgs_, repo_, actor_' USING ERRCODE = '22023';
  END IF;
  IF cardinality(orgs_) > 200 THEN
    RAISE EXCEPTION 'hagane_activity: at most 200 orgs' USING ERRCODE = '22023';
  END IF;
  IF num_nulls(before_at, before_ent, before_seq) NOT IN (0, 3) THEN
    RAISE EXCEPTION 'hagane_activity: the cursor is all three or none' USING ERRCODE = '22023';
  END IF;
  -- Each org is its own walk, merged after: an index can't walk several
  -- keys in one order.
  src := CASE WHEN orgs_ IS NOT NULL
      THEN '(SELECT w.* FROM unnest($10::uuid[]) AS k(id) CROSS JOIN LATERAL ' || format(walk, 'e.org_id = k.id') || ' w)'
    WHEN repo_ IS NOT NULL THEN format(walk, 'e.repo_id = $1')
    ELSE format(walk, 'e.actor_id = $1') || ' UNION ALL ' || format(walk, 'e.on_behalf_of = $1') END;
  -- Planned on each call, with its key and cursor in hand, so each walk
  -- uses its index in order.
  RETURN QUERY EXECUTE $q$
  WITH c AS MATERIALIZED (
    SELECT * FROM ($q$ || src || $q$) e ORDER BY e.at DESC, e.enterprise_id DESC, e.seq DESC LIMIT $6
  ),
  perms AS MATERIALIZED (
    SELECT rp.repo_id, rp.perms FROM hagane_request_repos_perms((SELECT coalesce(array_agg(DISTINCT c.repo_id), '{}') FROM c WHERE c.repo_id IS NOT NULL)) rp
    JOIN repos r ON r.id = rp.repo_id AND r.deleted_at IS NULL
    JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
  ),
  -- An org's own events (no repo) are read by what the request holds there.
  org_perms AS MATERIALIZED (
    SELECT x.org_id, hagane_request_org_perms(x.org_id) AS perms FROM (SELECT DISTINCT c.org_id FROM c WHERE c.repo_id IS NULL) x
  ),
  ok AS MATERIALIZED (
    SELECT c.* FROM c LEFT JOIN perms p ON p.repo_id = c.repo_id LEFT JOIN org_perms op ON c.repo_id IS NULL AND op.org_id = c.org_id
    WHERE c.perm = ANY(coalesce(p.perms, op.perms))
    ORDER BY c.at DESC, c.enterprise_id DESC, c.seq DESC LIMIT $7
  )
  SELECT ok.enterprise_id, ok.seq, ok.id, ok.type, ok.org_id, ok.repo_id, ok.actor_id, ok.actor_login, ok.actor_kind,
    ok.on_behalf_of, ok.on_behalf_login, ok.payload, ok.at, true FROM ok
  UNION ALL
  (SELECT c.enterprise_id, c.seq, NULL::uuid, NULL::text, NULL::uuid, NULL::uuid, NULL::uuid, NULL::text, NULL::text,
    NULL::uuid, NULL::text, NULL::jsonb, c.at, false FROM c
  WHERE (SELECT count(*) FROM ok) < $7 AND (SELECT count(*) FROM c) = $6
  ORDER BY c.at, c.enterprise_id, c.seq LIMIT 1)
  $q$
  USING coalesce(repo_, actor_), types_, before_at, before_ent, before_seq, cap, lim, in_org, in_repo, coalesce(orgs_, '{}');
END $$;
-- +goose StatementEnd

-- Webhooks: an org's own events go to its hooks, with the org named. In
-- GitHub's and Gitea's formats none of these events are sent (00098).
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_webhook_fanout(lim int, now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  f record;
  upto bigint;
  made int := 0;
  n int;
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN 0; -- the worker's, never a request's
  END IF;
  FOR f IN SELECT * FROM webhook_fanout LOOP
    IF NOT pg_try_advisory_xact_lock(hashtextextended('hagane_webhook_fanout:' || f.enterprise_id::text, 0)) THEN
      CONTINUE;
    END IF;
    SELECT max(seq) INTO upto FROM (SELECT seq FROM events WHERE enterprise_id = f.enterprise_id AND seq > f.seq
      ORDER BY seq LIMIT lim) s;
    IF upto IS NULL THEN
      CONTINUE;
    END IF;
    INSERT INTO webhook_deliveries (webhook_id, enterprise_id, event_seq, event_id, event_type, next_attempt_at, created_at)
    SELECT h.id, e.enterprise_id, e.seq, e.id, e.type, now_at, now_at
    FROM events e
    JOIN webhooks h ON h.enterprise_id = e.enterprise_id AND h.active AND e.seq > h.from_seq
      AND (h.repo_id = e.repo_id OR (h.org_id IS NOT NULL AND h.org_id = e.org_id))
    WHERE e.enterprise_id = f.enterprise_id AND e.seq > f.seq AND e.seq <= upto
      AND hagane_event_matches(e.type, h.events) AND hagane_webhook_translates(h.format, e.type)
      AND h.created_by IS NOT NULL
      -- An org's own event (no repo) reaches the org's hooks only: a repo
      -- hook's repo_id never equals a null one.
      AND e.perm = ANY(CASE WHEN e.repo_id IS NOT NULL THEN hagane_effective_repo_perms(h.created_by, NULL, e.repo_id)
        ELSE hagane_principal_org_perms(h.created_by, e.org_id) END)
    ON CONFLICT (webhook_id, event_id) DO NOTHING;
    GET DIAGNOSTICS n = ROW_COUNT;
    made := made + n;
    UPDATE webhook_fanout SET seq = upto WHERE enterprise_id = f.enterprise_id;
  END LOOP;
  RETURN made;
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_webhook_due(int, timestamptz, interval);
-- +goose StatementBegin
CREATE FUNCTION hagane_webhook_due(lim int, now_at timestamptz, lease interval)
RETURNS TABLE (id uuid, webhook_id uuid, attempts int, url text, secret text, event_id uuid, seq bigint, type text,
  event_at timestamptz, actor_login text, actor_kind text, on_behalf_login text, repo_id uuid, repo_full_name text, org_id uuid, org_login text,
  payload jsonb, format text)
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH due AS (
    SELECT d.id FROM webhook_deliveries d JOIN webhooks h ON h.id = d.webhook_id AND h.active AND h.created_by IS NOT NULL
    WHERE hagane_current_principal() IS NULL AND d.state = 'pending' AND d.next_attempt_at <= now_at
    ORDER BY d.next_attempt_at, d.event_seq LIMIT lim
    FOR UPDATE OF d SKIP LOCKED
  ), claimed AS (
    UPDATE webhook_deliveries d SET next_attempt_at = now_at + lease FROM due WHERE d.id = due.id
    RETURNING d.id, d.webhook_id, d.attempts, d.enterprise_id, d.event_seq
  )
  SELECT c.id, c.webhook_id, c.attempts, h.url, h.secret, e.id, e.seq, e.type, e.at, e.actor_login, e.actor_kind,
    e.on_behalf_login, e.repo_id, coalesce(o.login || '/' || r.name, ''), e.org_id, coalesce(eo.login, ''), e.payload, h.format
  FROM claimed c
  JOIN webhooks h ON h.id = c.webhook_id
  JOIN events e ON e.enterprise_id = c.enterprise_id AND e.seq = c.event_seq
  LEFT JOIN repos r ON r.id = e.repo_id
  LEFT JOIN orgs o ON o.id = r.org_id
  LEFT JOIN orgs eo ON eo.id = e.org_id AND eo.personal_principal_id IS NULL
  ORDER BY e.seq
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_webhook_due(int, timestamptz, interval) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_webhook_due(int, timestamptz, interval) TO hagane_app;

-- +goose Down
DELETE FROM events WHERE repo_id IS NULL AND (type LIKE 'member.%' OR type LIKE 'team_member.%');
DROP FUNCTION hagane_webhook_due(int, timestamptz, interval);
-- +goose StatementBegin
CREATE FUNCTION hagane_webhook_due(lim int, now_at timestamptz, lease interval)
RETURNS TABLE (id uuid, webhook_id uuid, attempts int, url text, secret text, event_id uuid, seq bigint, type text,
  event_at timestamptz, actor_login text, actor_kind text, on_behalf_login text, repo_id uuid, repo_full_name text, payload jsonb, format text)
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH due AS (
    SELECT d.id FROM webhook_deliveries d JOIN webhooks h ON h.id = d.webhook_id AND h.active AND h.created_by IS NOT NULL
    WHERE hagane_current_principal() IS NULL AND d.state = 'pending' AND d.next_attempt_at <= now_at
    ORDER BY d.next_attempt_at, d.event_seq LIMIT lim
    FOR UPDATE OF d SKIP LOCKED
  ), claimed AS (
    UPDATE webhook_deliveries d SET next_attempt_at = now_at + lease FROM due WHERE d.id = due.id
    RETURNING d.id, d.webhook_id, d.attempts, d.enterprise_id, d.event_seq
  )
  SELECT c.id, c.webhook_id, c.attempts, h.url, h.secret, e.id, e.seq, e.type, e.at, e.actor_login, e.actor_kind,
    e.on_behalf_login, e.repo_id, coalesce(o.login || '/' || r.name, ''), e.payload, h.format
  FROM claimed c
  JOIN webhooks h ON h.id = c.webhook_id
  JOIN events e ON e.enterprise_id = c.enterprise_id AND e.seq = c.event_seq
  LEFT JOIN repos r ON r.id = e.repo_id
  LEFT JOIN orgs o ON o.id = r.org_id
  ORDER BY e.seq
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_webhook_due(int, timestamptz, interval) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_webhook_due(int, timestamptz, interval) TO hagane_app;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_webhook_fanout(lim int, now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  f record;
  upto bigint;
  made int := 0;
  n int;
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN 0; -- the worker's, never a request's
  END IF;
  FOR f IN SELECT * FROM webhook_fanout LOOP
    IF NOT pg_try_advisory_xact_lock(hashtextextended('hagane_webhook_fanout:' || f.enterprise_id::text, 0)) THEN
      CONTINUE;
    END IF;
    SELECT max(seq) INTO upto FROM (SELECT seq FROM events WHERE enterprise_id = f.enterprise_id AND seq > f.seq
      ORDER BY seq LIMIT lim) s;
    IF upto IS NULL THEN
      CONTINUE;
    END IF;
    INSERT INTO webhook_deliveries (webhook_id, enterprise_id, event_seq, event_id, event_type, next_attempt_at, created_at)
    SELECT h.id, e.enterprise_id, e.seq, e.id, e.type, now_at, now_at
    FROM events e
    JOIN webhooks h ON h.enterprise_id = e.enterprise_id AND h.active AND e.seq > h.from_seq
      AND (h.repo_id = e.repo_id OR (h.org_id IS NOT NULL AND h.org_id = e.org_id))
    WHERE e.enterprise_id = f.enterprise_id AND e.seq > f.seq AND e.seq <= upto
      AND hagane_event_matches(e.type, h.events) AND hagane_webhook_translates(h.format, e.type)
      AND h.created_by IS NOT NULL AND e.repo_id IS NOT NULL
      AND e.perm = ANY(hagane_effective_repo_perms(h.created_by, NULL, e.repo_id))
    ON CONFLICT (webhook_id, event_id) DO NOTHING;
    GET DIAGNOSTICS n = ROW_COUNT;
    made := made + n;
    UPDATE webhook_fanout SET seq = upto WHERE enterprise_id = f.enterprise_id;
  END LOOP;
  RETURN made;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_activity(orgs_ uuid[], repo_ uuid, actor_ uuid, in_org uuid, in_repo uuid, types_ text[],
  before_at timestamptz, before_ent uuid, before_seq bigint, lim_ integer)
RETURNS TABLE (enterprise_id uuid, seq bigint, id uuid, type text, org_id uuid, repo_id uuid, actor_id uuid,
  actor_login text, actor_kind text, on_behalf_of uuid, on_behalf_login text, payload jsonb, at timestamptz, readable boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  cap CONSTANT integer := 500;
  lim integer := least(greatest(coalesce(lim_, 30), 1), 100);
  -- One index walk, in order, for a key (%s: the condition on it).
  walk CONSTANT text := $w$(SELECT e.* FROM events e
    WHERE %s AND hagane_activity_type(e.type) AND e.repo_id IS NOT NULL
      AND ($8::uuid IS NULL OR e.org_id = $8) AND ($9::uuid IS NULL OR e.repo_id = $9) AND e.type = ANY($2) AND NOT (e.type LIKE 'push.%%' AND e.actor_id IS NULL)
      AND ($3::timestamptz IS NULL OR (e.at, e.enterprise_id, e.seq) < ($3, $4, $5))
    ORDER BY e.at DESC, e.enterprise_id DESC, e.seq DESC LIMIT $6)$w$;
  src text;
BEGIN
  IF num_nonnulls(orgs_, repo_, actor_) <> 1 THEN
    RAISE EXCEPTION 'hagane_activity: exactly one of orgs_, repo_, actor_' USING ERRCODE = '22023';
  END IF;
  IF cardinality(orgs_) > 200 THEN
    RAISE EXCEPTION 'hagane_activity: at most 200 orgs' USING ERRCODE = '22023';
  END IF;
  IF num_nulls(before_at, before_ent, before_seq) NOT IN (0, 3) THEN
    RAISE EXCEPTION 'hagane_activity: the cursor is all three or none' USING ERRCODE = '22023';
  END IF;
  -- Each org is its own walk, merged after: an index can't walk several
  -- keys in one order.
  src := CASE WHEN orgs_ IS NOT NULL
      THEN '(SELECT w.* FROM unnest($10::uuid[]) AS k(id) CROSS JOIN LATERAL ' || format(walk, 'e.org_id = k.id') || ' w)'
    WHEN repo_ IS NOT NULL THEN format(walk, 'e.repo_id = $1')
    ELSE format(walk, 'e.actor_id = $1') || ' UNION ALL ' || format(walk, 'e.on_behalf_of = $1') END;
  -- Planned on each call, with its key and cursor in hand, so each walk
  -- uses its index in order.
  RETURN QUERY EXECUTE $q$
  WITH c AS MATERIALIZED (
    SELECT * FROM ($q$ || src || $q$) e ORDER BY e.at DESC, e.enterprise_id DESC, e.seq DESC LIMIT $6
  ),
  perms AS MATERIALIZED (
    SELECT rp.repo_id, rp.perms FROM hagane_request_repos_perms((SELECT coalesce(array_agg(DISTINCT c.repo_id), '{}') FROM c)) rp
    JOIN repos r ON r.id = rp.repo_id AND r.deleted_at IS NULL
    JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
  ),
  ok AS MATERIALIZED (
    SELECT c.* FROM c JOIN perms p ON p.repo_id = c.repo_id AND c.perm = ANY(p.perms)
    ORDER BY c.at DESC, c.enterprise_id DESC, c.seq DESC LIMIT $7
  )
  SELECT ok.enterprise_id, ok.seq, ok.id, ok.type, ok.org_id, ok.repo_id, ok.actor_id, ok.actor_login, ok.actor_kind,
    ok.on_behalf_of, ok.on_behalf_login, ok.payload, ok.at, true FROM ok
  UNION ALL
  (SELECT c.enterprise_id, c.seq, NULL::uuid, NULL::text, NULL::uuid, NULL::uuid, NULL::uuid, NULL::text, NULL::text,
    NULL::uuid, NULL::text, NULL::jsonb, c.at, false FROM c
  WHERE (SELECT count(*) FROM ok) < $7 AND (SELECT count(*) FROM c) = $6
  ORDER BY c.at, c.enterprise_id, c.seq LIMIT 1)
  $q$
  USING coalesce(repo_, actor_), types_, before_at, before_ent, before_seq, cap, lim, in_org, in_repo, coalesce(orgs_, '{}');
END $$;
-- +goose StatementEnd
DROP INDEX events_activity_org;
DROP INDEX events_activity_actor;
DROP INDEX events_activity_behalf;
CREATE INDEX events_activity_org ON events (org_id, at DESC, enterprise_id DESC, seq DESC)
  WHERE hagane_activity_type(type) AND repo_id IS NOT NULL;
CREATE INDEX events_activity_actor ON events (actor_id, at DESC, enterprise_id DESC, seq DESC)
  WHERE hagane_activity_type(type) AND repo_id IS NOT NULL;
CREATE INDEX events_activity_behalf ON events (on_behalf_of, at DESC, enterprise_id DESC, seq DESC)
  WHERE hagane_activity_type(type) AND repo_id IS NOT NULL AND on_behalf_of IS NOT NULL;
DROP POLICY events_read_org ON events;
DROP FUNCTION hagane_change_event(text, uuid, uuid, jsonb, timestamptz);
DROP FUNCTION hagane_request_org_perms(uuid);
