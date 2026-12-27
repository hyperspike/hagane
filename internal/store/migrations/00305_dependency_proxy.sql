-- The dependency proxy, P1 (docs/design/dependency-proxy.md): an org's
-- pull-through cache of other registries' container images, at
-- {org}/proxy/{alias}/{image} on the registry's door.
--
-- package_upstreams is what an org's owners configure: the format (oci
-- now; npm, pypi and maven later), the alias, the URL, an optional sealed
-- password, the image patterns that may be pulled, and two TTLs. Docker
-- Hub (docker.io) is every org's, off until an owner turns it on: it has
-- no row until then.
--
-- The cache is keyed by the upstream's id, so two upstreams never serve
-- each other's images: manifests and tags here (a manifest's bytes
-- included, at most 4 MiB), blobs in distribution under p/{upstream id},
-- recorded in proxy_blobs. Who may pull through is hagane_proxy_caller:
-- the org's members, with a credential that carries repo.packages.read,
-- and running jobs of its repos that may read packages. Every function
-- below checks it.
--
-- `proxy` as a repo's name is reserved in orgs with an upstream on: one
-- can't be turned on while the org has a repo of that name, and no repo
-- can take the name while one is on.

-- +goose Up
CREATE TABLE package_upstreams (
  id             uuid PRIMARY KEY,
  org_id         uuid NOT NULL REFERENCES orgs ON DELETE CASCADE,
  format         text NOT NULL CHECK (format IN ('oci')),
  alias          text NOT NULL CHECK (alias ~ '^[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*$' AND length(alias) <= 64),
  url            text NOT NULL CHECK (length(url) <= 2048), -- '' for Docker Hub's
  enabled        boolean NOT NULL DEFAULT false,
  username       text NOT NULL DEFAULT '' CHECK (length(username) <= 255),
  password       text,                                     -- sealed (secrets.AAD package_upstreams.password.{id})
  images         text[] NOT NULL DEFAULT '{}' CHECK (cardinality(images) <= 50),
  tag_ttl        int NOT NULL DEFAULT 600 CHECK (tag_ttl BETWEEN 0 AND 604800),
  cache_days     int NOT NULL DEFAULT 30 CHECK (cache_days BETWEEN 1 AND 3650),
  created_at     timestamptz NOT NULL,
  updated_at     timestamptz NOT NULL,
  updated_by     uuid,
  UNIQUE (org_id, format, alias)
);
ALTER TABLE package_upstreams ENABLE ROW LEVEL SECURITY; -- no policies: the functions are the way in

CREATE TABLE proxy_manifests (
  upstream_id uuid NOT NULL REFERENCES package_upstreams ON DELETE CASCADE,
  image       text NOT NULL,
  digest      text NOT NULL,
  media_type  text NOT NULL,
  body        bytea NOT NULL CHECK (length(body) <= 4194304),
  fetched_at  timestamptz NOT NULL,
  pulled_at   timestamptz NOT NULL,
  PRIMARY KEY (upstream_id, image, digest)
);
ALTER TABLE proxy_manifests ENABLE ROW LEVEL SECURITY;
CREATE INDEX proxy_manifests_pulled ON proxy_manifests (pulled_at);

CREATE TABLE proxy_tags (
  upstream_id uuid NOT NULL,
  image       text NOT NULL,
  tag         text NOT NULL,
  digest      text NOT NULL,
  checked_at  timestamptz NOT NULL, -- when the upstream last said so
  pulled_at   timestamptz NOT NULL,
  PRIMARY KEY (upstream_id, image, tag),
  FOREIGN KEY (upstream_id, image, digest) REFERENCES proxy_manifests ON DELETE CASCADE
);
ALTER TABLE proxy_tags ENABLE ROW LEVEL SECURITY;
CREATE INDEX proxy_tags_manifest ON proxy_tags (upstream_id, image, digest);
CREATE INDEX proxy_tags_pulled ON proxy_tags (pulled_at);

CREATE TABLE proxy_blobs (
  upstream_id uuid NOT NULL REFERENCES package_upstreams ON DELETE CASCADE,
  digest      text NOT NULL,
  size        bigint NOT NULL CHECK (size >= 0),
  fetched_at  timestamptz NOT NULL,
  pulled_at   timestamptz NOT NULL,
  PRIMARY KEY (upstream_id, digest)
);
ALTER TABLE proxy_blobs ENABLE ROW LEVEL SECURITY;
CREATE INDEX proxy_blobs_digest ON proxy_blobs (digest);
CREATE INDEX proxy_blobs_pulled ON proxy_blobs (pulled_at);

