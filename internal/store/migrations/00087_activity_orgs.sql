-- +goose Up
-- The activity feed reads several orgs at once (docs/design/activity.md,
-- F2): the dashboard is every org the viewer belongs to, and their own
-- repos'. hagane_activity takes orgs_ for 00082's org_, and walks each
-- org's index on its own, merging after. An org's feed is a list of one.
DROP FUNCTION hagane_activity(uuid, uuid, uuid, uuid, uuid, text[], timestamptz, uuid, bigint, integer);

-- +goose StatementBegin
CREATE FUNCTION hagane_activity(orgs_ uuid[], repo_ uuid, actor_ uuid, in_org uuid, in_repo uuid, types_ text[],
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
REVOKE ALL ON FUNCTION hagane_activity(uuid[], uuid, uuid, uuid, uuid, text[], timestamptz, uuid, bigint, integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_activity(uuid[], uuid, uuid, uuid, uuid, text[], timestamptz, uuid, bigint, integer) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_activity(uuid[], uuid, uuid, uuid, uuid, text[], timestamptz, uuid, bigint, integer);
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
