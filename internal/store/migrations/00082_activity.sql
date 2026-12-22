-- +goose Up
-- The activity feed (docs/design/activity.md): an org's, a user's or a
-- repo's events, newest first, read from the outbox (00035). It adds no
-- table. These are the feed's indexes and the function that reads them.

-- The event types a feed shows (activity.md §3). The Go list
-- (server.activityTypes) must match it, and TestActivityTypes checks
-- they do. Types not emitted yet (repo.*, member.*, release.*) are listed
-- already, so adding their emitters needs no new index.
-- +goose StatementBegin
CREATE FUNCTION hagane_activity_type(t text) RETURNS boolean
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
  SELECT t IN ('issue.opened', 'issue.closed', 'issue.reopened', 'issue_comment.created',
    'pull.opened', 'pull.closed', 'pull.reopened', 'pull.merged', 'pull.ready_for_review', 'pull_review.submitted',
    'push.created', 'push.updated', 'push.deleted',
    'repo.created', 'repo.forked', 'repo.renamed', 'repo.transferred', 'repo.visibility_changed', 'repo.archived', 'repo.unarchived',
    'member.added', 'member.removed', 'member.role_changed', 'team_member.added', 'team_member.removed',
    'release.published')
$$;
-- +goose StatementEnd

-- Newest first, by (at, enterprise_id, seq): seq orders one enterprise's
-- events, and a user acts in other enterprises' public repos.
CREATE INDEX events_activity_org ON events (org_id, at DESC, enterprise_id DESC, seq DESC)
  WHERE hagane_activity_type(type) AND repo_id IS NOT NULL;
CREATE INDEX events_activity_repo ON events (repo_id, at DESC, enterprise_id DESC, seq DESC)
  WHERE hagane_activity_type(type) AND repo_id IS NOT NULL;
CREATE INDEX events_activity_actor ON events (actor_id, at DESC, enterprise_id DESC, seq DESC)
  WHERE hagane_activity_type(type) AND repo_id IS NOT NULL;
-- An agent's events are its human's too, on their profile.
CREATE INDEX events_activity_behalf ON events (on_behalf_of, at DESC, enterprise_id DESC, seq DESC)
  WHERE hagane_activity_type(type) AND repo_id IS NOT NULL AND on_behalf_of IS NOT NULL;

-- A page of a feed: one of org_, repo_ or actor_ says whose, and in_org
-- and in_repo, when set, keep only that org's or repo's (an actor's feed
-- in one org or repo). It reads up
-- to 500 candidates after the cursor (before_*) by those indexes, works
-- out what the request may read on their repos once
-- (hagane_request_repos_perms, as RLS would per row), and returns the
-- readable ones, at most lim_. An event is readable when the request
-- holds its perm on its repo, and neither the repo nor its org is
-- deleted. When fewer than lim_ are readable among 500 candidates, the
-- last candidate comes back too, with readable false and nothing but its
-- cursor, so the reader can go on from there.
-- A push with no actor is Hagane's own write (a merge from the API or the
-- merge queue), which its pull.merged already tells of.
-- +goose StatementBegin
CREATE FUNCTION hagane_activity(org_ uuid, repo_ uuid, actor_ uuid, in_org uuid, in_repo uuid, types_ text[],
  before_at timestamptz, before_ent uuid, before_seq bigint, lim_ integer)
RETURNS TABLE (enterprise_id uuid, seq bigint, id uuid, type text, org_id uuid, repo_id uuid, actor_id uuid,
  actor_login text, actor_kind text, on_behalf_of uuid, on_behalf_login text, payload jsonb, at timestamptz, readable boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  cap CONSTANT integer := 500;
  lim integer := least(greatest(coalesce(lim_, 30), 1), 100);
  -- One index walk, in order, for a key column ($1 is the key).
  walk CONSTANT text := $w$(SELECT e.* FROM events e
    WHERE e.%I = $1 AND hagane_activity_type(e.type) AND e.repo_id IS NOT NULL
      AND ($8::uuid IS NULL OR e.org_id = $8) AND ($9::uuid IS NULL OR e.repo_id = $9) AND e.type = ANY($2) AND NOT (e.type LIKE 'push.%%' AND e.actor_id IS NULL)
      AND ($3::timestamptz IS NULL OR (e.at, e.enterprise_id, e.seq) < ($3, $4, $5))
    ORDER BY e.at DESC, e.enterprise_id DESC, e.seq DESC LIMIT $6)$w$;
  src text;
BEGIN
  IF num_nonnulls(org_, repo_, actor_) <> 1 THEN
    RAISE EXCEPTION 'hagane_activity: exactly one of org_, repo_, actor_' USING ERRCODE = '22023';
  END IF;
  IF num_nulls(before_at, before_ent, before_seq) NOT IN (0, 3) THEN
    RAISE EXCEPTION 'hagane_activity: the cursor is all three or none' USING ERRCODE = '22023';
  END IF;
  src := CASE WHEN org_ IS NOT NULL THEN format(walk, 'org_id')
    WHEN repo_ IS NOT NULL THEN format(walk, 'repo_id')
    ELSE format(walk, 'actor_id') || ' UNION ALL ' || format(walk, 'on_behalf_of') END;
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
  USING coalesce(org_, repo_, actor_), types_, before_at, before_ent, before_seq, cap, lim, in_org, in_repo;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_activity(uuid, uuid, uuid, uuid, uuid, text[], timestamptz, uuid, bigint, integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_activity(uuid, uuid, uuid, uuid, uuid, text[], timestamptz, uuid, bigint, integer) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_activity(uuid, uuid, uuid, uuid, uuid, text[], timestamptz, uuid, bigint, integer);
DROP INDEX events_activity_org, events_activity_repo, events_activity_actor, events_activity_behalf;
DROP FUNCTION hagane_activity_type(text);