-- +goose StatementBegin
-- Whether the caller may pull through org oid's upstreams: 'ok'; 'scope'
-- for one of the org's whose credential doesn't carry repo.packages.read
-- (or names only other orgs' repos); 'no' for anyone else. A job token
-- counts while its task runs, for a repo of the org's; its permissions are
-- the job's. Nobody signed in is 'no': anonymous pulls never fetch.
CREATE FUNCTION hagane_proxy_caller(oid uuid) RETURNS text
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); c uuid := hagane_current_credential(); cred credentials;
BEGIN
  IF me IS NULL OR NOT EXISTS (SELECT 1 FROM orgs o WHERE o.id = oid AND o.deleted_at IS NULL AND o.personal_principal_id IS NULL) THEN
    RETURN 'no';
  END IF;
  IF c IS NOT NULL THEN
    SELECT * INTO cred FROM credentials x WHERE x.id = c;
    IF NOT FOUND THEN
      RETURN 'no';
    END IF;
    IF cred.task_id IS NOT NULL THEN
      IF NOT EXISTS (SELECT 1 FROM job_tasks t WHERE t.id = cred.task_id AND t.status = 'running')
         OR NOT EXISTS (SELECT 1 FROM repos r WHERE r.id = ANY(cred.repo_ids) AND r.org_id = oid AND r.deleted_at IS NULL) THEN
        RETURN 'no';
      END IF;
      RETURN CASE WHEN 'repo.packages.read' = ANY(cred.permissions) THEN 'ok' ELSE 'scope' END;
    END IF;
  END IF;
  IF NOT hagane_is_org_member(me, oid) OR NOT hagane_sso_satisfied(me, c, oid) THEN
    RETURN 'no';
  END IF;
  IF c IS NOT NULL AND (cred.permissions IS NOT NULL AND NOT 'repo.packages.read' = ANY(cred.permissions)
     OR cred.repo_ids IS NOT NULL AND NOT EXISTS (SELECT 1 FROM repos r WHERE r.id = ANY(cred.repo_ids) AND r.org_id = oid)) THEN
    RETURN 'scope';
  END IF;
  RETURN 'ok';
END $$;

-- Whether the caller may pull through upstream uid, which must be on.
CREATE FUNCTION hagane_proxy_may(uid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT hagane_proxy_caller(u.org_id) = 'ok' FROM package_upstreams u WHERE u.id = uid AND u.enabled), false)
$$;

CREATE FUNCTION hagane_proxy_check(uid uuid) RETURNS void
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_proxy_may(uid) THEN
    RAISE EXCEPTION 'you may not pull through that upstream' USING ERRCODE = 'insufficient_privilege';
  END IF;
END $$;

-- What the door makes of {org}/proxy/{alias}/…: route 'repo' when it's
-- an ordinary repo's name (no such org, a personal one, an org with no
-- upstream on, or one with a repo named proxy); else 'ok' with the
-- upstream, 'scope' (see hagane_proxy_caller), or 'none' when there's no
-- such upstream on, or the caller isn't the org's.
CREATE FUNCTION hagane_proxy_upstream(org_login text, alias_ text)
RETURNS TABLE (route text, id uuid, url text, username text, password text, images text[], tag_ttl int)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE oid uuid; who text; u package_upstreams;
BEGIN
  route := 'repo';
  SELECT o.id INTO oid FROM orgs o WHERE lower(o.login) = lower(org_login) AND o.deleted_at IS NULL AND o.personal_principal_id IS NULL;
  IF oid IS NULL OR NOT EXISTS (SELECT 1 FROM package_upstreams x WHERE x.org_id = oid AND x.enabled)
     OR EXISTS (SELECT 1 FROM repos r WHERE r.org_id = oid AND lower(r.name) = 'proxy' AND r.deleted_at IS NULL) THEN
    RETURN NEXT;
    RETURN;
  END IF;
  who := hagane_proxy_caller(oid);
  SELECT * INTO u FROM package_upstreams x WHERE x.org_id = oid AND x.format = 'oci' AND x.alias = lower(alias_) AND x.enabled;
  IF who = 'no' OR u.id IS NULL THEN
    route := 'none';
  ELSIF who = 'scope' THEN
    route := 'scope';
  ELSE
    route := 'ok';
    id := u.id; url := u.url; username := u.username; password := u.password; images := u.images; tag_ttl := u.tag_ttl;
  END IF;
  RETURN NEXT;
