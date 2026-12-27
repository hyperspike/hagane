-- Package registries' shared core (docs/design/packages.md §1): npm's now,
-- PyPI's and Maven's later. Each package belongs to a repo, whose
-- permissions, visibility and quota are its; it's named once per org per
-- format. The files are the blob store's. The tables have no policies: the
-- functions below are the only way in, and check the request's permissions
-- on the package's repo once a call.

-- +goose Up
CREATE TABLE pkg_packages (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id     uuid NOT NULL REFERENCES orgs ON DELETE CASCADE, -- its repo's, kept here for the name
  repo_id    uuid NOT NULL REFERENCES repos ON DELETE CASCADE,
  format     text NOT NULL CHECK (format IN ('npm', 'pypi', 'maven')),
  -- The format's canonical name within the org: npm's without its scope,
  -- PyPI's normalized, Maven's groupId:artifactId.
  name       text COLLATE "C" NOT NULL CHECK (name <> '' AND length(name) <= 300 AND name !~ '[/\s]'),
  linked_by  uuid REFERENCES principals ON DELETE SET NULL,
  linked_at  timestamptz NOT NULL,
  created_at timestamptz NOT NULL,
  updated_at timestamptz NOT NULL, -- its last change, which npm's _rev is made from
  UNIQUE (org_id, format, name)
);
CREATE INDEX pkg_packages_repo ON pkg_packages (repo_id);
CREATE INDEX pkg_packages_linked_by ON pkg_packages (linked_by);

CREATE TABLE pkg_versions (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  package_id    uuid NOT NULL REFERENCES pkg_packages ON DELETE CASCADE,
  version       text COLLATE "C" NOT NULL CHECK (length(version) BETWEEN 1 AND 128 AND version !~ '[/\s]'),
  metadata      jsonb NOT NULL DEFAULT '{}', -- the format's own document of the version, less what Hagane computes
  released_at   timestamptz,                 -- NULL: staged, an agent's, until a person releases it
  staged_tags   text[] NOT NULL DEFAULT '{}', -- the tags a staged version asked for
  deprecated    text,                         -- npm's deprecation, PyPI's yank ('' without a reason); NULL for none
  -- Who published it, as the server knows it; a run may be gone before its
  -- package, so what it was is kept.
  published_by  uuid REFERENCES principals ON DELETE SET NULL,
  on_behalf_of  uuid REFERENCES principals ON DELETE SET NULL,
  credential_id uuid,
  task_id       bigint REFERENCES job_tasks ON DELETE SET NULL,
  run_number    bigint,
  workflow      text NOT NULL DEFAULT '',
  commit_sha    text NOT NULL DEFAULT '',
  created_at    timestamptz NOT NULL,
  UNIQUE (package_id, version)
);
CREATE INDEX pkg_versions_published_by ON pkg_versions (published_by);
CREATE INDEX pkg_versions_on_behalf_of ON pkg_versions (on_behalf_of) WHERE on_behalf_of IS NOT NULL;
CREATE INDEX pkg_versions_task ON pkg_versions (task_id) WHERE task_id IS NOT NULL;

-- A version's files. Every digest any format's clients check, computed by
-- Hagane as it took the bytes. A name is the package's once: each format
-- puts the version in it.
CREATE TABLE pkg_files (
  version_id   uuid NOT NULL REFERENCES pkg_versions ON DELETE CASCADE,
  package_id   uuid NOT NULL REFERENCES pkg_packages ON DELETE CASCADE,
  filename     text COLLATE "C" NOT NULL CHECK (length(filename) BETWEEN 1 AND 255 AND filename !~ '[/\\\s]'),
  blob_key     text NOT NULL UNIQUE,
  size         bigint NOT NULL CHECK (size >= 0),
  sha1         text NOT NULL CHECK (sha1 ~ '^[0-9a-f]{40}$'),
  md5          text NOT NULL CHECK (md5 ~ '^[0-9a-f]{32}$'),
  sha256       text NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
  sha512       text NOT NULL CHECK (sha512 ~ '^[0-9a-f]{128}$'),
  content_type text NOT NULL DEFAULT 'application/octet-stream',
  created_at   timestamptz NOT NULL,
  PRIMARY KEY (version_id, filename),
  UNIQUE (package_id, filename)
);

