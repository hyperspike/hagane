-- The dependency proxy, P2 (docs/design/dependency-proxy.md §9): npm, PyPI
-- and Maven upstreams, behind each org's package registries at
-- /api/packages/{org}/{format}/. A name the org's registry doesn't have
-- is fetched from an upstream of the format and cached: the upstream's
-- document of it (npm's packument, PyPI's project page, Maven's
-- maven-metadata.xml) in proxy_pkg_docs, re-checked after the upstream's
-- TTL, and each file fetched in the blob store, recorded in
-- proxy_pkg_files, immutable once its hash is checked.
--
-- Dependency confusion is the main risk, and the rule is
-- hagane_pkg_is_local: a name the org has, or had, in its own registry
-- is never served from an upstream, whatever version is asked for; and
-- npm's @{org} scope never is. Every cache function checks it again.
--
-- npmjs.org, pypi.org and maven-central are every org's, off until an
-- owner turns them on, as docker.io is. An upstream's patterns (images)
-- say which names it may serve, and blocked which it never may.
--
-- `proxy` as a repo's name is reserved only by an OCI upstream: the
-- package registries' addresses don't use it.

-- +goose Up
ALTER TABLE package_upstreams DROP CONSTRAINT package_upstreams_format_check;
ALTER TABLE package_upstreams ADD CONSTRAINT package_upstreams_format_check CHECK (format IN ('oci', 'npm', 'pypi', 'maven'));
ALTER TABLE package_upstreams ADD COLUMN blocked text[] NOT NULL DEFAULT '{}' CHECK (cardinality(blocked) <= 50);

-- An upstream's document of a name: npm's packument (kind 'full' or
-- 'abbreviated'), PyPI's project page as Hagane reads it (kind 'simple'),
-- Maven's artifact maven-metadata.xml (kind 'metadata').
CREATE TABLE proxy_pkg_docs (
  upstream_id   uuid NOT NULL REFERENCES package_upstreams ON DELETE CASCADE,
  name          text COLLATE "C" NOT NULL CHECK (name <> '' AND length(name) <= 300),
  kind          text NOT NULL CHECK (kind IN ('full', 'abbreviated', 'simple', 'metadata')),
  body          bytea NOT NULL CHECK (length(body) <= 33554432),
  etag          text NOT NULL DEFAULT '' CHECK (length(etag) <= 1024),
  last_modified text NOT NULL DEFAULT '' CHECK (length(last_modified) <= 128),
  base_url      text NOT NULL CHECK (length(base_url) <= 4096), -- where it was fetched from, for its relative links
  fetched_at    timestamptz NOT NULL,
  checked_at    timestamptz NOT NULL, -- when the upstream last said it's current
  pulled_at     timestamptz NOT NULL,
  PRIMARY KEY (upstream_id, name, kind)
);
ALTER TABLE proxy_pkg_docs ENABLE ROW LEVEL SECURITY; -- no policies
CREATE INDEX proxy_pkg_docs_pulled ON proxy_pkg_docs (pulled_at);

