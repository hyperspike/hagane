-- Maven on the packages' core (docs/design/packages.md §4). Maven and
-- Gradle deploy a version one file at a time, and the POM, which names the
-- repo and makes the version, comes after the jar. So a file whose build's
-- POM isn't here yet waits in pkg_pending, its uploader's, until the POM
-- joins it to the version; one nobody joins goes after an hour. And a
-- SNAPSHOT's old builds are pruned as new ones come: the only files the
-- core lets go without repo.packages.delete, and only a Maven SNAPSHOT's.

-- +goose Up
CREATE TABLE pkg_pending (
  org_id       uuid NOT NULL REFERENCES orgs ON DELETE CASCADE,
  format       text NOT NULL,
  name         text COLLATE "C" NOT NULL,
  version      text COLLATE "C" NOT NULL,
  filename     text COLLATE "C" NOT NULL CHECK (length(filename) BETWEEN 1 AND 255 AND filename !~ '[/\\\s]'),
  blob_key     text NOT NULL UNIQUE,
  size         bigint NOT NULL CHECK (size >= 0),
  sha1         text NOT NULL CHECK (sha1 ~ '^[0-9a-f]{40}$'),
  md5          text NOT NULL CHECK (md5 ~ '^[0-9a-f]{32}$'),
  sha256       text NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
  sha512       text NOT NULL CHECK (sha512 ~ '^[0-9a-f]{128}$'),
  content_type text NOT NULL,
  uploaded_by  uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  created_at   timestamptz NOT NULL,
  PRIMARY KEY (org_id, format, name, version, filename)
);
CREATE INDEX pkg_pending_uploaded_by ON pkg_pending (uploaded_by);
CREATE INDEX pkg_pending_created_at ON pkg_pending (created_at);
ALTER TABLE pkg_pending ENABLE ROW LEVEL SECURITY; -- no policies

-- +goose StatementBegin
-- Keeps a file that waits for its build's POM. rid is the repo it will be
-- the package's, when that's known (the package's, or the job's): the
-- caller must be able to publish there. Otherwise the caller must be of the
-- org, and the POM decides. refused: 'member'; 'file', a file of the name
-- is the package's, or was; 'taken', another's file of the name waits;
-- 'cap', the caller's waiting files would pass cap_ bytes. Files that have
-- waited an hour go, anyone's.
CREATE FUNCTION hagane_pkg_pend(oid uuid, rid uuid, fmt text, name_ text, version_ text, filename_ text, key_ text, size_ bigint,
  sha1_ text, md5_ text, sha256_ text, sha512_ text, type_ text, cap_ bigint, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); was pkg_pending;
BEGIN
  IF me IS NULL THEN
    RAISE EXCEPTION 'sign in to deploy' USING ERRCODE = 'insufficient_privilege';
  END IF;
  WITH gone AS (DELETE FROM pkg_pending p WHERE p.created_at < now_at - interval '1 hour' RETURNING p.blob_key)
  INSERT INTO blob_garbage (key) SELECT blob_key FROM gone ON CONFLICT DO NOTHING;
  IF rid IS NOT NULL THEN
    PERFORM hagane_package_writes(rid);
    IF NOT EXISTS (SELECT 1 FROM repos r WHERE r.id = rid AND r.org_id = oid) THEN
      RAISE EXCEPTION 'the repository isn''t the organization''s' USING ERRCODE = 'insufficient_privilege';
    END IF;
  ELSIF NOT EXISTS (SELECT 1 FROM org_members m JOIN principals p ON m.principal_id IN (p.id, p.on_behalf_of)
                    WHERE p.id = me AND m.org_id = oid) THEN
    RETURN 'member';
  END IF;
  PERFORM pg_advisory_xact_lock(hashtextextended('pkg_pending:' || me, 0));
  IF EXISTS (SELECT 1 FROM pkg_packages p JOIN pkg_files f ON f.package_id = p.id
             WHERE p.org_id = oid AND p.format = fmt AND p.name = name_ AND f.filename = filename_)
     OR EXISTS (SELECT 1 FROM pkg_retired x WHERE x.org_id = oid AND x.format = fmt AND x.name = name_ AND x.version = version_
                AND x.filename = filename_) THEN
    RETURN 'file';
  END IF;
  SELECT * INTO was FROM pkg_pending p WHERE p.org_id = oid AND p.format = fmt AND p.name = name_ AND p.version = version_
    AND p.filename = filename_ FOR UPDATE;
  IF was.blob_key IS NOT NULL AND was.uploaded_by <> me THEN
    RETURN 'taken';
  END IF;
  IF (SELECT coalesce(sum(p.size), 0) FROM pkg_pending p WHERE p.uploaded_by = me AND p.blob_key IS DISTINCT FROM was.blob_key) + size_ > cap_ THEN
    RETURN 'cap';
  END IF;
  IF was.blob_key IS NOT NULL THEN
    -- Not published yet, so the uploader may send it again.
    INSERT INTO blob_garbage (key) VALUES (was.blob_key) ON CONFLICT DO NOTHING;
    DELETE FROM pkg_pending p WHERE p.blob_key = was.blob_key;
  END IF;
  INSERT INTO pkg_pending (org_id, format, name, version, filename, blob_key, size, sha1, md5, sha256, sha512, content_type, uploaded_by, created_at)
  VALUES (oid, fmt, name_, version_, filename_, key_, size_, sha1_, md5_, sha256_, sha512_, type_, me, now_at);
  RETURN '';