-- npm's dist-tags: the core's tags.
CREATE TABLE pkg_tags (
  package_id uuid NOT NULL REFERENCES pkg_packages ON DELETE CASCADE,
  tag        text COLLATE "C" NOT NULL CHECK (tag ~ '^[A-Za-z][A-Za-z0-9._-]{0,127}$'),
  version_id uuid NOT NULL REFERENCES pkg_versions ON DELETE CASCADE,
  moved_by   uuid REFERENCES principals ON DELETE SET NULL,
  moved_at   timestamptz NOT NULL,
  PRIMARY KEY (package_id, tag)
);
CREATE INDEX pkg_tags_version ON pkg_tags (version_id);
CREATE INDEX pkg_tags_moved_by ON pkg_tags (moved_by);

-- Versions ('' filename) and files that were deleted, which can't be
-- published again: a cache or a lockfile never meets two files of one
-- name. No key to the package, so its own deletion keeps them.
CREATE TABLE pkg_retired (
  org_id     uuid NOT NULL REFERENCES orgs ON DELETE CASCADE,
  format     text NOT NULL,
  name       text COLLATE "C" NOT NULL,
  version    text COLLATE "C" NOT NULL,
  filename   text COLLATE "C" NOT NULL,
  deleted_at timestamptz NOT NULL,
  PRIMARY KEY (org_id, format, name, version, filename)
);

ALTER TABLE pkg_packages ENABLE ROW LEVEL SECURITY; -- no policies
ALTER TABLE pkg_versions ENABLE ROW LEVEL SECURITY;
ALTER TABLE pkg_files ENABLE ROW LEVEL SECURITY;
ALTER TABLE pkg_tags ENABLE ROW LEVEL SECURITY;
ALTER TABLE pkg_retired ENABLE ROW LEVEL SECURITY;

-- A legal hold on the repo keeps its packages.
CREATE TRIGGER pkg_packages_held BEFORE DELETE ON pkg_packages FOR EACH ROW EXECUTE FUNCTION hagane_release_held();

-- +goose StatementBegin
CREATE FUNCTION hagane_pkg_held() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF EXISTS (SELECT 1 FROM pkg_packages p JOIN repos r ON r.id = p.repo_id
             WHERE p.id = OLD.package_id AND hagane_hold_covers(r.enterprise_id, r.org_id, r.id)) THEN
    RAISE EXCEPTION 'a legal hold covers the repository' USING ERRCODE = 'HGHLD';
  END IF;
  RETURN OLD;
END $$;

-- A deleted file's bytes go when the backup window has passed.
CREATE FUNCTION hagane_pkg_file_gone() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  INSERT INTO blob_garbage (key) VALUES (OLD.blob_key) ON CONFLICT DO NOTHING;
  RETURN OLD;
END $$;

-- A repo that moves to another org takes its packages; a name the other
-- org has already refuses the move.
CREATE FUNCTION hagane_pkg_repo_moved() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF EXISTS (SELECT 1 FROM pkg_packages p JOIN pkg_packages o ON o.org_id = NEW.org_id AND o.format = p.format AND o.name = p.name
             WHERE p.repo_id = NEW.id) THEN
    RAISE EXCEPTION 'the other organization has a package of the same name as one of the repository''s' USING ERRCODE = 'unique_violation';
  END IF;
  UPDATE pkg_packages p SET org_id = NEW.org_id WHERE p.repo_id = NEW.id;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER pkg_versions_held BEFORE DELETE ON pkg_versions FOR EACH ROW EXECUTE FUNCTION hagane_pkg_held();
CREATE TRIGGER pkg_files_held BEFORE DELETE ON pkg_files FOR EACH ROW EXECUTE FUNCTION hagane_pkg_held();
CREATE TRIGGER pkg_files_gone AFTER DELETE ON pkg_files FOR EACH ROW EXECUTE FUNCTION hagane_pkg_file_gone();
CREATE TRIGGER repos_pkg_moved AFTER UPDATE OF org_id ON repos FOR EACH ROW WHEN (OLD.org_id IS DISTINCT FROM NEW.org_id)
  EXECUTE FUNCTION hagane_pkg_repo_moved();

-- +goose StatementBegin
-- One quota for a repo's packages, images and the rest (packages.md §1).
CREATE OR REPLACE FUNCTION hagane_package_bytes(rid uuid) RETURNS bigint
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_package_writes(rid);
  RETURN (SELECT coalesce(sum(b.size), 0)::bigint FROM package_blobs b WHERE b.repo_id = rid AND b.freed_at IS NULL)
    + (SELECT coalesce(sum(m.size), 0)::bigint FROM packages p JOIN package_manifests m ON m.package_id = p.id WHERE p.repo_id = rid)
    + (SELECT coalesce(sum(f.size), 0)::bigint FROM pkg_packages p JOIN pkg_files f ON f.package_id = p.id WHERE p.repo_id = rid);
END $$;

