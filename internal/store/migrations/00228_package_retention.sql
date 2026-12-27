-- Packages, R3 (docs/design/registry.md §8): retention rules, and the
-- collection window.
--
-- A repo's rules are package_settings.retention; NULL takes its org's
-- default (org_package_settings), and with neither nothing goes (Dan,
-- 2026-12-27). Rules are jsonb, as the API checks them:
--   {"untagged_days": 14,                     -- untagged versions pushed that long ago go
--    "tags": [{"pattern": "agent-*", "older_than_days": 7, "keep": 3}]}
-- A tag rule deletes the tags matching its pattern that were set that long
-- ago, past the newest `keep` of an image's that match; an immutable tag
-- never goes. The image a tag named is then untagged, and goes by
-- untagged_days if that's set. A worker applies them (hagane_package_retain),
-- skipping repos a legal hold covers, and audits each image's batch.
--
-- The collection window (registry_window) is the operator's: while it's
-- open the door refuses pushes, so distribution's own collector can run.

-- +goose Up
ALTER TABLE package_settings ALTER COLUMN immutable_tags SET DEFAULT '{}',
  ADD COLUMN retention jsonb CHECK (jsonb_typeof(retention) = 'object'),
  ADD COLUMN retained_at timestamptz; -- when retention last looked at the repo

CREATE TABLE org_package_settings (
  org_id    uuid PRIMARY KEY REFERENCES orgs ON DELETE CASCADE,
  retention jsonb NOT NULL CHECK (jsonb_typeof(retention) = 'object')
);
ALTER TABLE org_package_settings ENABLE ROW LEVEL SECURITY; -- no policies: the functions are the way in

-- One row, or none: the window is open until open_until.
CREATE TABLE registry_window (
  one        boolean PRIMARY KEY DEFAULT true CHECK (one),
  open_until timestamptz NOT NULL,
  opened_by  text NOT NULL,
  opened_at  timestamptz NOT NULL
);
ALTER TABLE registry_window ENABLE ROW LEVEL SECURITY;

CREATE INDEX package_manifests_created ON package_manifests (package_id, created_at);

-- +goose StatementBegin
-- Whether tag_ matches glob p: * is any characters, ? one. Patterns hold
-- only [A-Za-z0-9._*?-], so escaping the dot is enough.
CREATE FUNCTION hagane_package_glob(tag_ text, p text) RETURNS boolean
LANGUAGE sql IMMUTABLE SET search_path = public, pg_temp AS $$
  SELECT tag_ ~ ('^' || replace(replace(replace(p, '.', '\.'), '*', '.*'), '?', '.') || '$')
$$;

CREATE OR REPLACE FUNCTION hagane_package_immutable(rid uuid, tag_ text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM package_settings s, unnest(s.immutable_tags) p WHERE s.repo_id = rid AND hagane_package_glob(tag_, p))
$$;

-- The rules repo rid's packages follow: its own, else its org's, else none.
CREATE FUNCTION hagane_package_rules(rid uuid) RETURNS jsonb
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT s.retention FROM package_settings s WHERE s.repo_id = rid),
    (SELECT o.retention FROM repos r JOIN org_package_settings o ON o.org_id = r.org_id WHERE r.id = rid))
$$;