END $$;

-- The caller's files that wait for a version's POM.
CREATE FUNCTION hagane_pkg_pending(oid uuid, fmt text, name_ text, version_ text)
RETURNS TABLE (filename text, blob_key text, size bigint, sha1 text, md5 text, sha256 text, sha512 text, content_type text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.filename, p.blob_key, p.size, p.sha1, p.md5, p.sha256, p.sha512, p.content_type FROM pkg_pending p
  WHERE p.org_id = oid AND p.format = fmt AND p.name = name_ AND p.version = version_ AND p.uploaded_by = hagane_current_principal()
  ORDER BY p.filename
$$;

-- Forgets the caller's waiting files that a publish has made the
-- version's: their bytes are its now.
CREATE FUNCTION hagane_pkg_unpend(oid uuid, fmt text, name_ text, version_ text, filenames text[]) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  DELETE FROM pkg_pending p WHERE p.org_id = oid AND p.format = fmt AND p.name = name_ AND p.version = version_
    AND p.filename = ANY(filenames) AND p.uploaded_by = hagane_current_principal()
    AND EXISTS (SELECT 1 FROM pkg_packages k JOIN pkg_files f ON f.package_id = k.id
                WHERE k.org_id = oid AND k.format = fmt AND k.name = name_ AND f.filename = p.filename AND f.blob_key = p.blob_key)
$$;

-- Deletes a Maven SNAPSHOT's old builds' files, for whoever may publish
-- to it: a SNAPSHOT is the one version whose files are replaced, by newer
-- builds. They're retired, as any deleted file is. Under a legal hold,
-- nothing goes. Gives how many went.
CREATE FUNCTION hagane_pkg_prune(pid uuid, version_ text, filenames text[], now_at timestamptz) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE rid uuid := hagane_pkg_writes(pid); p pkg_packages; n bigint;
BEGIN
  SELECT * INTO p FROM pkg_packages x WHERE x.id = pid;
  IF p.format <> 'maven' OR version_ NOT LIKE '%-SNAPSHOT' THEN
    RAISE EXCEPTION 'only a Maven SNAPSHOT''s builds are pruned' USING ERRCODE = 'insufficient_privilege';
  END IF;
  IF EXISTS (SELECT 1 FROM repos r WHERE r.id = rid AND hagane_hold_covers(r.enterprise_id, r.org_id, r.id)) THEN
    RETURN 0;
  END IF;
  INSERT INTO pkg_retired (org_id, format, name, version, filename, deleted_at)
  SELECT p.org_id, p.format, p.name, version_, f.filename, now_at FROM pkg_files f JOIN pkg_versions v ON v.id = f.version_id
  WHERE v.package_id = pid AND v.version = version_ AND f.filename = ANY(filenames)
  ON CONFLICT DO NOTHING;
  DELETE FROM pkg_files f USING pkg_versions v WHERE v.id = f.version_id AND v.package_id = pid AND v.version = version_ AND f.filename = ANY(filenames);
  GET DIAGNOSTICS n = ROW_COUNT;
  IF n > 0 THEN
    UPDATE pkg_packages x SET updated_at = now_at WHERE x.id = pid;
  END IF;
  RETURN n;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_pkg_pend(uuid, uuid, text, text, text, text, text, bigint, text, text, text, text, text, bigint, timestamptz),
  hagane_pkg_pending(uuid, text, text, text), hagane_pkg_unpend(uuid, text, text, text, text[]),
  hagane_pkg_prune(uuid, text, text[], timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_pkg_pend(uuid, uuid, text, text, text, text, text, bigint, text, text, text, text, text, bigint, timestamptz),
  hagane_pkg_pending(uuid, text, text, text), hagane_pkg_unpend(uuid, text, text, text, text[]),
  hagane_pkg_prune(uuid, text, text[], timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_pkg_prune(uuid, text, text[], timestamptz);
DROP FUNCTION hagane_pkg_unpend(uuid, text, text, text, text[]);
DROP FUNCTION hagane_pkg_pending(uuid, text, text, text);
DROP FUNCTION hagane_pkg_pend(uuid, uuid, text, text, text, text, text, bigint, text, text, text, text, text, bigint, timestamptz);
INSERT INTO blob_garbage (key) SELECT blob_key FROM pkg_pending ON CONFLICT DO NOTHING;
DROP TABLE pkg_pending;
