-- +goose Up
-- hagane:rewrites notifications
-- Storage quotas per org (docs/design/org-quotas-and-health.md, part 1).
--
-- One total for what an org stores, by category. Triggers on the tables
-- that hold bytes keep a counter per org and category; a leader-run job
-- reconciles each org against its rows. The limit is the org's override,
-- else its enterprise's default, else the instance's (an argument: the
-- server's HAGANE_ORG_STORAGE_QUOTA); 0 is none. Each per-feature quota
-- stays as it was. Categories count as their per-feature quotas count.

-- The enterprise's default (NULL: the instance's) and when owners are warned.
CREATE TABLE storage_settings (
  enterprise_id uuid PRIMARY KEY REFERENCES enterprises ON DELETE CASCADE,
  default_quota bigint CHECK (default_quota >= 0),
  warn_percent  int NOT NULL DEFAULT 80 CHECK (warn_percent BETWEEN 1 AND 99),
  updated_at    timestamptz NOT NULL
);
ALTER TABLE storage_settings ENABLE ROW LEVEL SECURITY; -- no policies: the functions are the way in

CREATE TABLE org_storage (
  org_id        uuid PRIMARY KEY REFERENCES orgs ON DELETE CASCADE,
  -- A notification's subject: the org's own id is its access entries'.
  id            uuid NOT NULL UNIQUE DEFAULT gen_random_uuid(),
  quota         bigint CHECK (quota >= 0), -- the override; NULL takes the enterprise's
  -- What owners were last told: ok, warning or full.
  level         text NOT NULL DEFAULT 'ok' CHECK (level IN ('ok', 'warning', 'full')),
  reconciled_at timestamptz,
  -- The bytes the last reconcile corrected, over every category.
  drift         bigint NOT NULL DEFAULT 0
);
CREATE INDEX org_storage_reconciled ON org_storage (reconciled_at NULLS FIRST);
ALTER TABLE org_storage ENABLE ROW LEVEL SECURITY;

-- Counters. A change the triggers can't attribute (a row deleted with the
-- parent that named its org) drifts until the reconcile, so a counter may
-- be briefly negative; readers take it as 0.
CREATE TABLE org_storage_usage (
  org_id   uuid NOT NULL REFERENCES orgs ON DELETE CASCADE,
  category text NOT NULL CHECK (category IN ('git', 'lfs', 'packages', 'artifacts', 'caches', 'attachments', 'releases', 'chat')),
  bytes    bigint NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, category)
);
ALTER TABLE org_storage_usage ENABLE ROW LEVEL SECURITY;

CREATE INDEX actions_caches_org ON actions_caches (org_id);

-- +goose StatementBegin
CREATE FUNCTION hagane_storage_categories() RETURNS text[]
LANGUAGE sql IMMUTABLE AS $$
  SELECT ARRAY['git', 'lfs', 'packages', 'artifacts', 'caches', 'attachments', 'releases', 'chat']
$$;

-- Adds delta bytes to org's category. Nothing for no org (a row whose
-- repo or conversation is already gone).
CREATE FUNCTION hagane_storage_add(org uuid, cat text, delta bigint) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF org IS NULL OR cat IS NULL OR coalesce(delta, 0) = 0 THEN
    RETURN;
  END IF;
  INSERT INTO org_storage_usage (org_id, category, bytes) SELECT o.id, cat, delta FROM orgs o WHERE o.id = org
  ON CONFLICT (org_id, category) DO UPDATE SET bytes = org_storage_usage.bytes + EXCLUDED.bytes;
END $$;

-- A row's change: what the old row counted, where, and the new one's.
CREATE FUNCTION hagane_storage_move(o_old uuid, c_old text, w_old bigint, o_new uuid, c_new text, w_new bigint) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF o_old IS NOT DISTINCT FROM o_new AND c_old IS NOT DISTINCT FROM c_new THEN
    PERFORM hagane_storage_add(o_new, c_new, coalesce(w_new, 0) - coalesce(w_old, 0));
  ELSE
    PERFORM hagane_storage_add(o_old, c_old, -coalesce(w_old, 0));
    PERFORM hagane_storage_add(o_new, c_new, coalesce(w_new, 0));
  END IF;
END $$;

CREATE FUNCTION hagane_repo_org(rid uuid) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT r.org_id FROM repos r WHERE r.id = rid
$$;