-- Deletes manifest digest_ of package image_ (or with '' the package) and
-- what only it kept, as hagane_package_delete says, for whoever has
-- checked the caller may: the API's deletion and retention.
CREATE FUNCTION hagane_package_remove(rid uuid, image_ text, digest_ text, now_at timestamptz)
RETURNS TABLE (refused text, digests text[], tags text[])
LANGUAGE plpgsql VOLATILE SET search_path = public, pg_temp AS $$
DECLARE pid uuid; more text[]; freed text[];
BEGIN
  PERFORM pg_advisory_xact_lock(hashtextextended('packages:' || rid, 0));
  refused := ''; digests := '{}'; tags := '{}';
  SELECT p.id INTO pid FROM packages p WHERE p.repo_id = rid AND p.image = image_ FOR UPDATE;
  IF pid IS NULL OR digest_ <> '' AND NOT EXISTS (SELECT 1 FROM package_manifests m WHERE m.package_id = pid AND m.digest = digest_) THEN
    refused := 'missing';
  ELSIF digest_ <> '' AND EXISTS (SELECT 1 FROM package_manifests i WHERE i.package_id = pid AND i.children @> ARRAY[digest_]) THEN
    refused := 'index';
  END IF;
  IF refused <> '' THEN
    RETURN NEXT;
    RETURN;
  END IF;
  IF digest_ = '' THEN
    digests := ARRAY(SELECT m.digest FROM package_manifests m WHERE m.package_id = pid ORDER BY 1);
  ELSE
    digests := ARRAY[digest_];
    LOOP
      more := ARRAY(SELECT m.digest FROM package_manifests m WHERE m.package_id = pid AND m.digest <> ALL(digests)
        AND (m.subject = ANY(digests) OR m.digest IN (SELECT unnest(i.children) FROM package_manifests i WHERE i.package_id = pid AND i.digest = ANY(digests)))
        AND NOT EXISTS (SELECT 1 FROM package_tags t WHERE t.package_id = pid AND t.digest = m.digest)
        AND NOT EXISTS (SELECT 1 FROM package_manifests i WHERE i.package_id = pid AND i.children @> ARRAY[m.digest] AND i.digest <> ALL(digests)));
      EXIT WHEN cardinality(more) = 0;
      digests := digests || more;
    END LOOP;
  END IF;
  freed := ARRAY(SELECT DISTINCT l.layer_digest FROM package_layers l WHERE l.package_id = pid AND l.manifest_digest = ANY(digests));
  WITH d AS (DELETE FROM package_tags t WHERE t.package_id = pid AND t.digest = ANY(digests) RETURNING t.tag)
  SELECT coalesce(array_agg(d.tag ORDER BY d.tag), '{}') INTO tags FROM d;
  INSERT INTO package_garbage AS g (repo_id, image, digest, due_at) SELECT rid, image_, x, now_at + interval '1 hour' FROM unnest(digests) x
  ON CONFLICT (repo_id, image, digest) DO UPDATE SET due_at = excluded.due_at;
  DELETE FROM package_manifests m WHERE m.package_id = pid AND m.digest = ANY(digests);
  UPDATE package_blobs b SET freed_at = now_at WHERE b.repo_id = rid AND b.digest = ANY(freed) AND NOT EXISTS (
    SELECT 1 FROM package_layers l JOIN packages p ON p.id = l.package_id WHERE p.repo_id = rid AND l.layer_digest = b.digest);
  DELETE FROM packages p WHERE p.id = pid AND NOT EXISTS (SELECT 1 FROM package_manifests m WHERE m.package_id = pid);
  RETURN NEXT;
END $$;

CREATE OR REPLACE FUNCTION hagane_package_delete(rid uuid, image_ text, digest_ text, now_at timestamptz)
RETURNS TABLE (refused text, digests text[], tags text[])
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_package_deletes(rid);
  RETURN QUERY SELECT * FROM hagane_package_remove(rid, image_, digest_, now_at);
END $$;

-- For the retention worker: applies the rules of up to lim of the repos
-- that have any and that it hasn't looked at since round_ began, and gives
-- how many tags and manifests went, or -1 when it looked at none: the
-- round is over. Rules count from now_at. A repo a legal hold covers, or that's archived,
-- importing or deleted, keeps everything; each enterprise is done under
-- its hold lock, so a hold placed meanwhile waits and then counts. Each
-- image's batch is one audit record, package.expired, by hagane.
CREATE FUNCTION hagane_package_retain(now_at timestamptz, round_ timestamptz, lim int) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r record; rules jsonb; rule jsonb; x record; done text[]; gone_tags text[]; gone text[]; n bigint := 0; days int; keep int;
  before timestamptz; res record; looked int := 0;
