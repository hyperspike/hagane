-- Git LFS (docs/design/lfs.md): files kept outside git, in the blob store,
-- by their SHA-256.

-- +goose Up
-- A file, once an enterprise however many repos have it. Only definer
-- functions reach it: access is by link.
CREATE TABLE lfs_objects (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  oid           text NOT NULL CHECK (oid ~ '^[0-9a-f]{64}$'),
  size          bigint NOT NULL CHECK (size >= 0),
  blob_key      text NOT NULL UNIQUE,
  created_at    timestamptz NOT NULL,
  UNIQUE (enterprise_id, oid)
);
ALTER TABLE lfs_objects ENABLE ROW LEVEL SECURITY; -- no policies

-- A repo's right to a file. pull_number: only while that pull request,
-- which brought it from a fork, may be merged; a repo's own link and a
-- pull request's are rows of their own, so neither takes the other away.
CREATE TABLE lfs_links (
  repo_id     uuid NOT NULL REFERENCES repos ON DELETE CASCADE,
  object_id   uuid NOT NULL REFERENCES lfs_objects,
  pull_number bigint,
  -- inherited: it came with a fork or a pull request, and counts towards
  -- the quota of the repo it was uploaded to.
  inherited   boolean NOT NULL DEFAULT false,
  added_by    uuid REFERENCES principals ON DELETE SET NULL,
  created_at  timestamptz NOT NULL,
  UNIQUE NULLS NOT DISTINCT (repo_id, object_id, pull_number),
  CHECK (pull_number IS NULL OR inherited)
);
CREATE INDEX lfs_links_object ON lfs_links (object_id);
CREATE INDEX lfs_links_pull ON lfs_links (repo_id, pull_number) WHERE pull_number IS NOT NULL;
CREATE INDEX lfs_links_added_by ON lfs_links (added_by);
ALTER TABLE lfs_links ENABLE ROW LEVEL SECURITY; -- no policies