END $$;

-- The bytes org oid's cache holds.
CREATE FUNCTION hagane_proxy_used(oid uuid) RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT (SELECT coalesce(sum(b.size), 0) FROM proxy_blobs b JOIN package_upstreams u ON u.id = b.upstream_id WHERE u.org_id = oid)::bigint
       + (SELECT coalesce(sum(length(m.body)), 0) FROM proxy_manifests m JOIN package_upstreams u ON u.id = m.upstream_id WHERE u.org_id = oid)::bigint
$$;

-- A cached manifest: by digest, or by tag with when the upstream last
-- confirmed it; no row when there's none. A pull moves pulled_at, at most
-- hourly.
CREATE FUNCTION hagane_proxy_find(uid uuid, image_ text, ref_ text, now_at timestamptz)
RETURNS TABLE (digest text, media_type text, body bytea, checked_at timestamptz)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE d text;
BEGIN
  PERFORM hagane_proxy_check(uid);
  IF ref_ LIKE 'sha256:%' THEN
    d := ref_;
  ELSE
    UPDATE proxy_tags t SET pulled_at = now_at WHERE t.upstream_id = uid AND t.image = image_ AND t.tag = ref_ AND t.pulled_at < now_at - interval '1 hour';
    SELECT t.digest INTO d FROM proxy_tags t WHERE t.upstream_id = uid AND t.image = image_ AND t.tag = ref_;
  END IF;
  UPDATE proxy_manifests m SET pulled_at = now_at WHERE m.upstream_id = uid AND m.image = image_ AND m.digest = d AND m.pulled_at < now_at - interval '1 hour';
  RETURN QUERY SELECT m.digest, m.media_type, m.body,
    coalesce((SELECT t.checked_at FROM proxy_tags t WHERE t.upstream_id = uid AND t.image = image_ AND t.tag = ref_), m.fetched_at)
  FROM proxy_manifests m WHERE m.upstream_id = uid AND m.image = image_ AND m.digest = d;
END $$;