-- The bytes a repo's rows take, by category, as each per-feature quota
-- counts them. Actions' are by the run's org (their own org_id), not here.
CREATE FUNCTION hagane_repo_storage(rid uuid) RETURNS TABLE (category text, bytes bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT 'lfs', coalesce(sum(o.size), 0)::bigint FROM lfs_links l JOIN lfs_objects o ON o.id = l.object_id
  WHERE l.repo_id = rid AND NOT l.inherited
  UNION ALL
  SELECT 'packages', (SELECT coalesce(sum(b.size), 0) FROM package_blobs b WHERE b.repo_id = rid AND b.freed_at IS NULL)::bigint
    + (SELECT coalesce(sum(m.size), 0) FROM packages p JOIN package_manifests m ON m.package_id = p.id WHERE p.repo_id = rid)::bigint
  UNION ALL
  SELECT 'attachments', coalesce(sum(a.size), 0)::bigint FROM attachments a WHERE a.repo_id = rid
  UNION ALL
  SELECT 'releases', coalesce(sum(a.size), 0)::bigint FROM release_assets a WHERE a.repo_id = rid
$$;

-- --- The triggers ---

CREATE FUNCTION hagane_storage_lfs_links() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE o_old uuid; w_old bigint; o_new uuid; w_new bigint;
BEGIN
  IF TG_OP <> 'INSERT' AND NOT OLD.inherited THEN
    o_old := hagane_repo_org(OLD.repo_id);
    w_old := (SELECT x.size FROM lfs_objects x WHERE x.id = OLD.object_id);
  END IF;
  IF TG_OP <> 'DELETE' AND NOT NEW.inherited THEN
    o_new := hagane_repo_org(NEW.repo_id);
    w_new := (SELECT x.size FROM lfs_objects x WHERE x.id = NEW.object_id);
  END IF;
  PERFORM hagane_storage_move(o_old, 'lfs', w_old, o_new, 'lfs', w_new);
  RETURN NULL;
END $$;

CREATE FUNCTION hagane_storage_package_blobs() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE o_old uuid; w_old bigint; o_new uuid; w_new bigint;
BEGIN
  IF TG_OP <> 'INSERT' AND OLD.freed_at IS NULL THEN
    o_old := hagane_repo_org(OLD.repo_id);
    w_old := OLD.size;
  END IF;
  IF TG_OP <> 'DELETE' AND NEW.freed_at IS NULL THEN
    o_new := hagane_repo_org(NEW.repo_id);
    w_new := NEW.size;
  END IF;
  PERFORM hagane_storage_move(o_old, 'packages', w_old, o_new, 'packages', w_new);
  RETURN NULL;
END $$;

CREATE FUNCTION hagane_storage_package_manifests() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE o_old uuid; o_new uuid;
BEGIN
  IF TG_OP <> 'INSERT' THEN
    o_old := (SELECT r.org_id FROM packages p JOIN repos r ON r.id = p.repo_id WHERE p.id = OLD.package_id);
  END IF;
  IF TG_OP <> 'DELETE' THEN
    o_new := (SELECT r.org_id FROM packages p JOIN repos r ON r.id = p.repo_id WHERE p.id = NEW.package_id);
  END IF;
  PERFORM hagane_storage_move(o_old, 'packages', CASE WHEN TG_OP <> 'INSERT' THEN OLD.size END,
    o_new, 'packages', CASE WHEN TG_OP <> 'DELETE' THEN NEW.size END);
  RETURN NULL;
END $$;

CREATE FUNCTION hagane_storage_artifacts() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    PERFORM hagane_storage_add(NEW.org_id, 'artifacts', NEW.size);
  ELSIF TG_OP = 'DELETE' THEN
    PERFORM hagane_storage_add(OLD.org_id, 'artifacts', -OLD.size);
  ELSE
    PERFORM hagane_storage_move(OLD.org_id, 'artifacts', OLD.size, NEW.org_id, 'artifacts', NEW.size);
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION hagane_storage_caches() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w_old bigint; w_new bigint; o_old uuid; o_new uuid;
BEGIN
  IF TG_OP <> 'INSERT' AND OLD.status = 'committed' THEN
    o_old := OLD.org_id;
    w_old := OLD.size;
  END IF;
  IF TG_OP <> 'DELETE' AND NEW.status = 'committed' THEN
    o_new := NEW.org_id;
    w_new := NEW.size;
  END IF;
  PERFORM hagane_storage_move(o_old, 'caches', w_old, o_new, 'caches', w_new);
  RETURN NULL;
END $$;

-- A repo's attachments, or a channel's (chat). A direct conversation's are
-- nobody's org's.
CREATE FUNCTION hagane_storage_attachment_org(rid uuid, cid uuid, OUT org uuid, OUT cat text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF rid IS NOT NULL THEN
    org := hagane_repo_org(rid);
    cat := 'attachments';
  ELSE
    org := (SELECT v.org_id FROM conversations v WHERE v.id = cid AND v.kind = 'channel');
    cat := 'chat';
  END IF;
END $$;

CREATE FUNCTION hagane_storage_attachments() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE o_old uuid; c_old text; o_new uuid; c_new text;
BEGIN
  IF TG_OP <> 'INSERT' THEN
    SELECT x.org, x.cat INTO o_old, c_old FROM hagane_storage_attachment_org(OLD.repo_id, OLD.conversation_id) x;
  END IF;
  IF TG_OP <> 'DELETE' THEN
    SELECT x.org, x.cat INTO o_new, c_new FROM hagane_storage_attachment_org(NEW.repo_id, NEW.conversation_id) x;
  END IF;
  PERFORM hagane_storage_move(o_old, c_old, CASE WHEN TG_OP <> 'INSERT' THEN OLD.size END,
    o_new, c_new, CASE WHEN TG_OP <> 'DELETE' THEN NEW.size END);
  RETURN NULL;
END $$;

CREATE FUNCTION hagane_storage_release_assets() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_storage_move(CASE WHEN TG_OP <> 'INSERT' THEN hagane_repo_org(OLD.repo_id) END, 'releases',
    CASE WHEN TG_OP <> 'INSERT' THEN OLD.size END,
    CASE WHEN TG_OP <> 'DELETE' THEN hagane_repo_org(NEW.repo_id) END, 'releases',
    CASE WHEN TG_OP <> 'DELETE' THEN NEW.size END);
  RETURN NULL;
END $$;

-- A transferred repo's bytes move to its new org; a purged repo's go
-- before its rows do (their triggers then find no repo).
CREATE FUNCTION hagane_storage_repos() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE s record;
BEGIN
  IF TG_OP = 'DELETE' THEN
    FOR s IN SELECT * FROM hagane_repo_storage(OLD.id) LOOP
      PERFORM hagane_storage_add(OLD.org_id, s.category, -s.bytes);
    END LOOP;
    RETURN OLD;
  END IF;
  IF NEW.org_id IS DISTINCT FROM OLD.org_id THEN
    FOR s IN SELECT * FROM hagane_repo_storage(NEW.id) LOOP
      PERFORM hagane_storage_move(OLD.org_id, s.category, s.bytes, NEW.org_id, s.category, s.bytes);
    END LOOP;
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd

CREATE TRIGGER lfs_links_storage AFTER INSERT OR UPDATE OR DELETE ON lfs_links
  FOR EACH ROW EXECUTE FUNCTION hagane_storage_lfs_links();
CREATE TRIGGER package_blobs_storage AFTER INSERT OR UPDATE OF size, freed_at, repo_id OR DELETE ON package_blobs
  FOR EACH ROW EXECUTE FUNCTION hagane_storage_package_blobs();
CREATE TRIGGER package_manifests_storage AFTER INSERT OR UPDATE OF size, package_id OR DELETE ON package_manifests
  FOR EACH ROW EXECUTE FUNCTION hagane_storage_package_manifests();
CREATE TRIGGER workflow_artifacts_storage AFTER INSERT OR UPDATE OF size, org_id OR DELETE ON workflow_artifacts
  FOR EACH ROW EXECUTE FUNCTION hagane_storage_artifacts();
CREATE TRIGGER actions_caches_storage AFTER INSERT OR UPDATE OF size, status, org_id OR DELETE ON actions_caches
  FOR EACH ROW EXECUTE FUNCTION hagane_storage_caches();
CREATE TRIGGER attachments_storage AFTER INSERT OR UPDATE OF size, repo_id, conversation_id OR DELETE ON attachments
  FOR EACH ROW EXECUTE FUNCTION hagane_storage_attachments();
CREATE TRIGGER release_assets_storage AFTER INSERT OR UPDATE OF size, repo_id OR DELETE ON release_assets
  FOR EACH ROW EXECUTE FUNCTION hagane_storage_release_assets();
CREATE TRIGGER repos_storage_move AFTER UPDATE OF org_id ON repos
  FOR EACH ROW EXECUTE FUNCTION hagane_storage_repos();
CREATE TRIGGER repos_storage_purge BEFORE DELETE ON repos
  FOR EACH ROW EXECUTE FUNCTION hagane_storage_repos();

-- +goose StatementBegin
-- --- Reading the limit ---

-- An org's total, its limit (0: none) and where the limit comes from.
-- Not a permission check: the server asks it before an upload, for
-- whoever uploads.
CREATE FUNCTION hagane_org_storage_state(oid uuid, instance_quota bigint)
RETURNS TABLE (used bigint, quota bigint, quota_from text, warn_percent int, level text, reconciled_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT (SELECT coalesce(sum(greatest(u.bytes, 0)), 0) FROM org_storage_usage u WHERE u.org_id = o.id)::bigint,
    CASE WHEN s.quota IS NOT NULL THEN s.quota WHEN e.default_quota IS NOT NULL THEN e.default_quota
      ELSE greatest(instance_quota, 0) END,
    CASE WHEN s.quota IS NOT NULL THEN 'org' WHEN e.default_quota IS NOT NULL THEN 'enterprise' ELSE 'instance' END,
    coalesce(e.warn_percent, 80), coalesce(s.level, 'ok'), s.reconciled_at
  FROM orgs o LEFT JOIN org_storage s ON s.org_id = o.id LEFT JOIN storage_settings e ON e.enterprise_id = o.enterprise_id
  WHERE o.id = oid
$$;

-- The same for repo rid's org, for a caller already let at the repo but
-- who may not see it under RLS (a deploy key, LFS over SSH).
CREATE FUNCTION hagane_repo_org_storage_state(rid uuid, instance_quota bigint) RETURNS TABLE (used bigint, quota bigint, org_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.used, s.quota, r.org_id FROM repos r CROSS JOIN LATERAL hagane_org_storage_state(r.org_id, instance_quota) s
  WHERE r.id = rid
$$;

-- The same for the org of the repo gitdb knows as gid, for the policy
-- hook, which has no principal and so sees no repo itself.
CREATE FUNCTION hagane_gitdb_org_storage_state(gid bigint, instance_quota bigint) RETURNS TABLE (used bigint, quota bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.used, s.quota FROM repos r CROSS JOIN LATERAL hagane_org_storage_state(r.org_id, instance_quota) s
  WHERE r.gitdb_id = gid
$$;

-- An org's categories, for its owners or its enterprise's.
CREATE FUNCTION hagane_org_storage_usage(oid uuid) RETURNS TABLE (category text, bytes bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT coalesce('org.storage.read' = ANY(hagane_request_org_perms(oid)), false)
     AND NOT coalesce('enterprise.storage.read' = ANY(hagane_request_enterprise_perms(
       (SELECT o.enterprise_id FROM orgs o WHERE o.id = oid))), false) THEN
    RAISE EXCEPTION 'you may not see the org''s storage' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN QUERY SELECT c, coalesce((SELECT greatest(u.bytes, 0) FROM org_storage_usage u WHERE u.org_id = oid AND u.category = c), 0)::bigint
    FROM unnest(hagane_storage_categories()) c;
END $$;

-- --- The reconcile ---

-- Sets org oid's counters to what its rows take, and git's to git (NULL
-- keeps it), returning the bytes corrected. The counter rows are locked
-- first, so a write either committed before the sums or adds to them after.
CREATE FUNCTION hagane_org_storage_reconcile(oid uuid, git bigint, now_at timestamptz) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE d bigint;
BEGIN
  PERFORM hagane_worker_only();
  IF NOT EXISTS (SELECT 1 FROM orgs o WHERE o.id = oid) THEN
    RETURN 0;
  END IF;
  INSERT INTO org_storage (org_id) VALUES (oid) ON CONFLICT DO NOTHING;
  INSERT INTO org_storage_usage (org_id, category) SELECT oid, c FROM unnest(hagane_storage_categories()) c ON CONFLICT DO NOTHING;
  PERFORM 1 FROM org_storage_usage u WHERE u.org_id = oid ORDER BY u.category FOR UPDATE;
  WITH sums AS (
    SELECT s.category, sum(s.bytes)::bigint AS bytes FROM repos r CROSS JOIN LATERAL hagane_repo_storage(r.id) s
    WHERE r.org_id = oid GROUP BY s.category
    UNION ALL
    SELECT 'artifacts', coalesce(sum(a.size), 0)::bigint FROM workflow_artifacts a WHERE a.org_id = oid
    UNION ALL
    SELECT 'caches', coalesce(sum(c.size), 0)::bigint FROM actions_caches c WHERE c.org_id = oid AND c.status = 'committed'
    UNION ALL
    SELECT 'chat', coalesce(sum(a.size), 0)::bigint FROM attachments a JOIN conversations v ON v.id = a.conversation_id
    WHERE v.kind = 'channel' AND v.org_id = oid
    UNION ALL
    SELECT 'git', git WHERE git IS NOT NULL),
  want AS (
    SELECT c AS category, coalesce((SELECT s.bytes FROM sums s WHERE s.category = c),
      CASE WHEN c = 'git' THEN NULL ELSE 0 END) AS bytes
    FROM unnest(hagane_storage_categories()) c),
  was AS (
    SELECT u.category, u.bytes FROM org_storage_usage u WHERE u.org_id = oid),
  set_ AS (
    UPDATE org_storage_usage u SET bytes = w.bytes FROM want w
    WHERE u.org_id = oid AND u.category = w.category AND w.bytes IS NOT NULL AND u.bytes <> w.bytes
    RETURNING u.category, u.bytes)
  SELECT coalesce(sum(abs(n.bytes - o.bytes)), 0)::bigint INTO d FROM set_ n JOIN was o ON o.category = n.category;
  UPDATE org_storage s SET reconciled_at = now_at, drift = d WHERE s.org_id = oid;
  RETURN d;
END $$;

-- The orgs to reconcile next: never reconciled first, then the longest
-- ago, none reconciled since before_at. With their repos' gitdb ids.
CREATE FUNCTION hagane_org_storage_due(before_at timestamptz, lim int)
RETURNS TABLE (org_id uuid, gitdb_ids bigint[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT o.id, coalesce((SELECT array_agg(r.gitdb_id ORDER BY r.gitdb_id) FROM repos r
      WHERE r.org_id = o.id AND r.gitdb_id IS NOT NULL), '{}')::bigint[]
    FROM orgs o LEFT JOIN org_storage s ON s.org_id = o.id
    WHERE o.deleted_at IS NULL AND (s.reconciled_at IS NULL OR s.reconciled_at < before_at)
    ORDER BY s.reconciled_at NULLS FIRST, o.id LIMIT lim;
END $$;

-- --- Levels and warnings ---

-- Sets every org's level from its total and limit. Owners are told in
-- their inbox when it rises; the entry goes when it falls to ok. Returns
-- how many orgs changed level.
CREATE FUNCTION hagane_org_storage_levels(instance_quota bigint, now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r record; n int := 0; owner_ uuid;
BEGIN
  PERFORM hagane_worker_only();
  owner_ := (SELECT id FROM roles WHERE enterprise_id IS NULL AND level = 'org' AND name = 'owner');
  FOR r IN
    WITH totals AS (
      SELECT u.org_id, sum(greatest(u.bytes, 0))::bigint AS used FROM org_storage_usage u GROUP BY u.org_id),
    judged AS (
      SELECT o.id AS org_id, st.quota, coalesce(t.used, 0) AS used,
        CASE WHEN st.quota <= 0 THEN 'ok'
             WHEN coalesce(t.used, 0) >= st.quota THEN 'full'
             WHEN coalesce(t.used, 0) * 100 >= st.quota * st.warn_percent THEN 'warning'
             ELSE 'ok' END AS want,
        coalesce(s.level, 'ok') AS had
      FROM orgs o LEFT JOIN totals t ON t.org_id = o.id LEFT JOIN org_storage s ON s.org_id = o.id
        CROSS JOIN LATERAL hagane_org_storage_state(o.id, instance_quota) st
      WHERE o.deleted_at IS NULL AND (t.org_id IS NOT NULL OR s.org_id IS NOT NULL))
    SELECT * FROM judged WHERE want <> had
  LOOP
    INSERT INTO org_storage (org_id, level) VALUES (r.org_id, r.want)
    ON CONFLICT (org_id) DO UPDATE SET level = EXCLUDED.level;
    n := n + 1;
    IF r.want = 'ok' THEN
      DELETE FROM notifications x USING org_storage s WHERE s.org_id = r.org_id AND x.storage_id = s.id;
    ELSIF r.want = 'full' OR r.had = 'ok' THEN
      -- A rise: unread again.
      INSERT INTO notifications (principal_id, storage_id, reason, state, event, updated_at)
      SELECT om.principal_id, s.id, 'access', 'unread', 'storage.' || r.want, now_at
      FROM org_storage s JOIN org_members om ON om.org_id = s.org_id AND om.role_id = owner_
        JOIN principals p ON p.id = om.principal_id AND p.kind = 'user' AND p.deleted_at IS NULL
      WHERE s.org_id = r.org_id
      ON CONFLICT (principal_id, subject) DO UPDATE SET reason = 'access', state = 'unread', event = EXCLUDED.event,
        actor_id = NULL, updated_at = EXCLUDED.updated_at;
    ELSE
      -- Full to warning: the entry says so, as read as it was.
      UPDATE notifications x SET event = 'storage.' || r.want FROM org_storage s
      WHERE s.org_id = r.org_id AND x.storage_id = s.id;
    END IF;
  END LOOP;
  RETURN n;
END $$;

-- The inbox's name for a storage entry: the org's login, for one who may
-- still see its storage.
CREATE FUNCTION hagane_storage_notice_org(sid uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT o.login FROM org_storage s JOIN orgs o ON o.id = s.org_id AND o.deleted_at IS NULL
  WHERE s.id = sid AND 'org.storage.read' = ANY(hagane_request_org_perms(o.id))
$$;

-- --- Settings ---

CREATE FUNCTION hagane_storage_settings(eid uuid) RETURNS TABLE (default_quota bigint, warn_percent int)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT coalesce('enterprise.storage.read' = ANY(hagane_request_enterprise_perms(eid)), false) THEN
    RAISE EXCEPTION 'you may not see the enterprise''s storage' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN QUERY SELECT (SELECT s.default_quota FROM storage_settings s WHERE s.enterprise_id = eid),
    coalesce((SELECT s.warn_percent FROM storage_settings s WHERE s.enterprise_id = eid), 80);
END $$;

-- Sets them, returning what they were, for the audit record.
CREATE FUNCTION hagane_set_storage_settings(eid uuid, default_quota_ bigint, warn_percent_ int, now_at timestamptz)
RETURNS TABLE (was_quota bigint, was_warn int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE s storage_settings;
BEGIN
  IF hagane_current_principal() IS NULL OR NOT coalesce('enterprise.storage.write' = ANY(hagane_request_enterprise_perms(eid)), false) THEN
    RAISE EXCEPTION 'you may not change the enterprise''s storage' USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT * INTO s FROM storage_settings x WHERE x.enterprise_id = eid FOR UPDATE;
  INSERT INTO storage_settings (enterprise_id, default_quota, warn_percent, updated_at) VALUES (eid, default_quota_, warn_percent_, now_at)
  ON CONFLICT (enterprise_id) DO UPDATE SET default_quota = EXCLUDED.default_quota, warn_percent = EXCLUDED.warn_percent,
    updated_at = EXCLUDED.updated_at;
  RETURN QUERY SELECT s.default_quota, coalesce(s.warn_percent, 80);
END $$;

-- The enterprise's orgs by login, after after_, with their totals.
CREATE FUNCTION hagane_enterprise_storage_orgs(eid uuid, instance_quota bigint, after_ text, lim int)
RETURNS TABLE (org_id uuid, login text, used bigint, quota bigint, quota_from text, override bigint, level text, reconciled_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT coalesce('enterprise.storage.read' = ANY(hagane_request_enterprise_perms(eid)), false) THEN
    RAISE EXCEPTION 'you may not see the enterprise''s storage' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN QUERY SELECT o.id, o.login::text, st.used, st.quota, st.quota_from, s.quota, st.level, st.reconciled_at
    FROM orgs o LEFT JOIN org_storage s ON s.org_id = o.id CROSS JOIN LATERAL hagane_org_storage_state(o.id, instance_quota) st
    WHERE o.enterprise_id = eid AND o.deleted_at IS NULL AND o.login > after_
    ORDER BY o.login LIMIT lim;
END $$;

-- Sets org login's override (NULL takes the enterprise's), returning
-- 'no_org' or '', and what it was.
CREATE FUNCTION hagane_set_org_storage_quota(eid uuid, login_ text, quota_ bigint, OUT problem text, OUT was bigint, OUT org uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF hagane_current_principal() IS NULL OR NOT coalesce('enterprise.storage.write' = ANY(hagane_request_enterprise_perms(eid)), false) THEN
    RAISE EXCEPTION 'you may not change the enterprise''s storage' USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT o.id INTO org FROM orgs o WHERE o.enterprise_id = eid AND lower(o.login) = lower(login_) AND o.deleted_at IS NULL;
  IF org IS NULL THEN
    problem := 'no_org';
    RETURN;
  END IF;
  problem := '';
  SELECT s.quota INTO was FROM org_storage s WHERE s.org_id = org FOR UPDATE;
  INSERT INTO org_storage (org_id, quota) VALUES (org, quota_) ON CONFLICT (org_id) DO UPDATE SET quota = EXCLUDED.quota;
END $$;
-- +goose StatementEnd

-- Storage entries in the inbox.
ALTER TABLE notifications ADD COLUMN storage_id uuid REFERENCES org_storage (id) ON DELETE CASCADE;
ALTER TABLE notifications DROP CONSTRAINT notifications_subject;
ALTER TABLE notifications ADD CONSTRAINT notifications_subject
  CHECK (num_nonnulls(issue_id, conversation_id, access_org_id, access_team_id, access_repo_id, access_agent_id, access_token_approval_id, release_id, advisory_id, storage_id) = 1);
ALTER TABLE notifications ALTER COLUMN subject
  SET EXPRESSION AS (coalesce(issue_id, conversation_id, access_org_id, access_team_id, access_repo_id, access_agent_id, access_token_approval_id, release_id, advisory_id, storage_id));
CREATE INDEX notifications_storage ON notifications (storage_id) WHERE storage_id IS NOT NULL;

REVOKE ALL ON FUNCTION hagane_storage_add(uuid, text, bigint), hagane_storage_move(uuid, text, bigint, uuid, text, bigint),
  hagane_repo_org(uuid), hagane_repo_storage(uuid), hagane_storage_attachment_org(uuid, uuid),
  hagane_org_storage_state(uuid, bigint), hagane_repo_org_storage_state(uuid, bigint), hagane_gitdb_org_storage_state(bigint, bigint), hagane_org_storage_usage(uuid), hagane_org_storage_reconcile(uuid, bigint, timestamptz),
  hagane_org_storage_due(timestamptz, int), hagane_org_storage_levels(bigint, timestamptz), hagane_storage_notice_org(uuid),
  hagane_storage_settings(uuid), hagane_set_storage_settings(uuid, bigint, int, timestamptz),
  hagane_enterprise_storage_orgs(uuid, bigint, text, int), hagane_set_org_storage_quota(uuid, text, bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_storage_state(uuid, bigint), hagane_repo_org_storage_state(uuid, bigint), hagane_gitdb_org_storage_state(bigint, bigint), hagane_org_storage_usage(uuid),
  hagane_org_storage_reconcile(uuid, bigint, timestamptz), hagane_org_storage_due(timestamptz, int),
  hagane_org_storage_levels(bigint, timestamptz), hagane_storage_notice_org(uuid),
  hagane_storage_settings(uuid), hagane_set_storage_settings(uuid, bigint, int, timestamptz),
  hagane_enterprise_storage_orgs(uuid, bigint, text, int), hagane_set_org_storage_quota(uuid, text, bigint) TO hagane_app;

-- Counters for what is there already; the job reconciles them exactly.
INSERT INTO org_storage (org_id) SELECT o.id FROM orgs o ON CONFLICT DO NOTHING;
INSERT INTO org_storage_usage (org_id, category, bytes)
SELECT r.org_id, s.category, sum(s.bytes) FROM repos r JOIN orgs o ON o.id = r.org_id CROSS JOIN LATERAL hagane_repo_storage(r.id) s
GROUP BY r.org_id, s.category HAVING sum(s.bytes) <> 0
ON CONFLICT (org_id, category) DO UPDATE SET bytes = EXCLUDED.bytes;
INSERT INTO org_storage_usage (org_id, category, bytes)
SELECT a.org_id, 'artifacts', sum(a.size) FROM workflow_artifacts a JOIN orgs o ON o.id = a.org_id GROUP BY a.org_id
ON CONFLICT (org_id, category) DO UPDATE SET bytes = EXCLUDED.bytes;
INSERT INTO org_storage_usage (org_id, category, bytes)
SELECT c.org_id, 'caches', sum(c.size) FROM actions_caches c JOIN orgs o ON o.id = c.org_id WHERE c.status = 'committed' GROUP BY c.org_id
ON CONFLICT (org_id, category) DO UPDATE SET bytes = EXCLUDED.bytes;
INSERT INTO org_storage_usage (org_id, category, bytes)
SELECT v.org_id, 'chat', sum(a.size) FROM attachments a JOIN conversations v ON v.id = a.conversation_id AND v.kind = 'channel'
  JOIN orgs o ON o.id = v.org_id GROUP BY v.org_id
ON CONFLICT (org_id, category) DO UPDATE SET bytes = EXCLUDED.bytes;

-- +goose Down
DELETE FROM notifications WHERE storage_id IS NOT NULL;
ALTER TABLE notifications ALTER COLUMN subject
  SET EXPRESSION AS (coalesce(issue_id, conversation_id, access_org_id, access_team_id, access_repo_id, access_agent_id, access_token_approval_id, release_id, advisory_id));
ALTER TABLE notifications DROP CONSTRAINT notifications_subject;
ALTER TABLE notifications ADD CONSTRAINT notifications_subject
  CHECK (num_nonnulls(issue_id, conversation_id, access_org_id, access_team_id, access_repo_id, access_agent_id, access_token_approval_id, release_id, advisory_id) = 1);
DROP INDEX notifications_storage;
ALTER TABLE notifications DROP COLUMN storage_id;
DROP TRIGGER repos_storage_purge ON repos;
DROP TRIGGER repos_storage_move ON repos;
DROP TRIGGER release_assets_storage ON release_assets;
DROP TRIGGER attachments_storage ON attachments;
DROP TRIGGER actions_caches_storage ON actions_caches;
DROP TRIGGER workflow_artifacts_storage ON workflow_artifacts;
DROP TRIGGER package_manifests_storage ON package_manifests;
DROP TRIGGER package_blobs_storage ON package_blobs;
DROP TRIGGER lfs_links_storage ON lfs_links;
DROP FUNCTION hagane_set_org_storage_quota(uuid, text, bigint);
DROP FUNCTION hagane_enterprise_storage_orgs(uuid, bigint, text, int);
DROP FUNCTION hagane_set_storage_settings(uuid, bigint, int, timestamptz);
DROP FUNCTION hagane_storage_settings(uuid);
DROP FUNCTION hagane_storage_notice_org(uuid);
DROP FUNCTION hagane_org_storage_levels(bigint, timestamptz);
DROP FUNCTION hagane_org_storage_due(timestamptz, int);
DROP FUNCTION hagane_org_storage_reconcile(uuid, bigint, timestamptz);
DROP FUNCTION hagane_org_storage_usage(uuid);
DROP FUNCTION hagane_gitdb_org_storage_state(bigint, bigint);
DROP FUNCTION hagane_repo_org_storage_state(uuid, bigint);
DROP FUNCTION hagane_org_storage_state(uuid, bigint);
DROP FUNCTION hagane_storage_repos();
DROP FUNCTION hagane_storage_release_assets();
DROP FUNCTION hagane_storage_attachments();
DROP FUNCTION hagane_storage_attachment_org(uuid, uuid);
DROP FUNCTION hagane_storage_caches();
DROP FUNCTION hagane_storage_artifacts();
DROP FUNCTION hagane_storage_package_manifests();
DROP FUNCTION hagane_storage_package_blobs();
DROP FUNCTION hagane_storage_lfs_links();
DROP FUNCTION hagane_repo_storage(uuid);
DROP FUNCTION hagane_repo_org(uuid);
DROP FUNCTION hagane_storage_move(uuid, text, bigint, uuid, text, bigint);
DROP FUNCTION hagane_storage_add(uuid, text, bigint);
DROP FUNCTION hagane_storage_categories();
DROP INDEX actions_caches_org;
DROP TABLE org_storage_usage;
DROP TABLE org_storage;
DROP TABLE storage_settings;