CREATE TABLE lfs_locks (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  repo_id    uuid NOT NULL REFERENCES repos ON DELETE CASCADE,
  path       text NOT NULL CHECK (length(path) BETWEEN 1 AND 4096),
  ref        text NOT NULL DEFAULT '' CHECK (length(ref) <= 255),
  owner_id   uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  created_at timestamptz NOT NULL
);
-- By hash: a path may be longer than an index entry.
CREATE UNIQUE INDEX lfs_locks_path ON lfs_locks (repo_id, md5(path));
CREATE INDEX lfs_locks_owner ON lfs_locks (owner_id);
ALTER TABLE lfs_locks ENABLE ROW LEVEL SECURITY;
CREATE POLICY lfs_locks_read ON lfs_locks FOR SELECT TO hagane_app
  USING ('repo.contents.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY lfs_locks_add ON lfs_locks FOR INSERT TO hagane_app
  WITH CHECK (owner_id = hagane_current_principal() AND 'repo.branches.write' = ANY(hagane_request_repo_perms(repo_id)));
-- One's own, or anyone's for a repo's admins.
CREATE POLICY lfs_locks_delete ON lfs_locks FOR DELETE TO hagane_app
  USING ('repo.branches.write' = ANY(hagane_request_repo_perms(repo_id))
    AND (owner_id = hagane_current_principal() OR 'repo.rulesets.write' = ANY(hagane_request_repo_perms(repo_id))));
GRANT SELECT, INSERT, DELETE ON lfs_locks TO hagane_app;

CREATE TRIGGER lfs_objects_gone AFTER DELETE ON lfs_objects
  FOR EACH ROW EXECUTE FUNCTION hagane_artifact_block_gone();
CREATE TRIGGER lfs_links_held BEFORE DELETE ON lfs_links
  FOR EACH ROW EXECUTE FUNCTION hagane_release_held();

-- +goose StatementBegin
-- The last link takes its object. The object's row is locked first: a link
-- being added holds it (its foreign key), so this waits, and then sees it.
CREATE FUNCTION hagane_lfs_unlinked() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM 1 FROM lfs_objects WHERE id = OLD.object_id FOR UPDATE;
  IF FOUND AND NOT EXISTS (SELECT 1 FROM lfs_links WHERE object_id = OLD.object_id) THEN
    DELETE FROM lfs_objects WHERE id = OLD.object_id;
  END IF;
  RETURN NULL;
END $$;

-- A fork has all its source has: whoever forked could read it.
CREATE FUNCTION hagane_lfs_forked() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  INSERT INTO lfs_links (repo_id, object_id, inherited, created_at)
  SELECT NEW.id, l.object_id, true, NEW.created_at
  FROM lfs_links l JOIN repos r ON r.id = l.repo_id
  WHERE l.repo_id = NEW.fork_of AND l.pull_number IS NULL AND r.enterprise_id = NEW.enterprise_id
  ON CONFLICT DO NOTHING;
  RETURN NULL;
END $$;

-- A merged pull request's files are the repo's.
CREATE FUNCTION hagane_lfs_merged() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  INSERT INTO lfs_links (repo_id, object_id, inherited, created_at)
  SELECT l.repo_id, l.object_id, true, NEW.merged_at FROM lfs_links l JOIN issues i ON i.repo_id = l.repo_id AND i.number = l.pull_number
  WHERE i.id = NEW.issue_id
  ON CONFLICT DO NOTHING;
  RETURN NULL;
END $$;

-- Who a git token Hagane signed is for, while their account is there.
CREATE FUNCTION hagane_git_token_principal(pid uuid)
RETURNS TABLE (id uuid, login text, kind text, enterprise_id uuid, on_behalf_of uuid, on_behalf_login text, gitdb_id bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT p.id, p.login, p.kind, p.enterprise_id, p.on_behalf_of, coalesce(h.login, ''), coalesce(p.gitdb_id, 0)
  FROM principals p LEFT JOIN principals h ON h.id = p.on_behalf_of WHERE p.id = pid AND p.deleted_at IS NULL;
END $$;

-- Those of oids the repo has, for whoever reads its code.
CREATE FUNCTION hagane_lfs_find(rid uuid, oids text[]) RETURNS TABLE (oid text, size bigint, blob_key text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT o.oid, o.size, o.blob_key FROM lfs_objects o JOIN repos r ON r.id = rid AND r.enterprise_id = o.enterprise_id
  WHERE o.oid = ANY(oids) AND EXISTS (SELECT 1 FROM lfs_links l WHERE l.repo_id = rid AND l.object_id = o.id)
    AND 'repo.contents.read' = ANY(hagane_request_repo_perms(rid))
$$;

-- The bytes uploaded to the repo, for whoever may upload.
CREATE FUNCTION hagane_lfs_bytes(rid uuid) RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(sum(o.size), 0)::bigint FROM lfs_links l JOIN lfs_objects o ON o.id = l.object_id
  WHERE l.repo_id = rid AND NOT l.inherited AND 'repo.branches.write' = ANY(hagane_request_repo_perms(rid))
$$;

-- Links a file whose bytes are now at key_, and were checked: 'linked',
-- 'had' when the repo already had it, or 'quota'. The blob is garbage
-- unless it became the object's. Not granted: its callers check.
CREATE FUNCTION hagane_lfs_link(rid uuid, oid_ text, size_ bigint, key_ text, quota bigint, by_ uuid, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE eid uuid; o lfs_objects; n int; out_ text;
BEGIN
  SELECT enterprise_id INTO eid FROM repos WHERE id = rid AND deleted_at IS NULL;
  IF eid IS NULL THEN
    RAISE EXCEPTION 'no such repo' USING ERRCODE = 'no_data_found';
  END IF;
  PERFORM pg_advisory_xact_lock(hashtextextended('lfs:' || rid, 0)); -- two uploads can't both take the last of the quota
  LOOP
    SELECT * INTO o FROM lfs_objects x WHERE x.enterprise_id = eid AND x.oid = oid_ FOR KEY SHARE;
    EXIT WHEN FOUND;
    INSERT INTO lfs_objects (enterprise_id, oid, size, blob_key, created_at) VALUES (eid, oid_, size_, key_, now_at)
    ON CONFLICT DO NOTHING;
  END LOOP;
  IF EXISTS (SELECT 1 FROM lfs_links l WHERE l.repo_id = rid AND l.object_id = o.id AND l.pull_number IS NULL) THEN
    out_ := 'had';
  ELSIF quota > 0 AND size_ + (SELECT coalesce(sum(x.size), 0) FROM lfs_links l JOIN lfs_objects x ON x.id = l.object_id
                               WHERE l.repo_id = rid AND NOT l.inherited) > quota THEN
    out_ := 'quota';
    DELETE FROM lfs_objects x WHERE x.id = o.id AND x.blob_key = key_; -- its blob goes with it
    RETURN out_ ;
  ELSE
    INSERT INTO lfs_links (repo_id, object_id, added_by, created_at) VALUES (rid, o.id, by_, now_at);
    out_ := 'linked';
  END IF;
  IF o.blob_key <> key_ THEN
    INSERT INTO blob_garbage (key) VALUES (key_) ON CONFLICT DO NOTHING;
  END IF;
  RETURN out_;
END $$;

CREATE FUNCTION hagane_lfs_add(rid uuid, oid_ text, size_ bigint, key_ text, quota bigint, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT coalesce('repo.branches.write' = ANY(hagane_request_repo_perms(rid)), false)
     OR EXISTS (SELECT 1 FROM repos r WHERE r.id = rid AND r.archived) THEN
    RAISE EXCEPTION 'you may not push to the repo' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN hagane_lfs_link(rid, oid_, size_, key_, quota, hagane_current_principal(), now_at);
END $$;

-- The importer's, for a repo being imported.
CREATE FUNCTION hagane_lfs_import(rid uuid, oid_ text, size_ bigint, key_ text, quota bigint, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  IF NOT EXISTS (SELECT 1 FROM repos r WHERE r.id = rid AND r.importing) THEN
    RAISE EXCEPTION 'the repo isn''t being imported' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN hagane_lfs_link(rid, oid_, size_, key_, quota, NULL, now_at);
END $$;

-- Whether one repo has files another lacks.
CREATE FUNCTION hagane_lfs_lacks(source uuid, target uuid) RETURNS boolean
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN EXISTS (SELECT 1 FROM lfs_links l WHERE l.repo_id = source AND l.pull_number IS NULL
    AND NOT EXISTS (SELECT 1 FROM lfs_links t WHERE t.repo_id = target AND t.object_id = l.object_id AND t.pull_number IS NULL));
END $$;

-- Gives target those of oids that source has: for a pull request (its
-- number in target), or for good (NULL). It returns how many of oids
-- neither has: files never uploaded.
CREATE FUNCTION hagane_lfs_carry(source uuid, target uuid, oids text[], pull bigint, now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO lfs_links (repo_id, object_id, pull_number, inherited, created_at)
  SELECT DISTINCT target, o.id, pull, true, now_at
  FROM lfs_objects o JOIN lfs_links l ON l.object_id = o.id AND l.repo_id = source AND l.pull_number IS NULL
    JOIN repos s ON s.id = source JOIN repos t ON t.id = target AND t.enterprise_id = s.enterprise_id
  WHERE o.enterprise_id = s.enterprise_id AND o.oid = ANY(oids)
    AND NOT EXISTS (SELECT 1 FROM lfs_links x WHERE x.repo_id = target AND x.object_id = o.id AND x.pull_number IS NULL)
  ON CONFLICT DO NOTHING;
  RETURN (SELECT count(*) FROM (SELECT DISTINCT unnest(oids) AS oid) w WHERE NOT EXISTS (
    SELECT 1 FROM lfs_objects o JOIN lfs_links l ON l.object_id = o.id
    WHERE o.oid = w.oid AND l.repo_id IN (source, target)));
END $$;

-- Drops the links of pull requests closed unmerged for 30 days, or never
-- made; but not under a legal hold.
CREATE FUNCTION hagane_lfs_expire(now_at timestamptz, lim int) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int;
BEGIN
  PERFORM hagane_worker_only();
  DELETE FROM lfs_links WHERE ctid = ANY(ARRAY(
    SELECT l.ctid FROM lfs_links l JOIN repos r ON r.id = l.repo_id LEFT JOIN issues i ON i.repo_id = l.repo_id AND i.number = l.pull_number
    WHERE l.pull_number IS NOT NULL AND l.created_at < now_at - interval '30 days'
      AND (i.id IS NULL OR i.kind <> 'pull' OR i.closed_at < now_at - interval '30 days')
      AND NOT hagane_hold_covers(r.enterprise_id, r.org_id, r.id)
    LIMIT lim));
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n;
END $$;
-- +goose StatementEnd
CREATE TRIGGER lfs_links_unlinked AFTER DELETE ON lfs_links FOR EACH ROW EXECUTE FUNCTION hagane_lfs_unlinked();
CREATE TRIGGER repos_lfs_forked AFTER INSERT ON repos FOR EACH ROW WHEN (NEW.fork_of IS NOT NULL) EXECUTE FUNCTION hagane_lfs_forked();
CREATE TRIGGER pulls_lfs_merged AFTER UPDATE OF merged_at ON pulls
  FOR EACH ROW WHEN (NEW.merged_at IS NOT NULL AND OLD.merged_at IS NULL AND NEW.cross_repo) EXECUTE FUNCTION hagane_lfs_merged();
REVOKE ALL ON FUNCTION hagane_lfs_unlinked(), hagane_lfs_forked(), hagane_lfs_merged(), hagane_git_token_principal(uuid),
  hagane_lfs_find(uuid, text[]), hagane_lfs_bytes(uuid), hagane_lfs_link(uuid, text, bigint, text, bigint, uuid, timestamptz),
  hagane_lfs_add(uuid, text, bigint, text, bigint, timestamptz), hagane_lfs_import(uuid, text, bigint, text, bigint, timestamptz),
  hagane_lfs_lacks(uuid, uuid), hagane_lfs_carry(uuid, uuid, text[], bigint, timestamptz), hagane_lfs_expire(timestamptz, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_git_token_principal(uuid), hagane_lfs_find(uuid, text[]), hagane_lfs_bytes(uuid),
  hagane_lfs_add(uuid, text, bigint, text, bigint, timestamptz), hagane_lfs_import(uuid, text, bigint, text, bigint, timestamptz),
  hagane_lfs_lacks(uuid, uuid), hagane_lfs_carry(uuid, uuid, text[], bigint, timestamptz), hagane_lfs_expire(timestamptz, int) TO hagane_app;

-- +goose Down
DROP TRIGGER pulls_lfs_merged ON pulls;
DROP TRIGGER repos_lfs_forked ON repos;
DROP TABLE lfs_locks;
DROP TABLE lfs_links;
DROP TABLE lfs_objects;
DROP FUNCTION hagane_lfs_expire(timestamptz, int);
DROP FUNCTION hagane_lfs_carry(uuid, uuid, text[], bigint, timestamptz);
DROP FUNCTION hagane_lfs_lacks(uuid, uuid);
DROP FUNCTION hagane_lfs_import(uuid, text, bigint, text, bigint, timestamptz);
DROP FUNCTION hagane_lfs_add(uuid, text, bigint, text, bigint, timestamptz);
DROP FUNCTION hagane_lfs_link(uuid, text, bigint, text, bigint, uuid, timestamptz);
DROP FUNCTION hagane_lfs_bytes(uuid);
DROP FUNCTION hagane_lfs_find(uuid, text[]);
DROP FUNCTION hagane_git_token_principal(uuid);
DROP FUNCTION hagane_lfs_merged();
DROP FUNCTION hagane_lfs_forked();
DROP FUNCTION hagane_lfs_unlinked();