-- The upstream said tag_ still names what's cached.
CREATE FUNCTION hagane_proxy_checked(uid uuid, image_ text, tag_ text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_proxy_check(uid);
  UPDATE proxy_tags t SET checked_at = now_at WHERE t.upstream_id = uid AND t.image = image_ AND t.tag = tag_;
END $$;

-- The upstream says tag_ is gone.
CREATE FUNCTION hagane_proxy_untag(uid uuid, image_ text, tag_ text) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_proxy_check(uid);
  DELETE FROM proxy_tags t WHERE t.upstream_id = uid AND t.image = image_ AND t.tag = tag_;
END $$;

-- Caches a manifest the upstream gave for image_ (and tag_, unless ''),
-- whose digest the door has checked; false when it would pass the org's
-- quota, and nothing is stored.
CREATE FUNCTION hagane_proxy_put(uid uuid, image_ text, digest_ text, media_type_ text, body_ bytea, tag_ text, quota bigint, now_at timestamptz)
RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE oid uuid;
BEGIN
  PERFORM hagane_proxy_check(uid);
  SELECT u.org_id INTO oid FROM package_upstreams u WHERE u.id = uid;
  PERFORM pg_advisory_xact_lock(hashtextextended('proxy-cache:' || oid, 0));
  IF NOT EXISTS (SELECT 1 FROM proxy_manifests m WHERE m.upstream_id = uid AND m.image = image_ AND m.digest = digest_) THEN
    IF hagane_proxy_used(oid) + length(body_) > quota THEN
      RETURN false;
    END IF;
    INSERT INTO proxy_manifests (upstream_id, image, digest, media_type, body, fetched_at, pulled_at)
    VALUES (uid, image_, digest_, media_type_, body_, now_at, now_at);
  END IF;
  IF tag_ <> '' THEN
    INSERT INTO proxy_tags AS t (upstream_id, image, tag, digest, checked_at, pulled_at) VALUES (uid, image_, tag_, digest_, now_at, now_at)
    ON CONFLICT (upstream_id, image, tag) DO UPDATE SET digest = excluded.digest, checked_at = excluded.checked_at, pulled_at = excluded.pulled_at;
  END IF;
  RETURN true;
END $$;

-- A cached blob's size, or -1. A pull moves pulled_at, at most hourly.
CREATE FUNCTION hagane_proxy_blob(uid uuid, digest_ text, now_at timestamptz) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n bigint;
BEGIN
  PERFORM hagane_proxy_check(uid);
  UPDATE proxy_blobs b SET pulled_at = now_at WHERE b.upstream_id = uid AND b.digest = digest_ AND b.pulled_at < now_at - interval '1 hour';
  SELECT b.size INTO n FROM proxy_blobs b WHERE b.upstream_id = uid AND b.digest = digest_;
  RETURN coalesce(n, -1);
END $$;

-- Another upstream whose cache has digest_, to mount it from once this
-- one's upstream has said it has it too; NULL for none.
CREATE FUNCTION hagane_proxy_blob_elsewhere(uid uuid, digest_ text, OUT upstream_id uuid, OUT size bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_proxy_check(uid);
  SELECT b.upstream_id, b.size INTO upstream_id, size FROM proxy_blobs b WHERE b.digest = digest_ AND b.upstream_id <> uid ORDER BY b.fetched_at LIMIT 1;
END $$;

-- Records a blob distribution now has under p/{uid}; false when it would
-- pass the org's quota.
CREATE FUNCTION hagane_proxy_add_blob(uid uuid, digest_ text, size_ bigint, quota bigint, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE oid uuid;
BEGIN
  PERFORM hagane_proxy_check(uid);
  SELECT u.org_id INTO oid FROM package_upstreams u WHERE u.id = uid;
  PERFORM pg_advisory_xact_lock(hashtextextended('proxy-cache:' || oid, 0));
  IF EXISTS (SELECT 1 FROM proxy_blobs b WHERE b.upstream_id = uid AND b.digest = digest_) THEN
    RETURN true;
  END IF;
  IF hagane_proxy_used(oid) + size_ > quota THEN
    RETURN false;
  END IF;
  INSERT INTO proxy_blobs (upstream_id, digest, size, fetched_at, pulled_at) VALUES (uid, digest_, size_, now_at, now_at);
  RETURN true;
END $$;

-- distribution no longer has a blob recorded here (its own collector ran):
-- it's fetched again.
CREATE FUNCTION hagane_proxy_forget_blob(uid uuid, digest_ text) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_proxy_check(uid);
  DELETE FROM proxy_blobs b WHERE b.upstream_id = uid AND b.digest = digest_;
END $$;

-- A lease on digests (00229), for a fetch into p/{uid}.
CREATE FUNCTION hagane_proxy_lease(uid uuid, digests text[], now_at timestamptz) RETURNS bigint[]
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE d text; ids bigint[] := '{}'; id_ bigint;
BEGIN
  PERFORM hagane_proxy_check(uid);
  FOREACH d IN ARRAY (SELECT array_agg(DISTINCT x ORDER BY x) FROM unnest(digests) x) LOOP
    PERFORM pg_advisory_xact_lock_shared(hashtextextended('package-blob:' || d, 0));
    INSERT INTO package_leases (digest, taken_at) VALUES (d, now_at) RETURNING id INTO id_;
    ids := ids || id_;
  END LOOP;
  RETURN ids;
END $$;

-- For the retention worker: what no one has pulled for its upstream's
-- cache_days goes; tags, then manifests no tag names, then blobs. Their
-- bytes are then garbage for the collector (hagane_package_unnamed).
CREATE FUNCTION hagane_proxy_expire(now_at timestamptz, OUT tags bigint, OUT manifests bigint, OUT blobs bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  WITH d AS (DELETE FROM proxy_tags t USING package_upstreams u
             WHERE u.id = t.upstream_id AND t.pulled_at < now_at - make_interval(days => u.cache_days) RETURNING 1)
  SELECT count(*) INTO tags FROM d;
  WITH d AS (DELETE FROM proxy_manifests m USING package_upstreams u
             WHERE u.id = m.upstream_id AND m.pulled_at < now_at - make_interval(days => u.cache_days)
               AND NOT EXISTS (SELECT 1 FROM proxy_tags t WHERE t.upstream_id = m.upstream_id AND t.image = m.image AND t.digest = m.digest)
             RETURNING 1)
  SELECT count(*) INTO manifests FROM d;
  WITH d AS (DELETE FROM proxy_blobs b USING package_upstreams u
             WHERE u.id = b.upstream_id AND b.pulled_at < now_at - make_interval(days => u.cache_days) RETURNING 1)
  SELECT count(*) INTO blobs FROM d;
END $$;

-- 00229's, with the proxy's cached blobs named too.
CREATE OR REPLACE FUNCTION hagane_package_unnamed(digests text[], freed_since timestamptz, now_at timestamptz) RETURNS text[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN ARRAY(SELECT d FROM unnest(digests) d
    WHERE NOT EXISTS (SELECT 1 FROM package_blobs b WHERE b.digest = d AND (b.freed_at IS NULL OR b.freed_at > freed_since))
      AND NOT EXISTS (SELECT 1 FROM package_manifests m WHERE m.digest = d)
      AND NOT EXISTS (SELECT 1 FROM package_garbage g WHERE g.digest = d)
      AND NOT EXISTS (SELECT 1 FROM proxy_blobs p WHERE p.digest = d)
      AND NOT EXISTS (SELECT 1 FROM package_leases l WHERE l.digest = d AND l.taken_at > now_at - interval '1 day')
    ORDER BY d);
END $$;

-- ---- The settings: for the org's owners ----

-- The org's upstreams of format_, with Docker Hub's default (no id, off)
-- when it has no row; and the bytes its cache holds.
CREATE FUNCTION hagane_package_upstreams(oid uuid, format_ text)
RETURNS TABLE (id uuid, alias text, url text, enabled boolean, username text, has_password boolean, images text[], tag_ttl int,
               cache_days int, created_at timestamptz, updated_at timestamptz, used bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT coalesce('org.packages.read' = ANY(hagane_request_org_perms(oid)), false) THEN
    RAISE EXCEPTION 'you may not see the org''s package settings' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN QUERY
    SELECT u.id, u.alias, u.url, u.enabled, u.username, u.password IS NOT NULL, u.images, u.tag_ttl, u.cache_days, u.created_at, u.updated_at,
      (SELECT coalesce(sum(b.size), 0) FROM proxy_blobs b WHERE b.upstream_id = u.id)::bigint
      + (SELECT coalesce(sum(length(m.body)), 0) FROM proxy_manifests m WHERE m.upstream_id = u.id)::bigint
    FROM package_upstreams u WHERE u.org_id = oid AND u.format = format_
    UNION ALL
    SELECT NULL::uuid, 'docker.io', '', false, '', false, '{}'::text[], 600, 30, NULL::timestamptz, NULL::timestamptz, 0::bigint
    WHERE format_ = 'oci' AND NOT EXISTS (SELECT 1 FROM package_upstreams u WHERE u.org_id = oid AND u.format = 'oci' AND u.alias = 'docker.io')
    ORDER BY 2;
END $$;

-- An upstream as the audit log has it: never its password.
CREATE FUNCTION hagane_package_upstream_json(u package_upstreams) RETURNS jsonb
LANGUAGE sql IMMUTABLE SET search_path = public, pg_temp AS $$
  SELECT jsonb_build_object('alias', u.alias, 'format', u.format, 'url', u.url, 'enabled', u.enabled, 'username', u.username,
    'has_password', u.password IS NOT NULL, 'images', to_jsonb(u.images), 'tag_ttl_seconds', u.tag_ttl, 'cache_days', u.cache_days)
$$;

-- Creates or changes upstream alias_ of org oid. A new one gets id_, which
-- its password (already sealed under it) is bound to; keep_password keeps
-- the one there. Returns what it was (NULL for a new one) and is now.
-- Turning one on is refused while the org has a repo named proxy.
CREATE FUNCTION hagane_set_package_upstream(oid uuid, id_ uuid, format_ text, alias_ text, url_ text, enabled_ boolean, username_ text,
  password_ text, keep_password boolean, images_ text[], tag_ttl_ int, cache_days_ int, now_at timestamptz, OUT was jsonb, OUT became jsonb)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE u package_upstreams;
BEGIN
  IF hagane_current_principal() IS NULL OR NOT coalesce('org.packages.write' = ANY(hagane_request_org_perms(oid)), false) THEN
    RAISE EXCEPTION 'you may not change the org''s package settings' USING ERRCODE = 'insufficient_privilege';
  END IF;
  PERFORM pg_advisory_xact_lock(hashtextextended('proxy:' || oid, 0));
  IF enabled_ AND EXISTS (SELECT 1 FROM repos r WHERE r.org_id = oid AND lower(r.name) = 'proxy' AND r.deleted_at IS NULL) THEN
    RAISE EXCEPTION 'the org has a repository named proxy' USING ERRCODE = 'unique_violation', CONSTRAINT = 'package_upstreams_proxy_repo';
  END IF;
  SELECT * INTO u FROM package_upstreams x WHERE x.org_id = oid AND x.format = format_ AND x.alias = alias_ FOR UPDATE;
  IF u.id IS NULL THEN
    INSERT INTO package_upstreams (id, org_id, format, alias, url, enabled, username, password, images, tag_ttl, cache_days, created_at, updated_at, updated_by)
    VALUES (id_, oid, format_, alias_, url_, enabled_, username_, CASE WHEN keep_password THEN NULL ELSE password_ END, images_, tag_ttl_, cache_days_,
      now_at, now_at, hagane_current_principal())
    RETURNING * INTO u;
    became := hagane_package_upstream_json(u);
    RETURN;
  END IF;
  IF NOT keep_password AND password_ IS NOT NULL AND u.id <> id_ THEN
    -- Sealed for another row than this: someone created it meanwhile.
    RAISE EXCEPTION 'the upstream changed meanwhile' USING ERRCODE = 'serialization_failure';
  END IF;
  was := hagane_package_upstream_json(u);
  UPDATE package_upstreams x SET url = url_, enabled = enabled_, username = username_,
    password = CASE WHEN keep_password THEN x.password ELSE password_ END, images = images_, tag_ttl = tag_ttl_, cache_days = cache_days_,
    updated_at = now_at, updated_by = hagane_current_principal()
  WHERE x.id = u.id RETURNING * INTO u;
  became := hagane_package_upstream_json(u);
END $$;

-- Deletes upstream alias_ of org oid, its credential and its cache; gives
-- what it was, NULL when there was none.
CREATE FUNCTION hagane_delete_package_upstream(oid uuid, format_ text, alias_ text) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE u package_upstreams;
BEGIN
  IF hagane_current_principal() IS NULL OR NOT coalesce('org.packages.write' = ANY(hagane_request_org_perms(oid)), false) THEN
    RAISE EXCEPTION 'you may not change the org''s package settings' USING ERRCODE = 'insufficient_privilege';
  END IF;
  PERFORM pg_advisory_xact_lock(hashtextextended('proxy:' || oid, 0));
  DELETE FROM package_upstreams x WHERE x.org_id = oid AND x.format = format_ AND x.alias = alias_ RETURNING * INTO u;
  IF u.id IS NULL THEN
    RETURN NULL;
  END IF;
  RETURN hagane_package_upstream_json(u);
END $$;

-- No repo takes the name proxy in an org with an upstream on: created,
-- renamed, moved or restored. It's refused as the name being taken, which
-- every way of naming a repo reports already.
CREATE FUNCTION hagane_repos_proxy_name() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF TG_OP = 'UPDATE' AND lower(OLD.name) = 'proxy' AND OLD.org_id = NEW.org_id AND OLD.deleted_at IS NULL THEN
    RETURN NEW;
  END IF;
  PERFORM pg_advisory_xact_lock(hashtextextended('proxy:' || NEW.org_id, 0));
  IF EXISTS (SELECT 1 FROM package_upstreams u WHERE u.org_id = NEW.org_id AND u.enabled) THEN
    RAISE EXCEPTION 'proxy is the name of the org''s dependency proxy' USING ERRCODE = 'unique_violation', CONSTRAINT = 'repos_live_name';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd

CREATE TRIGGER repos_proxy_name BEFORE INSERT OR UPDATE OF name, org_id, deleted_at ON repos
  FOR EACH ROW WHEN (lower(NEW.name) = 'proxy' AND NEW.deleted_at IS NULL) EXECUTE FUNCTION hagane_repos_proxy_name();

REVOKE ALL ON FUNCTION hagane_proxy_caller(uuid), hagane_proxy_may(uuid), hagane_proxy_check(uuid), hagane_proxy_upstream(text, text),
  hagane_proxy_used(uuid), hagane_proxy_find(uuid, text, text, timestamptz), hagane_proxy_checked(uuid, text, text, timestamptz),
  hagane_proxy_untag(uuid, text, text), hagane_proxy_put(uuid, text, text, text, bytea, text, bigint, timestamptz),
  hagane_proxy_blob(uuid, text, timestamptz), hagane_proxy_blob_elsewhere(uuid, text), hagane_proxy_add_blob(uuid, text, bigint, bigint, timestamptz),
  hagane_proxy_forget_blob(uuid, text), hagane_proxy_lease(uuid, text[], timestamptz), hagane_proxy_expire(timestamptz),
  hagane_package_upstreams(uuid, text), hagane_package_upstream_json(package_upstreams),
  hagane_set_package_upstream(uuid, uuid, text, text, text, boolean, text, text, boolean, text[], int, int, timestamptz),
  hagane_delete_package_upstream(uuid, text, text), hagane_repos_proxy_name() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_proxy_upstream(text, text), hagane_proxy_find(uuid, text, text, timestamptz),
  hagane_proxy_checked(uuid, text, text, timestamptz), hagane_proxy_untag(uuid, text, text),
  hagane_proxy_put(uuid, text, text, text, bytea, text, bigint, timestamptz), hagane_proxy_blob(uuid, text, timestamptz),
  hagane_proxy_blob_elsewhere(uuid, text), hagane_proxy_add_blob(uuid, text, bigint, bigint, timestamptz), hagane_proxy_forget_blob(uuid, text),
  hagane_proxy_lease(uuid, text[], timestamptz), hagane_proxy_expire(timestamptz), hagane_package_upstreams(uuid, text),
  hagane_set_package_upstream(uuid, uuid, text, text, text, boolean, text, text, boolean, text[], int, int, timestamptz),
  hagane_delete_package_upstream(uuid, text, text) TO hagane_app;

-- +goose Down
DROP TRIGGER repos_proxy_name ON repos;
DROP FUNCTION hagane_repos_proxy_name();
DROP FUNCTION hagane_delete_package_upstream(uuid, text, text);
DROP FUNCTION hagane_set_package_upstream(uuid, uuid, text, text, text, boolean, text, text, boolean, text[], int, int, timestamptz);
DROP FUNCTION hagane_package_upstream_json(package_upstreams);
DROP FUNCTION hagane_package_upstreams(uuid, text);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_package_unnamed(digests text[], freed_since timestamptz, now_at timestamptz) RETURNS text[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN ARRAY(SELECT d FROM unnest(digests) d
    WHERE NOT EXISTS (SELECT 1 FROM package_blobs b WHERE b.digest = d AND (b.freed_at IS NULL OR b.freed_at > freed_since))
      AND NOT EXISTS (SELECT 1 FROM package_manifests m WHERE m.digest = d)
      AND NOT EXISTS (SELECT 1 FROM package_garbage g WHERE g.digest = d)
      AND NOT EXISTS (SELECT 1 FROM package_leases l WHERE l.digest = d AND l.taken_at > now_at - interval '1 day')
    ORDER BY d);
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_proxy_expire(timestamptz);
DROP FUNCTION hagane_proxy_lease(uuid, text[], timestamptz);
DROP FUNCTION hagane_proxy_forget_blob(uuid, text);
DROP FUNCTION hagane_proxy_add_blob(uuid, text, bigint, bigint, timestamptz);
DROP FUNCTION hagane_proxy_blob_elsewhere(uuid, text);
DROP FUNCTION hagane_proxy_blob(uuid, text, timestamptz);
DROP FUNCTION hagane_proxy_put(uuid, text, text, text, bytea, text, bigint, timestamptz);
DROP FUNCTION hagane_proxy_untag(uuid, text, text);
DROP FUNCTION hagane_proxy_checked(uuid, text, text, timestamptz);
DROP FUNCTION hagane_proxy_find(uuid, text, text, timestamptz);
DROP FUNCTION hagane_proxy_used(uuid);
DROP FUNCTION hagane_proxy_upstream(text, text);
DROP FUNCTION hagane_proxy_check(uuid);
DROP FUNCTION hagane_proxy_may(uuid);
DROP FUNCTION hagane_proxy_caller(uuid);
DROP TABLE proxy_blobs;
DROP TABLE proxy_tags;
DROP TABLE proxy_manifests;
DROP TABLE package_upstreams;