CREATE OR REPLACE FUNCTION hagane_package_settings(rid uuid) RETURNS TABLE (immutable_tags text[], used bigint, retention jsonb, org_retention jsonb)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT s.immutable_tags FROM package_settings s WHERE s.repo_id = rid), '{}'),
    (SELECT coalesce(sum(b.size), 0)::bigint FROM package_blobs b WHERE b.repo_id = rid AND b.freed_at IS NULL)
    + (SELECT coalesce(sum(m.size), 0)::bigint FROM packages p JOIN package_manifests m ON m.package_id = p.id WHERE p.repo_id = rid)
    + (SELECT coalesce(sum(f.size), 0)::bigint FROM pkg_packages p JOIN pkg_files f ON f.package_id = p.id WHERE p.repo_id = rid),
    (SELECT s.retention FROM package_settings s WHERE s.repo_id = rid),
    (SELECT o.retention FROM repos r JOIN org_package_settings o ON o.org_id = r.org_id WHERE r.id = rid)
  WHERE hagane_package_reads(rid)
$$;

-- Whether the caller is an agent where a person must approve: an agent's
-- run always (it acts as the Actions bot, and can't wait), an agent itself
-- unless approvable (through the API, which has a person approve it).
CREATE FUNCTION hagane_pkg_agent(approvable boolean) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT hagane_package_agent_run() OR NOT approvable AND EXISTS (
    SELECT 1 FROM principals p WHERE p.id = hagane_current_principal() AND p.kind = 'agent')
$$;

-- The repo of the job whose token the caller is; NULL for any other.
CREATE FUNCTION hagane_pkg_job_repo() RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT t.repo_id FROM credentials c JOIN job_tasks t ON t.id = c.task_id WHERE c.id = hagane_current_credential()
$$;

-- A package by its org and name, for whoever may know of its repo: the
-- caller then learns what they may do there (hagane_authorize_repo).
CREATE FUNCTION hagane_pkg_locate(oid uuid, fmt text, name_ text)
RETURNS TABLE (id uuid, repo_id uuid, updated_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.id, p.repo_id, p.updated_at FROM pkg_packages p
  WHERE p.org_id = oid AND p.format = fmt AND p.name = name_
    AND hagane_request_repo_perms(p.repo_id) && ARRAY['repo.packages.read', 'repo.metadata.read']
$$;

-- The package linked to the repo, for whoever may read it; NULL for none.
CREATE FUNCTION hagane_pkg_id(rid uuid, fmt text, name_ text) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.id FROM pkg_packages p JOIN repos r ON r.id = p.repo_id
  WHERE p.repo_id = rid AND p.org_id = r.org_id AND p.format = fmt AND p.name = name_ AND hagane_package_reads(rid)
$$;

-- The repo of a package the caller may read; NULL for none.
CREATE FUNCTION hagane_pkg_readable(pid uuid) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.repo_id FROM pkg_packages p WHERE p.id = pid AND hagane_package_reads(p.repo_id)
$$;

-- Publishes a version with its files, in the repo, which is the package's
-- or, for a new package, becomes it. fresh: the version must be new (npm);
-- otherwise the files join it (PyPI, Maven). An agent's is staged, and its
-- tags kept for its release. refused: 'linked', the org's package of the
-- name is another repo's; 'exists', the version is there; 'retired', it or
-- a file was deleted; 'file', a file of the name is there; 'quota';
-- 'agent', an agent adding files to a released version.
CREATE FUNCTION hagane_pkg_publish(rid uuid, fmt text, name_ text, version_ text, metadata_ jsonb, fresh boolean, tags_ text[],
  filenames text[], keys text[], sizes bigint[], sha1s text[], md5s text[], sha256s text[], sha512s text[], types text[],
  quota bigint, now_at timestamptz)
RETURNS TABLE (refused text, package_id uuid, version_id uuid, staged boolean, linked boolean, tags text[], previous text[])
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE oid uuid; pid uuid; vid uuid; me uuid := hagane_current_principal(); cred uuid := hagane_current_credential(); t text; was text;
BEGIN
  refused := ''; staged := hagane_pkg_agent(false); linked := false; tags := '{}'; previous := '{}';
  PERFORM hagane_package_writes(rid);
  -- The quota is the images' too: the same lock.
  PERFORM pg_advisory_xact_lock(hashtextextended('packages:' || rid, 0));
  SELECT r.org_id INTO oid FROM repos r WHERE r.id = rid;
  INSERT INTO pkg_packages AS p (org_id, repo_id, format, name, linked_by, linked_at, created_at, updated_at)
  VALUES (oid, rid, fmt, name_, me, now_at, now_at, now_at) ON CONFLICT (org_id, format, name) DO NOTHING
  RETURNING p.id INTO pid;
  linked := pid IS NOT NULL;
  IF pid IS NULL THEN
    SELECT p.id INTO pid FROM pkg_packages p WHERE p.org_id = oid AND p.format = fmt AND p.name = name_ AND p.repo_id = rid FOR NO KEY UPDATE;
    IF pid IS NULL THEN
      refused := 'linked';
      RETURN NEXT;
      RETURN;
    END IF;
  END IF;
  package_id := pid;
  IF EXISTS (SELECT 1 FROM pkg_retired x WHERE x.org_id = oid AND x.format = fmt AND x.name = name_ AND x.version = version_
             AND (x.filename = '' AND fresh OR x.filename = ANY(filenames))) THEN
    refused := 'retired';
  ELSIF fresh AND EXISTS (SELECT 1 FROM pkg_versions v WHERE v.package_id = pid AND v.version = version_) THEN
    refused := 'exists';
  ELSIF staged AND EXISTS (SELECT 1 FROM pkg_versions v WHERE v.package_id = pid AND v.version = version_ AND v.released_at IS NOT NULL) THEN
    refused := 'agent'; -- adding files to a released version is releasing them
  ELSIF EXISTS (SELECT 1 FROM pkg_files f WHERE f.package_id = pid AND f.filename = ANY(filenames))
     OR cardinality(filenames) <> (SELECT count(DISTINCT x) FROM unnest(filenames) x) THEN
    refused := 'file';
  ELSIF hagane_package_bytes(rid) + (SELECT coalesce(sum(s), 0) FROM unnest(sizes) s) > quota THEN
    refused := 'quota';
  END IF;
  IF refused <> '' THEN
    RETURN NEXT;
    RETURN;
  END IF;
  INSERT INTO pkg_versions AS v (package_id, version, metadata, released_at, staged_tags, published_by, on_behalf_of, credential_id,
    task_id, run_number, workflow, commit_sha, created_at)
  SELECT pid, version_, metadata_, CASE WHEN staged THEN NULL ELSE now_at END, CASE WHEN staged THEN tags_ ELSE '{}' END,
    me, (SELECT p.on_behalf_of FROM principals p WHERE p.id = me), cred, k.id, w.number, coalesce(w.workflow, ''), coalesce(w.sha, ''), now_at
  FROM (SELECT 1) one LEFT JOIN credentials c ON c.id = cred LEFT JOIN job_tasks k ON k.id = c.task_id
    LEFT JOIN workflow_jobs j ON j.id = k.job_id LEFT JOIN workflow_runs w ON w.id = j.run_id
  ON CONFLICT (package_id, version) DO NOTHING
  RETURNING v.id INTO vid;
  IF vid IS NULL THEN
    SELECT v.id INTO vid FROM pkg_versions v WHERE v.package_id = pid AND v.version = version_;
  END IF;
  version_id := vid;
  INSERT INTO pkg_files (version_id, package_id, filename, blob_key, size, sha1, md5, sha256, sha512, content_type, created_at)
  SELECT vid, pid, f.filename, f.key, f.size, f.sha1, f.md5, f.sha256, f.sha512, f.type, now_at
  FROM unnest(filenames, keys, sizes, sha1s, md5s, sha256s, sha512s, types) AS f(filename, key, size, sha1, md5, sha256, sha512, type);
  -- A staged version, or one an agent added files to, moves no tag.
  IF NOT staged AND EXISTS (SELECT 1 FROM pkg_versions v WHERE v.id = vid AND v.released_at IS NOT NULL) THEN
    FOREACH t IN ARRAY tags_ LOOP
      was := hagane_pkg_move_tag(pid, t, vid, now_at);
      IF was IS DISTINCT FROM version_ THEN
        tags := tags || t;
        previous := previous || coalesce(was, '');
      END IF;
    END LOOP;
  END IF;
  UPDATE pkg_packages p SET updated_at = now_at WHERE p.id = pid;
  RETURN NEXT;
END $$;

-- Points a tag at a version, and gives the version it named before (NULL
-- for none). For the functions here, which have checked that it may.
CREATE FUNCTION hagane_pkg_move_tag(pid uuid, tag_ text, vid uuid, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE was text;
BEGIN
  SELECT v.version INTO was FROM pkg_tags t JOIN pkg_versions v ON v.id = t.version_id WHERE t.package_id = pid AND t.tag = tag_;
  INSERT INTO pkg_tags AS t (package_id, tag, version_id, moved_by, moved_at) VALUES (pid, tag_, vid, hagane_current_principal(), now_at)
  ON CONFLICT (package_id, tag) DO UPDATE SET version_id = excluded.version_id, moved_by = excluded.moved_by, moved_at = excluded.moved_at
  WHERE t.version_id <> excluded.version_id;
  RETURN was;
END $$;

-- The package's repo, once the caller may write to it.
CREATE FUNCTION hagane_pkg_writes(pid uuid) RETURNS uuid
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE rid uuid;
BEGIN
  SELECT p.repo_id INTO rid FROM pkg_packages p WHERE p.id = pid;
  IF rid IS NULL THEN
    RAISE EXCEPTION 'you may not change the package' USING ERRCODE = 'insufficient_privilege';
  END IF;
  PERFORM hagane_package_writes(rid);
  RETURN rid;
END $$;

-- Points a tag at a released version. approvable: through the API, where
-- a person approves what an agent asks. refused: 'missing', no such
-- released version; 'agent', the tag isn't one an agent may set.
CREATE FUNCTION hagane_pkg_tag(pid uuid, tag_ text, version_ text, approvable boolean, now_at timestamptz)
RETURNS TABLE (refused text, tagged boolean, previous text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE rid uuid := hagane_pkg_writes(pid); vid uuid; was text;
BEGIN
  refused := ''; tagged := false; previous := '';
  PERFORM pg_advisory_xact_lock(hashtextextended('packages:' || rid, 0));
  SELECT v.id INTO vid FROM pkg_versions v WHERE v.package_id = pid AND v.version = version_ AND v.released_at IS NOT NULL;
  IF vid IS NULL THEN
    refused := 'missing';
  ELSIF tag_ NOT LIKE 'agent-%' AND hagane_pkg_agent(approvable) THEN
    refused := 'agent';
  ELSE
    was := hagane_pkg_move_tag(pid, tag_, vid, now_at);
    tagged := was IS DISTINCT FROM version_;
    previous := coalesce(was, '');
    IF tagged THEN
      UPDATE pkg_packages p SET updated_at = now_at WHERE p.id = pid;
    END IF;
  END IF;
  RETURN NEXT;
END $$;

-- Deletes a tag, and gives the version it named; '' when there's none.
CREATE FUNCTION hagane_pkg_untag(pid uuid, tag_ text, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE rid uuid; was text;
BEGIN
  SELECT p.repo_id INTO rid FROM pkg_packages p WHERE p.id = pid;
  PERFORM hagane_package_deletes(rid);
  DELETE FROM pkg_tags t USING pkg_versions v WHERE v.id = t.version_id AND t.package_id = pid AND t.tag = tag_ RETURNING v.version INTO was;
  IF was IS NOT NULL THEN
    UPDATE pkg_packages p SET updated_at = now_at WHERE p.id = pid;
  END IF;
  RETURN coalesce(was, '');
END $$;

-- Sets a version's deprecation, or with NULL clears it. present: there's
-- such a version; changed: it wasn't so already.
CREATE FUNCTION hagane_pkg_deprecate(pid uuid, version_ text, message text, now_at timestamptz)
RETURNS TABLE (present boolean, changed boolean)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int;
BEGIN
  PERFORM hagane_pkg_writes(pid);
  present := EXISTS (SELECT 1 FROM pkg_versions v WHERE v.package_id = pid AND v.version = version_);
  UPDATE pkg_versions v SET deprecated = message WHERE v.package_id = pid AND v.version = version_ AND v.deprecated IS DISTINCT FROM message;
  GET DIAGNOSTICS n = ROW_COUNT;
  changed := n > 0;
  IF changed THEN
    UPDATE pkg_packages p SET updated_at = now_at WHERE p.id = pid;
  END IF;
  RETURN NEXT;
END $$;

-- Releases a staged version, and points tags_ at it, or with NULL the tags
-- it asked for. refused: 'missing'; 'released', it was already; 'agent',
-- an agent's run, which no person approves.
CREATE FUNCTION hagane_pkg_release(pid uuid, version_ text, tags_ text[], now_at timestamptz)
RETURNS TABLE (refused text, tags text[], previous text[])
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE rid uuid := hagane_pkg_writes(pid); v pkg_versions; t text; was text;
BEGIN
  refused := ''; tags := '{}'; previous := '{}';
  PERFORM pg_advisory_xact_lock(hashtextextended('packages:' || rid, 0));
  SELECT * INTO v FROM pkg_versions x WHERE x.package_id = pid AND x.version = version_ FOR UPDATE;
  IF v.id IS NULL THEN
    refused := 'missing';
  ELSIF v.released_at IS NOT NULL THEN
    refused := 'released';
  ELSIF hagane_pkg_agent(true) THEN
    refused := 'agent';
  END IF;
  IF refused <> '' THEN
    RETURN NEXT;
    RETURN;
  END IF;
  UPDATE pkg_versions x SET released_at = now_at, staged_tags = '{}' WHERE x.id = v.id;
  FOREACH t IN ARRAY coalesce(tags_, v.staged_tags) LOOP
    was := hagane_pkg_move_tag(pid, t, v.id, now_at);
    IF was IS DISTINCT FROM version_ THEN
      tags := tags || t;
      previous := previous || coalesce(was, '');
    END IF;
  END LOOP;
  UPDATE pkg_packages p SET updated_at = now_at WHERE p.id = pid;
  RETURN NEXT;
END $$;

-- Deletes a version, or with '' the whole package, with its files and
-- tags; what's deleted can't be published again. refused: 'missing'.
CREATE FUNCTION hagane_pkg_delete(pid uuid, version_ text, now_at timestamptz)
RETURNS TABLE (refused text, versions text[], tags text[], files bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE p pkg_packages;
BEGIN
  refused := ''; versions := '{}'; tags := '{}'; files := 0;
  SELECT * INTO p FROM pkg_packages x WHERE x.id = pid;
  PERFORM hagane_package_deletes(p.repo_id);
  PERFORM pg_advisory_xact_lock(hashtextextended('packages:' || p.repo_id, 0));
  versions := ARRAY(SELECT v.version FROM pkg_versions v WHERE v.package_id = pid AND (version_ = '' OR v.version = version_) ORDER BY v.created_at);
  IF cardinality(versions) = 0 AND version_ <> '' THEN
    refused := 'missing';
    RETURN NEXT;
    RETURN;
  END IF;
  INSERT INTO pkg_retired (org_id, format, name, version, filename, deleted_at)
  SELECT p.org_id, p.format, p.name, v.version, '', now_at FROM pkg_versions v WHERE v.package_id = pid AND v.version = ANY(versions)
  UNION ALL
  SELECT p.org_id, p.format, p.name, v.version, f.filename, now_at FROM pkg_versions v JOIN pkg_files f ON f.version_id = v.id
  WHERE v.package_id = pid AND v.version = ANY(versions)
  ON CONFLICT DO NOTHING;
  tags := ARRAY(SELECT t.tag FROM pkg_tags t JOIN pkg_versions v ON v.id = t.version_id WHERE t.package_id = pid AND v.version = ANY(versions) ORDER BY 1);
  files := (SELECT count(*) FROM pkg_files f JOIN pkg_versions v ON v.id = f.version_id WHERE v.package_id = pid AND v.version = ANY(versions));
  DELETE FROM pkg_versions v WHERE v.package_id = pid AND v.version = ANY(versions);
  IF NOT EXISTS (SELECT 1 FROM pkg_versions v WHERE v.package_id = pid) THEN
    DELETE FROM pkg_packages x WHERE x.id = pid;
  ELSE
    UPDATE pkg_packages x SET updated_at = now_at WHERE x.id = pid;
  END IF;
  RETURN NEXT;
END $$;

-- A package's versions, the newest first, with their files and tags; with
-- version_, that one. Staged ones only with staged.
CREATE FUNCTION hagane_pkg_versions(pid uuid, version_ text, staged boolean, lim int, off int)
RETURNS TABLE (id uuid, version text, metadata jsonb, released_at timestamptz, staged_tags text[], deprecated text, tags text[], files jsonb,
  published_by uuid, on_behalf_of uuid, run_number bigint, workflow text, commit_sha text, created_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT v.id, v.version, v.metadata, v.released_at, v.staged_tags, v.deprecated,
    ARRAY(SELECT t.tag FROM pkg_tags t WHERE t.version_id = v.id ORDER BY t.tag),
    (SELECT coalesce(jsonb_agg(jsonb_build_object('filename', f.filename, 'size', f.size, 'sha1', f.sha1, 'md5', f.md5, 'sha256', f.sha256,
       'sha512', f.sha512, 'content_type', f.content_type, 'created_at', f.created_at) ORDER BY f.filename), '[]') FROM pkg_files f WHERE f.version_id = v.id),
    v.published_by, v.on_behalf_of, v.run_number, v.workflow, v.commit_sha, v.created_at
  FROM pkg_versions v
  WHERE v.package_id = pid AND hagane_pkg_readable(pid) IS NOT NULL AND (version_ = '' OR v.version = version_)
    AND (staged OR v.released_at IS NOT NULL)
  ORDER BY v.created_at DESC, v.version DESC LIMIT lim OFFSET off
$$;

CREATE FUNCTION hagane_pkg_tags(pid uuid)
RETURNS TABLE (tag text, version text, moved_by uuid, moved_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT t.tag, v.version, t.moved_by, t.moved_at FROM pkg_tags t JOIN pkg_versions v ON v.id = t.version_id
  WHERE t.package_id = pid AND hagane_pkg_readable(pid) IS NOT NULL ORDER BY t.tag
$$;

-- A file, for whoever may read the package: a staged version's too, so an
-- agent's CI can install what it published.
CREATE FUNCTION hagane_pkg_file(pid uuid, filename_ text)
RETURNS TABLE (version text, blob_key text, size bigint, sha1 text, sha256 text, sha512 text, content_type text, released boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT v.version, f.blob_key, f.size, f.sha1, f.sha256, f.sha512, f.content_type, v.released_at IS NOT NULL
  FROM pkg_files f JOIN pkg_versions v ON v.id = f.version_id
  WHERE f.package_id = pid AND f.filename = filename_ AND hagane_pkg_readable(pid) IS NOT NULL
$$;

-- The packages of a format the caller may read, of one repo or of an
-- org's, whose name has q: the last changed first. latest is the latest
-- tag's version, or the newest released.
CREATE FUNCTION hagane_pkg_list(oid uuid, rid uuid, fmt text, q text, lim int, off int)
RETURNS TABLE (id uuid, repo_id uuid, owner text, repo text, name text, latest text, description text, version_count bigint, updated_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH mine AS MATERIALIZED (
    SELECT r.id, o.login, r.name FROM repos r JOIN orgs o ON o.id = r.org_id
    WHERE (r.id = rid OR rid IS NULL AND r.org_id = oid) AND EXISTS (SELECT 1 FROM pkg_packages p WHERE p.repo_id = r.id AND p.format = fmt)
      AND hagane_package_reads(r.id))
  SELECT p.id, mine.id, mine.login, mine.name, p.name, coalesce(l.version, ''), coalesce(l.metadata->>'description', ''),
    (SELECT count(*) FROM pkg_versions v WHERE v.package_id = p.id AND v.released_at IS NOT NULL), p.updated_at
  FROM mine JOIN pkg_packages p ON p.repo_id = mine.id AND p.format = fmt
  LEFT JOIN LATERAL (
    SELECT v.version, v.metadata FROM pkg_versions v LEFT JOIN pkg_tags t ON t.version_id = v.id AND t.tag = 'latest'
    WHERE v.package_id = p.id AND v.released_at IS NOT NULL ORDER BY t.tag IS NULL, v.created_at DESC LIMIT 1) l ON true
  WHERE q = '' OR strpos(p.name, lower(q)) > 0
  ORDER BY p.updated_at DESC, p.name LIMIT lim OFFSET off
$$;

-- Moves a package's link to another repo of its org, for the org's owners.
-- Gives the repo it was linked to; NULL when there's no such package or
-- repo.
CREATE FUNCTION hagane_pkg_move(oid uuid, fmt text, name_ text, rid uuid, now_at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE was uuid;
BEGIN
  IF NOT coalesce('org.packages.write' = ANY(hagane_request_org_perms(oid)), false) THEN
    RAISE EXCEPTION 'you may not move the organization''s packages' USING ERRCODE = 'insufficient_privilege';
  END IF;
  IF NOT EXISTS (SELECT 1 FROM repos r WHERE r.id = rid AND r.org_id = oid AND r.deleted_at IS NULL) THEN
    RETURN NULL;
  END IF;
  SELECT p.repo_id INTO was FROM pkg_packages p WHERE p.org_id = oid AND p.format = fmt AND p.name = name_ FOR UPDATE;
  UPDATE pkg_packages p SET repo_id = rid, linked_by = hagane_current_principal(), linked_at = now_at, updated_at = now_at
  WHERE p.org_id = oid AND p.format = fmt AND p.name = name_;
  RETURN was;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_pkg_held(), hagane_pkg_file_gone(), hagane_pkg_repo_moved(), hagane_pkg_agent(boolean), hagane_pkg_job_repo(),
  hagane_pkg_locate(uuid, text, text), hagane_pkg_id(uuid, text, text), hagane_pkg_readable(uuid),
  hagane_pkg_publish(uuid, text, text, text, jsonb, boolean, text[], text[], text[], bigint[], text[], text[], text[], text[], text[], bigint, timestamptz),
  hagane_pkg_move_tag(uuid, text, uuid, timestamptz), hagane_pkg_writes(uuid), hagane_pkg_tag(uuid, text, text, boolean, timestamptz),
  hagane_pkg_untag(uuid, text, timestamptz), hagane_pkg_deprecate(uuid, text, text, timestamptz), hagane_pkg_release(uuid, text, text[], timestamptz),
  hagane_pkg_delete(uuid, text, timestamptz), hagane_pkg_versions(uuid, text, boolean, int, int), hagane_pkg_tags(uuid),
  hagane_pkg_file(uuid, text), hagane_pkg_list(uuid, uuid, text, text, int, int), hagane_pkg_move(uuid, text, text, uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_pkg_job_repo(), hagane_pkg_locate(uuid, text, text), hagane_pkg_id(uuid, text, text),
  hagane_pkg_publish(uuid, text, text, text, jsonb, boolean, text[], text[], text[], bigint[], text[], text[], text[], text[], text[], bigint, timestamptz),
  hagane_pkg_tag(uuid, text, text, boolean, timestamptz), hagane_pkg_untag(uuid, text, timestamptz), hagane_pkg_deprecate(uuid, text, text, timestamptz),
  hagane_pkg_release(uuid, text, text[], timestamptz), hagane_pkg_delete(uuid, text, timestamptz), hagane_pkg_versions(uuid, text, boolean, int, int),
  hagane_pkg_tags(uuid), hagane_pkg_file(uuid, text), hagane_pkg_list(uuid, uuid, text, text, int, int),
  hagane_pkg_move(uuid, text, text, uuid, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_pkg_move(uuid, text, text, uuid, timestamptz);
DROP FUNCTION hagane_pkg_list(uuid, uuid, text, text, int, int);
DROP FUNCTION hagane_pkg_file(uuid, text);
DROP FUNCTION hagane_pkg_tags(uuid);
DROP FUNCTION hagane_pkg_versions(uuid, text, boolean, int, int);
DROP FUNCTION hagane_pkg_delete(uuid, text, timestamptz);
DROP FUNCTION hagane_pkg_release(uuid, text, text[], timestamptz);
DROP FUNCTION hagane_pkg_deprecate(uuid, text, text, timestamptz);
DROP FUNCTION hagane_pkg_untag(uuid, text, timestamptz);
DROP FUNCTION hagane_pkg_tag(uuid, text, text, boolean, timestamptz);
DROP FUNCTION hagane_pkg_writes(uuid);
DROP FUNCTION hagane_pkg_publish(uuid, text, text, text, jsonb, boolean, text[], text[], text[], bigint[], text[], text[], text[], text[], text[], bigint, timestamptz);
DROP FUNCTION hagane_pkg_move_tag(uuid, text, uuid, timestamptz);
DROP FUNCTION hagane_pkg_readable(uuid);
DROP FUNCTION hagane_pkg_id(uuid, text, text);
DROP FUNCTION hagane_pkg_locate(uuid, text, text);
DROP FUNCTION hagane_pkg_job_repo();
DROP FUNCTION hagane_pkg_agent(boolean);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_package_bytes(rid uuid) RETURNS bigint
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_package_writes(rid);
  RETURN (SELECT coalesce(sum(b.size), 0)::bigint FROM package_blobs b WHERE b.repo_id = rid AND b.freed_at IS NULL)
    + (SELECT coalesce(sum(m.size), 0)::bigint FROM packages p JOIN package_manifests m ON m.package_id = p.id WHERE p.repo_id = rid);
END $$;

CREATE OR REPLACE FUNCTION hagane_package_settings(rid uuid) RETURNS TABLE (immutable_tags text[], used bigint, retention jsonb, org_retention jsonb)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT s.immutable_tags FROM package_settings s WHERE s.repo_id = rid), '{}'),
    (SELECT coalesce(sum(b.size), 0)::bigint FROM package_blobs b WHERE b.repo_id = rid AND b.freed_at IS NULL)
    + (SELECT coalesce(sum(m.size), 0)::bigint FROM packages p JOIN package_manifests m ON m.package_id = p.id WHERE p.repo_id = rid),
    (SELECT s.retention FROM package_settings s WHERE s.repo_id = rid),
    (SELECT o.retention FROM repos r JOIN org_package_settings o ON o.org_id = r.org_id WHERE r.id = rid)
  WHERE hagane_package_reads(rid)
$$;
-- +goose StatementEnd
DROP TRIGGER repos_pkg_moved ON repos;
DROP TABLE pkg_retired;
DROP TABLE pkg_tags;
DROP TABLE pkg_files;
DROP TABLE pkg_versions;
DROP TABLE pkg_packages;
DROP FUNCTION hagane_pkg_repo_moved();
DROP FUNCTION hagane_pkg_file_gone();
DROP FUNCTION hagane_pkg_held();