-- A file fetched from an upstream, its hash checked against the one the
-- upstream gave; its bytes are the blob store's. Maven's filename is
-- {version}/{file}.
CREATE TABLE proxy_pkg_files (
  upstream_id uuid NOT NULL REFERENCES package_upstreams ON DELETE CASCADE,
  name        text COLLATE "C" NOT NULL CHECK (name <> '' AND length(name) <= 300),
  filename    text COLLATE "C" NOT NULL CHECK (length(filename) BETWEEN 1 AND 400 AND filename !~ '[\\\s]'),
  blob_key    text NOT NULL UNIQUE,
  size        bigint NOT NULL CHECK (size >= 0),
  sha1        text NOT NULL CHECK (sha1 ~ '^[0-9a-f]{40}$'),
  md5         text NOT NULL CHECK (md5 ~ '^[0-9a-f]{32}$'),
  sha256      text NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
  sha512      text NOT NULL CHECK (sha512 ~ '^[0-9a-f]{128}$'),
  fetched_at  timestamptz NOT NULL,
  pulled_at   timestamptz NOT NULL,
  PRIMARY KEY (upstream_id, name, filename)
);
ALTER TABLE proxy_pkg_files ENABLE ROW LEVEL SECURITY;
CREATE INDEX proxy_pkg_files_pulled ON proxy_pkg_files (pulled_at);
-- A file that goes takes its bytes with it, once the backup window has
-- passed (00310's).
CREATE TRIGGER proxy_pkg_files_gone AFTER DELETE ON proxy_pkg_files FOR EACH ROW EXECUTE FUNCTION hagane_pkg_file_gone();

-- +goose StatementBegin
-- Whether name_ is the org's own in format fmt, so that no upstream may
-- ever serve it: npm's @{org} scope, whole; any other format's name that
-- the org's registry has, had (pkg_retired) or is being deployed
-- (pkg_pending). By name, not version: a version only an upstream has is
-- still never served. Whoever asks, and whatever they may read.
CREATE FUNCTION hagane_pkg_is_local(oid uuid, fmt text, name_ text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN fmt = 'npm' THEN
      coalesce((SELECT starts_with(lower(name_), '@' || lower(o.login) || '/') FROM orgs o WHERE o.id = oid), true)
    ELSE
      EXISTS (SELECT 1 FROM pkg_packages p WHERE p.org_id = oid AND p.format = fmt AND p.name = name_)
      OR EXISTS (SELECT 1 FROM pkg_retired x WHERE x.org_id = oid AND x.format = fmt AND x.name = name_)
      OR EXISTS (SELECT 1 FROM pkg_pending x WHERE x.org_id = oid AND x.format = fmt AND x.name = name_)
    END
$$;

-- What the org's registry of format fmt makes of a read of name_ that it
-- doesn't have: route 'none' (no such org, nobody who may pull through,
-- or no upstream of the format on), 'local' (the name is the org's own:
-- hagane_pkg_is_local), 'scope' (see hagane_proxy_caller), or 'ok', one
-- row an upstream that's on, those with patterns first, then by alias.
-- The caller picks the first whose patterns let name_ through, and asks
-- only that one.
CREATE FUNCTION hagane_pkg_upstream(org_login text, fmt text, name_ text)
RETURNS TABLE (route text, id uuid, alias text, url text, username text, password text, images text[], blocked text[], tag_ttl int)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE oid uuid; who text;
BEGIN
  SELECT o.id INTO oid FROM orgs o WHERE lower(o.login) = lower(org_login) AND o.deleted_at IS NULL AND o.personal_principal_id IS NULL;
  IF oid IS NULL OR fmt NOT IN ('npm', 'pypi', 'maven') THEN
    route := 'none';
    RETURN NEXT;
    RETURN;
  END IF;
  IF hagane_pkg_is_local(oid, fmt, name_) THEN
    route := 'local';
    RETURN NEXT;
    RETURN;
  END IF;
  who := hagane_proxy_caller(oid);
  IF who = 'no' OR NOT EXISTS (SELECT 1 FROM package_upstreams u WHERE u.org_id = oid AND u.format = fmt AND u.enabled) THEN
    route := 'none';
    RETURN NEXT;
    RETURN;
  END IF;
  IF who = 'scope' THEN
    route := 'scope';
    RETURN NEXT;
    RETURN;
  END IF;
  RETURN QUERY SELECT 'ok'::text, u.id, u.alias, u.url, u.username, u.password, u.images, u.blocked, u.tag_ttl
    FROM package_upstreams u WHERE u.org_id = oid AND u.format = fmt AND u.enabled
    ORDER BY cardinality(u.images) = 0, u.alias;
END $$;

-- hagane_proxy_check, and that name_ isn't the upstream's org's own.
CREATE FUNCTION hagane_proxy_pkg_check(uid uuid, name_ text) RETURNS void
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE u package_upstreams;
BEGIN
  PERFORM hagane_proxy_check(uid);
  SELECT * INTO u FROM package_upstreams x WHERE x.id = uid;
  IF u.format NOT IN ('npm', 'pypi', 'maven') OR hagane_pkg_is_local(u.org_id, u.format, name_) THEN
    RAISE EXCEPTION 'that name is the org''s own, never an upstream''s' USING ERRCODE = 'insufficient_privilege';
  END IF;
END $$;

-- A cached document; no row when there's none. A read moves pulled_at, at
-- most hourly.
CREATE FUNCTION hagane_proxy_doc(uid uuid, name_ text, kind_ text, now_at timestamptz)
RETURNS TABLE (body bytea, etag text, last_modified text, base_url text, checked_at timestamptz)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_proxy_pkg_check(uid, name_);
  UPDATE proxy_pkg_docs d SET pulled_at = now_at
  WHERE d.upstream_id = uid AND d.name = name_ AND d.kind = kind_ AND d.pulled_at < now_at - interval '1 hour';
  RETURN QUERY SELECT d.body, d.etag, d.last_modified, d.base_url, d.checked_at FROM proxy_pkg_docs d
  WHERE d.upstream_id = uid AND d.name = name_ AND d.kind = kind_;
END $$;

-- Caches a document the upstream gave; false when it would pass the
-- org's quota, and nothing is stored.
CREATE FUNCTION hagane_proxy_put_doc(uid uuid, name_ text, kind_ text, body_ bytea, etag_ text, last_modified_ text, base_url_ text,
  quota bigint, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE oid uuid; was bigint;
BEGIN
  PERFORM hagane_proxy_pkg_check(uid, name_);
  SELECT u.org_id INTO oid FROM package_upstreams u WHERE u.id = uid;
  PERFORM pg_advisory_xact_lock(hashtextextended('proxy-cache:' || oid, 0));
  was := coalesce((SELECT length(d.body) FROM proxy_pkg_docs d WHERE d.upstream_id = uid AND d.name = name_ AND d.kind = kind_), 0);
  IF length(body_) > was AND hagane_proxy_used(oid) - was + length(body_) > quota THEN
    RETURN false;
  END IF;
  INSERT INTO proxy_pkg_docs AS d (upstream_id, name, kind, body, etag, last_modified, base_url, fetched_at, checked_at, pulled_at)
  VALUES (uid, name_, kind_, body_, etag_, last_modified_, base_url_, now_at, now_at, now_at)
  ON CONFLICT (upstream_id, name, kind) DO UPDATE SET body = excluded.body, etag = excluded.etag, last_modified = excluded.last_modified,
    base_url = excluded.base_url, fetched_at = excluded.fetched_at, checked_at = excluded.checked_at, pulled_at = excluded.pulled_at;
  RETURN true;
END $$;

-- The upstream said the cached document is still current.
CREATE FUNCTION hagane_proxy_doc_checked(uid uuid, name_ text, kind_ text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_proxy_pkg_check(uid, name_);
  UPDATE proxy_pkg_docs d SET checked_at = now_at WHERE d.upstream_id = uid AND d.name = name_ AND d.kind = kind_;
END $$;

-- The upstream says it has no such name any more: its documents go. Its
-- files stay until they expire; nothing names them now.
CREATE FUNCTION hagane_proxy_drop_doc(uid uuid, name_ text) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_proxy_pkg_check(uid, name_);
  DELETE FROM proxy_pkg_docs d WHERE d.upstream_id = uid AND d.name = name_;
END $$;

-- A cached file; no row when there's none. A read moves pulled_at, at most
-- hourly.
CREATE FUNCTION hagane_proxy_pkg_file(uid uuid, name_ text, filename_ text, now_at timestamptz)
RETURNS TABLE (blob_key text, size bigint, sha1 text, md5 text, sha256 text, sha512 text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_proxy_pkg_check(uid, name_);
  UPDATE proxy_pkg_files f SET pulled_at = now_at
  WHERE f.upstream_id = uid AND f.name = name_ AND f.filename = filename_ AND f.pulled_at < now_at - interval '1 hour';
  RETURN QUERY SELECT f.blob_key, f.size, f.sha1, f.md5, f.sha256, f.sha512 FROM proxy_pkg_files f
  WHERE f.upstream_id = uid AND f.name = name_ AND f.filename = filename_;
END $$;

-- Records a file now in the blob store under key_, whose hash was
-- checked: 'ok'; 'quota' when it would pass the org's quota; 'exists'
-- when another fetch recorded it meanwhile. With either of those, the
-- caller deletes key_.
CREATE FUNCTION hagane_proxy_put_file(uid uuid, name_ text, filename_ text, key_ text, size_ bigint, sha1_ text, md5_ text, sha256_ text,
  sha512_ text, quota bigint, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE oid uuid;
BEGIN
  PERFORM hagane_proxy_pkg_check(uid, name_);
  SELECT u.org_id INTO oid FROM package_upstreams u WHERE u.id = uid;
  PERFORM pg_advisory_xact_lock(hashtextextended('proxy-cache:' || oid, 0));
  IF EXISTS (SELECT 1 FROM proxy_pkg_files f WHERE f.upstream_id = uid AND f.name = name_ AND f.filename = filename_) THEN
    RETURN 'exists';
  END IF;
  IF hagane_proxy_used(oid) + size_ > quota THEN
    RETURN 'quota';
  END IF;
  INSERT INTO proxy_pkg_files (upstream_id, name, filename, blob_key, size, sha1, md5, sha256, sha512, fetched_at, pulled_at)
  VALUES (uid, name_, filename_, key_, size_, sha1_, md5_, sha256_, sha512_, now_at, now_at);
  RETURN 'ok';
END $$;

-- The blob store no longer has a cached file's bytes: it's fetched again.
CREATE FUNCTION hagane_proxy_forget_file(uid uuid, name_ text, filename_ text) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_proxy_pkg_check(uid, name_);
  DELETE FROM proxy_pkg_files f WHERE f.upstream_id = uid AND f.name = name_ AND f.filename = filename_;
END $$;

-- For the retention worker: package documents and files no one has read
-- for their upstream's cache_days. The files' bytes then go as deleted
-- packages' do (blob_garbage).
CREATE FUNCTION hagane_proxy_pkg_expire(now_at timestamptz, OUT docs bigint, OUT files bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  WITH d AS (DELETE FROM proxy_pkg_docs x USING package_upstreams u
             WHERE u.id = x.upstream_id AND x.pulled_at < now_at - make_interval(days => u.cache_days) RETURNING 1)
  SELECT count(*) INTO docs FROM d;
  WITH d AS (DELETE FROM proxy_pkg_files x USING package_upstreams u
             WHERE u.id = x.upstream_id AND x.pulled_at < now_at - make_interval(days => u.cache_days) RETURNING 1)
  SELECT count(*) INTO files FROM d;
END $$;

-- 00305's, with the package formats' documents and files counted.
CREATE OR REPLACE FUNCTION hagane_proxy_used(oid uuid) RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT (SELECT coalesce(sum(b.size), 0) FROM proxy_blobs b JOIN package_upstreams u ON u.id = b.upstream_id WHERE u.org_id = oid)::bigint
       + (SELECT coalesce(sum(length(m.body)), 0) FROM proxy_manifests m JOIN package_upstreams u ON u.id = m.upstream_id WHERE u.org_id = oid)::bigint
       + (SELECT coalesce(sum(length(d.body)), 0) FROM proxy_pkg_docs d JOIN package_upstreams u ON u.id = d.upstream_id WHERE u.org_id = oid)::bigint
       + (SELECT coalesce(sum(f.size), 0) FROM proxy_pkg_files f JOIN package_upstreams u ON u.id = f.upstream_id WHERE u.org_id = oid)::bigint
$$;

-- 00305's, but only an OCI upstream makes {org}/proxy/ the proxy's.
CREATE OR REPLACE FUNCTION hagane_proxy_upstream(org_login text, alias_ text)
RETURNS TABLE (route text, id uuid, url text, username text, password text, images text[], tag_ttl int)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE oid uuid; who text; u package_upstreams;
BEGIN
  route := 'repo';
  SELECT o.id INTO oid FROM orgs o WHERE lower(o.login) = lower(org_login) AND o.deleted_at IS NULL AND o.personal_principal_id IS NULL;
  IF oid IS NULL OR NOT EXISTS (SELECT 1 FROM package_upstreams x WHERE x.org_id = oid AND x.format = 'oci' AND x.enabled)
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

-- 00305's, likewise: only an OCI upstream reserves the name proxy.
CREATE OR REPLACE FUNCTION hagane_repos_proxy_name() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF TG_OP = 'UPDATE' AND lower(OLD.name) = 'proxy' AND OLD.org_id = NEW.org_id AND OLD.deleted_at IS NULL THEN
    RETURN NEW;
  END IF;
  PERFORM pg_advisory_xact_lock(hashtextextended('proxy:' || NEW.org_id, 0));
  IF EXISTS (SELECT 1 FROM package_upstreams u WHERE u.org_id = NEW.org_id AND u.format = 'oci' AND u.enabled) THEN
    RAISE EXCEPTION 'proxy is the name of the org''s dependency proxy' USING ERRCODE = 'unique_violation', CONSTRAINT = 'repos_live_name';
  END IF;
  RETURN NEW;
END $$;

-- An upstream as the audit log has it: never its password.
CREATE OR REPLACE FUNCTION hagane_package_upstream_json(u package_upstreams) RETURNS jsonb
LANGUAGE sql IMMUTABLE SET search_path = public, pg_temp AS $$
  SELECT jsonb_build_object('alias', u.alias, 'format', u.format, 'url', u.url, 'enabled', u.enabled, 'username', u.username,
    'has_password', u.password IS NOT NULL, 'images', to_jsonb(u.images), 'blocked', to_jsonb(u.blocked), 'tag_ttl_seconds', u.tag_ttl,
    'cache_days', u.cache_days)
$$;
-- +goose StatementEnd

DROP FUNCTION hagane_package_upstreams(uuid, text);
DROP FUNCTION hagane_set_package_upstream(uuid, uuid, text, text, text, boolean, text, text, boolean, text[], int, int, timestamptz);

-- +goose StatementBegin
-- The org's upstreams of format_, with the format's public registry's
-- default (no id, off) when it has no row for it: docker.io, npmjs.org,
-- pypi.org, maven-central; and the bytes each one's cache holds.
CREATE FUNCTION hagane_package_upstreams(oid uuid, format_ text)
RETURNS TABLE (id uuid, alias text, url text, enabled boolean, username text, has_password boolean, images text[], blocked text[], tag_ttl int,
               cache_days int, created_at timestamptz, updated_at timestamptz, used bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE def text := CASE format_ WHEN 'oci' THEN 'docker.io' WHEN 'npm' THEN 'npmjs.org' WHEN 'pypi' THEN 'pypi.org' WHEN 'maven' THEN 'maven-central' END;
BEGIN
  IF NOT coalesce('org.packages.read' = ANY(hagane_request_org_perms(oid)), false) THEN
    RAISE EXCEPTION 'you may not see the org''s package settings' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN QUERY
    SELECT u.id, u.alias, u.url, u.enabled, u.username, u.password IS NOT NULL, u.images, u.blocked, u.tag_ttl, u.cache_days, u.created_at, u.updated_at,
      (SELECT coalesce(sum(b.size), 0) FROM proxy_blobs b WHERE b.upstream_id = u.id)::bigint
      + (SELECT coalesce(sum(length(m.body)), 0) FROM proxy_manifests m WHERE m.upstream_id = u.id)::bigint
      + (SELECT coalesce(sum(length(d.body)), 0) FROM proxy_pkg_docs d WHERE d.upstream_id = u.id)::bigint
      + (SELECT coalesce(sum(f.size), 0) FROM proxy_pkg_files f WHERE f.upstream_id = u.id)::bigint
    FROM package_upstreams u WHERE u.org_id = oid AND u.format = format_
    UNION ALL
    SELECT NULL::uuid, def, '', false, '', false, '{}'::text[], '{}'::text[], 600, 30, NULL::timestamptz, NULL::timestamptz, 0::bigint
    WHERE def IS NOT NULL AND NOT EXISTS (SELECT 1 FROM package_upstreams u WHERE u.org_id = oid AND u.format = format_ AND u.alias = def)
    ORDER BY 2;
END $$;

-- Creates or changes upstream alias_ of format_ in org oid. A new one gets
-- id_, which its password (already sealed under it) is bound to;
-- keep_password keeps the one there. Returns what it was (NULL for a new
-- one) and is now. Turning an OCI upstream on is refused while the org
-- has a repo named proxy.
CREATE FUNCTION hagane_set_package_upstream(oid uuid, id_ uuid, format_ text, alias_ text, url_ text, enabled_ boolean, username_ text,
  password_ text, keep_password boolean, images_ text[], blocked_ text[], tag_ttl_ int, cache_days_ int, now_at timestamptz,
  OUT was jsonb, OUT became jsonb)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE u package_upstreams;
BEGIN
  IF hagane_current_principal() IS NULL OR NOT coalesce('org.packages.write' = ANY(hagane_request_org_perms(oid)), false) THEN
    RAISE EXCEPTION 'you may not change the org''s package settings' USING ERRCODE = 'insufficient_privilege';
  END IF;
  PERFORM pg_advisory_xact_lock(hashtextextended('proxy:' || oid, 0));
  IF format_ = 'oci' AND enabled_ AND EXISTS (SELECT 1 FROM repos r WHERE r.org_id = oid AND lower(r.name) = 'proxy' AND r.deleted_at IS NULL) THEN
    RAISE EXCEPTION 'the org has a repository named proxy' USING ERRCODE = 'unique_violation', CONSTRAINT = 'package_upstreams_proxy_repo';
  END IF;
  SELECT * INTO u FROM package_upstreams x WHERE x.org_id = oid AND x.format = format_ AND x.alias = alias_ FOR UPDATE;
  IF u.id IS NULL THEN
    INSERT INTO package_upstreams (id, org_id, format, alias, url, enabled, username, password, images, blocked, tag_ttl, cache_days,
      created_at, updated_at, updated_by)
    VALUES (id_, oid, format_, alias_, url_, enabled_, username_, CASE WHEN keep_password THEN NULL ELSE password_ END, images_, blocked_,
      tag_ttl_, cache_days_, now_at, now_at, hagane_current_principal())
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
    password = CASE WHEN keep_password THEN x.password ELSE password_ END, images = images_, blocked = blocked_, tag_ttl = tag_ttl_,
    cache_days = cache_days_, updated_at = now_at, updated_by = hagane_current_principal()
  WHERE x.id = u.id RETURNING * INTO u;
  became := hagane_package_upstream_json(u);
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_pkg_is_local(uuid, text, text), hagane_pkg_upstream(text, text, text), hagane_proxy_pkg_check(uuid, text),
  hagane_proxy_doc(uuid, text, text, timestamptz), hagane_proxy_put_doc(uuid, text, text, bytea, text, text, text, bigint, timestamptz),
  hagane_proxy_doc_checked(uuid, text, text, timestamptz), hagane_proxy_drop_doc(uuid, text),
  hagane_proxy_pkg_file(uuid, text, text, timestamptz),
  hagane_proxy_put_file(uuid, text, text, text, bigint, text, text, text, text, bigint, timestamptz),
  hagane_proxy_forget_file(uuid, text, text), hagane_proxy_pkg_expire(timestamptz), hagane_package_upstreams(uuid, text),
  hagane_set_package_upstream(uuid, uuid, text, text, text, boolean, text, text, boolean, text[], text[], int, int, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_pkg_upstream(text, text, text), hagane_proxy_doc(uuid, text, text, timestamptz),
  hagane_proxy_put_doc(uuid, text, text, bytea, text, text, text, bigint, timestamptz), hagane_proxy_doc_checked(uuid, text, text, timestamptz),
  hagane_proxy_drop_doc(uuid, text), hagane_proxy_pkg_file(uuid, text, text, timestamptz),
  hagane_proxy_put_file(uuid, text, text, text, bigint, text, text, text, text, bigint, timestamptz),
  hagane_proxy_forget_file(uuid, text, text), hagane_proxy_pkg_expire(timestamptz), hagane_package_upstreams(uuid, text),
  hagane_set_package_upstream(uuid, uuid, text, text, text, boolean, text, text, boolean, text[], text[], int, int, timestamptz) TO hagane_app;

-- +goose Down
DELETE FROM package_upstreams WHERE format <> 'oci';
DROP FUNCTION hagane_set_package_upstream(uuid, uuid, text, text, text, boolean, text, text, boolean, text[], text[], int, int, timestamptz);
DROP FUNCTION hagane_package_upstreams(uuid, text);
-- +goose StatementBegin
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
    RAISE EXCEPTION 'the upstream changed meanwhile' USING ERRCODE = 'serialization_failure';
  END IF;
  was := hagane_package_upstream_json(u);
  UPDATE package_upstreams x SET url = url_, enabled = enabled_, username = username_,
    password = CASE WHEN keep_password THEN x.password ELSE password_ END, images = images_, tag_ttl = tag_ttl_, cache_days = cache_days_,
    updated_at = now_at, updated_by = hagane_current_principal()
  WHERE x.id = u.id RETURNING * INTO u;
  became := hagane_package_upstream_json(u);
END $$;

CREATE OR REPLACE FUNCTION hagane_package_upstream_json(u package_upstreams) RETURNS jsonb
LANGUAGE sql IMMUTABLE SET search_path = public, pg_temp AS $$
  SELECT jsonb_build_object('alias', u.alias, 'format', u.format, 'url', u.url, 'enabled', u.enabled, 'username', u.username,
    'has_password', u.password IS NOT NULL, 'images', to_jsonb(u.images), 'tag_ttl_seconds', u.tag_ttl, 'cache_days', u.cache_days)
$$;

CREATE OR REPLACE FUNCTION hagane_repos_proxy_name() RETURNS trigger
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

CREATE OR REPLACE FUNCTION hagane_proxy_upstream(org_login text, alias_ text)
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

CREATE OR REPLACE FUNCTION hagane_proxy_used(oid uuid) RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT (SELECT coalesce(sum(b.size), 0) FROM proxy_blobs b JOIN package_upstreams u ON u.id = b.upstream_id WHERE u.org_id = oid)::bigint
       + (SELECT coalesce(sum(length(m.body)), 0) FROM proxy_manifests m JOIN package_upstreams u ON u.id = m.upstream_id WHERE u.org_id = oid)::bigint
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_package_upstreams(uuid, text),
  hagane_set_package_upstream(uuid, uuid, text, text, text, boolean, text, text, boolean, text[], int, int, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_package_upstreams(uuid, text),
  hagane_set_package_upstream(uuid, uuid, text, text, text, boolean, text, text, boolean, text[], int, int, timestamptz) TO hagane_app;
DROP FUNCTION hagane_proxy_pkg_expire(timestamptz);
DROP FUNCTION hagane_proxy_forget_file(uuid, text, text);
DROP FUNCTION hagane_proxy_put_file(uuid, text, text, text, bigint, text, text, text, text, bigint, timestamptz);
DROP FUNCTION hagane_proxy_pkg_file(uuid, text, text, timestamptz);
DROP FUNCTION hagane_proxy_drop_doc(uuid, text);
DROP FUNCTION hagane_proxy_doc_checked(uuid, text, text, timestamptz);
DROP FUNCTION hagane_proxy_put_doc(uuid, text, text, bytea, text, text, text, bigint, timestamptz);
DROP FUNCTION hagane_proxy_doc(uuid, text, text, timestamptz);
DROP FUNCTION hagane_proxy_pkg_check(uuid, text);
DROP FUNCTION hagane_pkg_upstream(text, text, text);
DROP FUNCTION hagane_pkg_is_local(uuid, text, text);
DROP TABLE proxy_pkg_files;
DROP TABLE proxy_pkg_docs;
ALTER TABLE package_upstreams DROP COLUMN blocked;
ALTER TABLE package_upstreams DROP CONSTRAINT package_upstreams_format_check;
ALTER TABLE package_upstreams ADD CONSTRAINT package_upstreams_format_check CHECK (format IN ('oci'));