BEGIN
  PERFORM hagane_worker_only();
  FOR r IN
    SELECT rp.id, rp.enterprise_id, rp.org_id FROM repos rp
    WHERE rp.deleted_at IS NULL AND NOT rp.importing AND NOT rp.archived AND EXISTS (SELECT 1 FROM packages p WHERE p.repo_id = rp.id)
      AND hagane_package_rules(rp.id) IS NOT NULL
      AND NOT EXISTS (SELECT 1 FROM package_settings s WHERE s.repo_id = rp.id AND s.retained_at >= round_)
    ORDER BY (SELECT s.retained_at FROM package_settings s WHERE s.repo_id = rp.id) NULLS FIRST, rp.id
    LIMIT lim
  LOOP
    looked := looked + 1;
    PERFORM hagane_hold_lock(r.enterprise_id);
    INSERT INTO package_settings (repo_id, retained_at) VALUES (r.id, round_)
    ON CONFLICT (repo_id) DO UPDATE SET retained_at = excluded.retained_at;
    CONTINUE WHEN hagane_hold_covers(r.enterprise_id, r.org_id, r.id);
    rules := hagane_package_rules(r.id);
    PERFORM pg_advisory_xact_lock(hashtextextended('packages:' || r.id, 0));
    FOR x IN SELECT p.id, p.image FROM packages p WHERE p.repo_id = r.id ORDER BY p.image LOOP
      gone_tags := '{}'; gone := '{}';
      -- Tags, rule by rule.
      FOR rule IN SELECT * FROM jsonb_array_elements(CASE WHEN jsonb_typeof(rules->'tags') = 'array' THEN rules->'tags' ELSE '[]' END) LOOP
        days := (rule->>'older_than_days')::int;
        keep := coalesce((rule->>'keep')::int, 0);
        CONTINUE WHEN days IS NULL OR rule->>'pattern' IS NULL;
        WITH m AS (
          SELECT t.tag, t.moved_at, row_number() OVER (ORDER BY t.moved_at DESC, t.tag DESC) AS nth
          FROM package_tags t WHERE t.package_id = x.id AND hagane_package_glob(t.tag, rule->>'pattern')),
        d AS (
          DELETE FROM package_tags t USING m WHERE t.package_id = x.id AND t.tag = m.tag
            AND m.nth > keep AND m.moved_at < now_at - make_interval(days => days) AND NOT hagane_package_immutable(r.id, t.tag)
          RETURNING t.tag)
        SELECT gone_tags || coalesce(array_agg(d.tag), '{}') INTO gone_tags FROM d;
      END LOOP;
      -- Then untagged versions: not an index's platform, nor what refers
      -- to another that's here; their own go with them.
      days := (rules->>'untagged_days')::int;
      IF days IS NOT NULL THEN
        before := now_at - make_interval(days => days);
        done := '{}';
        FOR res IN
          SELECT m.digest FROM package_manifests m WHERE m.package_id = x.id AND m.created_at < before
            AND NOT EXISTS (SELECT 1 FROM package_tags t WHERE t.package_id = x.id AND t.digest = m.digest)
            AND NOT EXISTS (SELECT 1 FROM package_manifests o WHERE o.package_id = x.id AND o.digest = m.subject)
            AND NOT EXISTS (SELECT 1 FROM package_manifests i WHERE i.package_id = x.id AND i.children @> ARRAY[m.digest])
          ORDER BY m.created_at, m.digest
        LOOP
          CONTINUE WHEN res.digest = ANY(gone);
          SELECT * INTO done FROM (SELECT d.digests FROM hagane_package_remove(r.id, x.image, res.digest, now_at) d WHERE d.refused = '') z;
          gone := gone || coalesce(done, '{}');
        END LOOP;
      END IF;
      IF cardinality(gone_tags) + cardinality(gone) > 0 THEN
        INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_login, actor_kind, resource, detail)
        VALUES (r.enterprise_id, r.org_id, now_at, 'package.expired', 'retention', 'hagane', 'system', 'repo:' || r.id,
          jsonb_build_object('package', jsonb_build_object('image', x.image), 'tags', (SELECT coalesce(jsonb_agg(t ORDER BY t), '[]') FROM unnest(gone_tags) t),
            'count', cardinality(gone), 'digests', (SELECT coalesce(jsonb_agg(g ORDER BY g), '[]') FROM (SELECT g FROM unnest(gone) g ORDER BY g LIMIT 100) z),
            'rules', rules));
        n := n + cardinality(gone_tags) + cardinality(gone);
      END IF;
    END LOOP;
  END LOOP;
  RETURN CASE WHEN looked = 0 THEN -1 ELSE n END;
