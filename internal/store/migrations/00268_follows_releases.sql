-- +goose Up
-- Follows, release notifications and download counts
-- (docs/design/everyday.md, D6).

-- People following people. You see whom you follow, and who follows you;
-- nobody else does, and no counts are shown.
CREATE TABLE follows (
  follower_id uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
  followee_id uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
  at          timestamptz NOT NULL,
  PRIMARY KEY (follower_id, followee_id),
  CHECK (follower_id <> followee_id)
);
CREATE INDEX follows_followee ON follows (followee_id, at DESC);
ALTER TABLE follows ENABLE ROW LEVEL SECURITY;
CREATE POLICY follows_read ON follows FOR SELECT TO hagane_app
  USING (follower_id = hagane_current_principal() OR followee_id = hagane_current_principal());
CREATE POLICY follows_own ON follows FOR INSERT TO hagane_app
  WITH CHECK (follower_id = hagane_current_principal()
    AND EXISTS (SELECT 1 FROM principals p WHERE p.id = follower_id AND p.kind = 'user' AND p.deleted_at IS NULL)
    AND EXISTS (SELECT 1 FROM principals p WHERE p.id = followee_id AND p.kind = 'user' AND p.deleted_at IS NULL
      AND p.enterprise_id = hagane_current_enterprise()));
CREATE POLICY follows_drop ON follows FOR DELETE TO hagane_app USING (follower_id = hagane_current_principal());
GRANT SELECT, INSERT, DELETE ON follows TO hagane_app;

-- +goose StatementBegin
CREATE FUNCTION hagane_follows_purge() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM follows WHERE follower_id = NEW.id OR followee_id = NEW.id;
  RETURN NULL;
END $$;

-- The feed of the people the caller follows: what they did, or an agent
-- did for them, where the caller can see it. As hagane_activity (00099)
-- for one actor, over many, each its own walk merged after.
CREATE FUNCTION hagane_activity_followed(types_ text[], before_at timestamptz, before_ent uuid, before_seq bigint, lim_ integer)
RETURNS TABLE (enterprise_id uuid, seq bigint, id uuid, type text, org_id uuid, repo_id uuid, actor_id uuid,
  actor_login text, actor_kind text, on_behalf_of uuid, on_behalf_login text, payload jsonb, at timestamptz, readable boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  cap CONSTANT integer := 500;
  lim integer := least(greatest(coalesce(lim_, 30), 1), 100);
  people uuid[] := ARRAY(SELECT f.followee_id FROM follows f WHERE f.follower_id = hagane_current_principal() ORDER BY f.at DESC LIMIT 200);
  walk CONSTANT text := $w$(SELECT e.* FROM events e
    WHERE %s AND hagane_activity_type(e.type) AND e.type = ANY($2) AND NOT (e.type LIKE 'push.%%' AND e.actor_id IS NULL)
      AND ($3::timestamptz IS NULL OR (e.at, e.enterprise_id, e.seq) < ($3, $4, $5))
    ORDER BY e.at DESC, e.enterprise_id DESC, e.seq DESC LIMIT $6)$w$;
BEGIN
  IF num_nulls(before_at, before_ent, before_seq) NOT IN (0, 3) THEN
    RAISE EXCEPTION 'hagane_activity_followed: the cursor is all three or none' USING ERRCODE = '22023';
  END IF;
  RETURN QUERY EXECUTE $q$
  WITH c AS MATERIALIZED (
    SELECT * FROM ((SELECT w.* FROM unnest($1::uuid[]) AS k(id) CROSS JOIN LATERAL $q$ || format(walk, 'e.actor_id = k.id') || $q$ w)
      UNION ALL (SELECT w.* FROM unnest($1::uuid[]) AS k(id) CROSS JOIN LATERAL $q$ || format(walk, 'e.on_behalf_of = k.id') || $q$ w)) e
    ORDER BY e.at DESC, e.enterprise_id DESC, e.seq DESC LIMIT $6
  ),
  perms AS MATERIALIZED (
    SELECT rp.repo_id, rp.perms FROM hagane_request_repos_perms((SELECT coalesce(array_agg(DISTINCT c.repo_id), '{}') FROM c WHERE c.repo_id IS NOT NULL)) rp
    JOIN repos r ON r.id = rp.repo_id AND r.deleted_at IS NULL
    JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
  ),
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
  USING people, types_, before_at, before_ent, before_seq, cap, lim;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_follows_purge(), hagane_activity_followed(text[], timestamptz, uuid, bigint, integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_activity_followed(text[], timestamptz, uuid, bigint, integer) TO hagane_app;
CREATE TRIGGER principals_follows_purge AFTER UPDATE OF purged_at ON principals
  FOR EACH ROW WHEN (NEW.purged_at IS NOT NULL AND OLD.purged_at IS NULL) EXECUTE FUNCTION hagane_follows_purge();

-- Release notifications: watching a repo for its releases only, and an
-- inbox entry (not yet mailed) for each release published, to those who
-- watch it either way.
ALTER TABLE repo_subscriptions DROP CONSTRAINT repo_subscriptions_level_check;
ALTER TABLE repo_subscriptions ADD CONSTRAINT repo_subscriptions_level_check CHECK (level IN ('watching', 'releases', 'ignored'));

ALTER TABLE notifications ADD COLUMN release_id uuid REFERENCES releases ON DELETE CASCADE;
ALTER TABLE notifications DROP CONSTRAINT notifications_subject;
ALTER TABLE notifications ADD CONSTRAINT notifications_subject
  CHECK (num_nonnulls(issue_id, conversation_id, access_org_id, access_team_id, access_repo_id, access_agent_id, access_token_approval_id, release_id) = 1);
ALTER TABLE notifications ALTER COLUMN subject
  SET EXPRESSION AS (coalesce(issue_id, conversation_id, access_org_id, access_team_id, access_repo_id, access_agent_id, access_token_approval_id, release_id));
CREATE INDEX notifications_release ON notifications (release_id) WHERE release_id IS NOT NULL;

-- +goose StatementBegin
CREATE FUNCTION hagane_release_announce() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.draft OR (TG_OP = 'UPDATE' AND NOT OLD.draft) THEN
    RETURN NULL;
  END IF;
  INSERT INTO notifications (principal_id, release_id, reason, state, event, actor_id, updated_at)
  SELECT s.principal_id, NEW.id, 'watching', 'unread', 'release.published', NEW.author_id, clock_timestamp()
  FROM repo_subscriptions s JOIN principals p ON p.id = s.principal_id AND p.kind = 'user' AND p.deleted_at IS NULL
  WHERE s.repo_id = NEW.repo_id AND s.level IN ('watching', 'releases') AND s.principal_id <> NEW.author_id
    AND 'repo.contents.read' = ANY(hagane_principal_repo_perms(s.principal_id, NEW.repo_id))
  ON CONFLICT (principal_id, subject) DO NOTHING;
  RETURN NULL;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_release_announce() FROM PUBLIC;
CREATE TRIGGER releases_announce AFTER INSERT OR UPDATE OF draft ON releases FOR EACH ROW EXECUTE FUNCTION hagane_release_announce();

-- Download counts: each release file's, and each release's source
-- archives', by day; who downloaded isn't kept.
CREATE TABLE release_downloads (
  release_id uuid NOT NULL REFERENCES releases(id) ON DELETE CASCADE,
  -- A file's name, or the archive's format (zip, tar.gz) for its source.
  what       text NOT NULL,
  archive    boolean NOT NULL,
  day        date NOT NULL,
  count      bigint NOT NULL,
  PRIMARY KEY (release_id, archive, what, day)
);
ALTER TABLE release_downloads ENABLE ROW LEVEL SECURITY;
CREATE POLICY release_downloads_read ON release_downloads FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM releases r WHERE r.id = release_id));
GRANT SELECT ON release_downloads TO hagane_app;