END $$;
-- +goose StatementEnd


-- +goose StatementBegin
-- The settings, with the rules: the repo's own (NULL: none of its own)
-- and its org's default.
DROP FUNCTION hagane_package_settings(uuid);
CREATE FUNCTION hagane_package_settings(rid uuid) RETURNS TABLE (immutable_tags text[], used bigint, retention jsonb, org_retention jsonb)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT s.immutable_tags FROM package_settings s WHERE s.repo_id = rid), '{}'),
    (SELECT coalesce(sum(b.size), 0)::bigint FROM package_blobs b WHERE b.repo_id = rid AND b.freed_at IS NULL)
    + (SELECT coalesce(sum(m.size), 0)::bigint FROM packages p JOIN package_manifests m ON m.package_id = p.id WHERE p.repo_id = rid),
    (SELECT s.retention FROM package_settings s WHERE s.repo_id = rid),
    (SELECT o.retention FROM repos r JOIN org_package_settings o ON o.org_id = r.org_id WHERE r.id = rid)
  WHERE hagane_package_reads(rid)
$$;

DROP FUNCTION hagane_package_set_settings(uuid, text[]);
CREATE FUNCTION hagane_package_set_settings(rid uuid, immutable text[], retention_ jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT coalesce('repo.settings.write' = ANY(hagane_request_repo_perms(rid)), false) THEN
    RAISE EXCEPTION 'you may not change the repo''s settings' USING ERRCODE = 'insufficient_privilege';
  END IF;
  PERFORM pg_advisory_xact_lock(hashtextextended('packages:' || rid, 0));
  INSERT INTO package_settings (repo_id, immutable_tags, retention) VALUES (rid, immutable, retention_)
  ON CONFLICT (repo_id) DO UPDATE SET immutable_tags = excluded.immutable_tags, retention = excluded.retention;
END $$;

-- An org's default rules, for its owners; NULL when it has none.
CREATE FUNCTION hagane_org_package_settings(oid uuid) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT coalesce('org.packages.read' = ANY(hagane_request_org_perms(oid)), false) THEN
    RAISE EXCEPTION 'you may not see the org''s package settings' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN (SELECT o.retention FROM org_package_settings o WHERE o.org_id = oid);
END $$;

-- Sets them: NULL removes them. Returns what they were, for the audit
-- record.
CREATE FUNCTION hagane_set_org_package_settings(oid uuid, retention_ jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE was jsonb;
BEGIN
  IF hagane_current_principal() IS NULL OR NOT coalesce('org.packages.write' = ANY(hagane_request_org_perms(oid)), false) THEN
    RAISE EXCEPTION 'you may not change the org''s package settings' USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT o.retention INTO was FROM org_package_settings o WHERE o.org_id = oid FOR UPDATE;
  IF retention_ IS NULL THEN
    DELETE FROM org_package_settings o WHERE o.org_id = oid;
  ELSE
    INSERT INTO org_package_settings (org_id, retention) VALUES (oid, retention_)
    ON CONFLICT (org_id) DO UPDATE SET retention = excluded.retention;
  END IF;
  RETURN was;
END $$;

-- The collection window: when it closes, or NULL when it isn't open.
CREATE FUNCTION hagane_registry_window(now_at timestamptz) RETURNS timestamptz
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT w.open_until FROM registry_window w WHERE w.open_until > now_at
$$;

-- Opens it until until_ (or closes it, with NULL), for the operator's
-- command; gives when it was to close.
CREATE FUNCTION hagane_registry_window_set(until_ timestamptz, by_ text, now_at timestamptz) RETURNS timestamptz
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE was timestamptz;
BEGIN
  PERFORM hagane_worker_only();
  SELECT w.open_until INTO was FROM registry_window w WHERE w.open_until > now_at FOR UPDATE;
  DELETE FROM registry_window;
  IF until_ IS NOT NULL THEN
    INSERT INTO registry_window (open_until, opened_by, opened_at) VALUES (until_, by_, now_at);
  END IF;
  RETURN was;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_package_glob(text, text), hagane_package_rules(uuid), hagane_package_remove(uuid, text, text, timestamptz),
  hagane_package_retain(timestamptz, timestamptz, int), hagane_package_settings(uuid), hagane_package_set_settings(uuid, text[], jsonb),
  hagane_org_package_settings(uuid), hagane_set_org_package_settings(uuid, jsonb), hagane_registry_window(timestamptz),
  hagane_registry_window_set(timestamptz, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_package_retain(timestamptz, timestamptz, int), hagane_package_settings(uuid), hagane_package_set_settings(uuid, text[], jsonb),
  hagane_org_package_settings(uuid), hagane_set_org_package_settings(uuid, jsonb), hagane_registry_window(timestamptz),
  hagane_registry_window_set(timestamptz, text, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_registry_window_set(timestamptz, text, timestamptz);
DROP FUNCTION hagane_registry_window(timestamptz);
DROP FUNCTION hagane_set_org_package_settings(uuid, jsonb);
DROP FUNCTION hagane_org_package_settings(uuid);
DROP FUNCTION hagane_package_set_settings(uuid, text[], jsonb);
DROP FUNCTION hagane_package_settings(uuid);
DROP FUNCTION hagane_package_retain(timestamptz, timestamptz, int);
-- +goose StatementBegin
CREATE FUNCTION hagane_package_settings(rid uuid) RETURNS TABLE (immutable_tags text[], used bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT s.immutable_tags FROM package_settings s WHERE s.repo_id = rid), '{}'),
    (SELECT coalesce(sum(b.size), 0)::bigint FROM package_blobs b WHERE b.repo_id = rid AND b.freed_at IS NULL)
    + (SELECT coalesce(sum(m.size), 0)::bigint FROM packages p JOIN package_manifests m ON m.package_id = p.id WHERE p.repo_id = rid)
  WHERE hagane_package_reads(rid)
$$;

CREATE FUNCTION hagane_package_set_settings(rid uuid, immutable text[]) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT coalesce('repo.settings.write' = ANY(hagane_request_repo_perms(rid)), false) THEN
    RAISE EXCEPTION 'you may not change the repo''s settings' USING ERRCODE = 'insufficient_privilege';
  END IF;
  PERFORM pg_advisory_xact_lock(hashtextextended('packages:' || rid, 0));
  INSERT INTO package_settings (repo_id, immutable_tags) VALUES (rid, immutable)
  ON CONFLICT (repo_id) DO UPDATE SET immutable_tags = excluded.immutable_tags;
END $$;

CREATE OR REPLACE FUNCTION hagane_package_delete(rid uuid, image_ text, digest_ text, now_at timestamptz)
RETURNS TABLE (refused text, digests text[], tags text[])
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE pid uuid; more text[]; freed text[];
BEGIN
  PERFORM hagane_package_deletes(rid);
  PERFORM pg_advisory_xact_lock(hashtextextended('packages:' || rid, 0));
  refused := ''; digests := '{}'; tags := '{}';
  SELECT p.id INTO pid FROM packages p WHERE p.repo_id = rid AND p.image = image_ FOR UPDATE;
  IF pid IS NULL OR digest_ <> '' AND NOT EXISTS (SELECT 1 FROM package_manifests m WHERE m.package_id = pid AND m.digest = digest_) THEN
    refused := 'missing';
  ELSIF digest_ <> '' AND EXISTS (SELECT 1 FROM package_manifests i WHERE i.package_id = pid AND i.children @> ARRAY[digest_]) THEN
    refused := 'index';
  END IF;
  IF refused <> '' THEN
    RETURN NEXT;
    RETURN;
  END IF;
  IF digest_ = '' THEN
    digests := ARRAY(SELECT m.digest FROM package_manifests m WHERE m.package_id = pid ORDER BY 1);
  ELSE
    digests := ARRAY[digest_];
    LOOP
      more := ARRAY(SELECT m.digest FROM package_manifests m WHERE m.package_id = pid AND m.digest <> ALL(digests)
        AND (m.subject = ANY(digests) OR m.digest IN (SELECT unnest(i.children) FROM package_manifests i WHERE i.package_id = pid AND i.digest = ANY(digests)))
        AND NOT EXISTS (SELECT 1 FROM package_tags t WHERE t.package_id = pid AND t.digest = m.digest)
        AND NOT EXISTS (SELECT 1 FROM package_manifests i WHERE i.package_id = pid AND i.children @> ARRAY[m.digest] AND i.digest <> ALL(digests)));
      EXIT WHEN cardinality(more) = 0;
      digests := digests || more;
    END LOOP;
  END IF;
  freed := ARRAY(SELECT DISTINCT l.layer_digest FROM package_layers l WHERE l.package_id = pid AND l.manifest_digest = ANY(digests));
  WITH d AS (DELETE FROM package_tags t WHERE t.package_id = pid AND t.digest = ANY(digests) RETURNING t.tag)
  SELECT coalesce(array_agg(d.tag ORDER BY d.tag), '{}') INTO tags FROM d;
  INSERT INTO package_garbage AS g (repo_id, image, digest, due_at) SELECT rid, image_, x, now_at + interval '1 hour' FROM unnest(digests) x
  ON CONFLICT (repo_id, image, digest) DO UPDATE SET due_at = excluded.due_at;
  DELETE FROM package_manifests m WHERE m.package_id = pid AND m.digest = ANY(digests);
  UPDATE package_blobs b SET freed_at = now_at WHERE b.repo_id = rid AND b.digest = ANY(freed) AND NOT EXISTS (
    SELECT 1 FROM package_layers l JOIN packages p ON p.id = l.package_id WHERE p.repo_id = rid AND l.layer_digest = b.digest);
  DELETE FROM packages p WHERE p.id = pid AND NOT EXISTS (SELECT 1 FROM package_manifests m WHERE m.package_id = pid);
  RETURN NEXT;
END $$;

CREATE OR REPLACE FUNCTION hagane_package_immutable(rid uuid, tag_ text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM package_settings s, unnest(s.immutable_tags) p WHERE s.repo_id = rid
    AND tag_ ~ ('^' || replace(replace(replace(p, '.', '\.'), '*', '.*'), '?', '.') || '$'))
$$;
-- +goose StatementEnd
DROP FUNCTION hagane_package_remove(uuid, text, text, timestamptz);
DROP FUNCTION hagane_package_rules(uuid);
DROP FUNCTION hagane_package_glob(text, text);
DROP INDEX package_manifests_created;
DROP TABLE registry_window;
DROP TABLE org_package_settings;
ALTER TABLE package_settings DROP COLUMN retained_at, DROP COLUMN retention, ALTER COLUMN immutable_tags DROP DEFAULT;