-- +goose StatementBegin
-- Counts one download of a release's file (archive false, what its name)
-- or of its source (archive true, what the format), by tag. The server
-- has served it already; nothing for a draft or a tag with no release.
CREATE FUNCTION hagane_count_download(repo uuid, tag_ text, archive_ boolean, what_ text) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  INSERT INTO release_downloads (release_id, what, archive, day, count)
  SELECT r.id, what_, archive_, current_date, 1 FROM releases r WHERE r.repo_id = repo AND r.tag = tag_ AND NOT r.draft
  ON CONFLICT (release_id, archive, what, day) DO UPDATE SET count = release_downloads.count + 1
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_count_download(uuid, text, boolean, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_count_download(uuid, text, boolean, text) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_count_download(uuid, text, boolean, text);
DROP TABLE release_downloads;
DROP TRIGGER releases_announce ON releases;
DROP FUNCTION hagane_release_announce();
DELETE FROM notifications WHERE release_id IS NOT NULL;
ALTER TABLE notifications ALTER COLUMN subject
  SET EXPRESSION AS (coalesce(issue_id, conversation_id, access_org_id, access_team_id, access_repo_id, access_agent_id, access_token_approval_id));
ALTER TABLE notifications DROP CONSTRAINT notifications_subject;
ALTER TABLE notifications ADD CONSTRAINT notifications_subject
  CHECK (num_nonnulls(issue_id, conversation_id, access_org_id, access_team_id, access_repo_id, access_agent_id, access_token_approval_id) = 1);
DROP INDEX notifications_release;
ALTER TABLE notifications DROP COLUMN release_id;
UPDATE repo_subscriptions SET level = 'watching' WHERE level = 'releases';
ALTER TABLE repo_subscriptions DROP CONSTRAINT repo_subscriptions_level_check;
ALTER TABLE repo_subscriptions ADD CONSTRAINT repo_subscriptions_level_check CHECK (level IN ('watching', 'ignored'));
DROP TRIGGER principals_follows_purge ON principals;
DROP FUNCTION hagane_activity_followed(text[], timestamptz, uuid, bigint, integer);
DROP FUNCTION hagane_follows_purge();
DROP TABLE follows;
