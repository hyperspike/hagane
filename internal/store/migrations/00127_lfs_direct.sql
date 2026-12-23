-- Git LFS transfers straight to and from S3 (docs/design/lfs.md §3): an
-- upload the client was given a signed URL for, until it says it's done.

-- +goose Up
-- The row outlives its upload, finished or not, until long after the URL
-- has: whatever is at blob_key then, and is no file's, is garbage. So a URL
-- used late, or twice, leaves nothing behind.
CREATE TABLE lfs_uploads (
  id            uuid PRIMARY KEY,
  repo_id       uuid NOT NULL REFERENCES repos ON DELETE CASCADE,
  -- Whose it is, checked again when it's finished: a principal, with the
  -- API token or the SSH key they used, or a deploy key alone.
  principal_id  uuid REFERENCES principals ON DELETE CASCADE,
  credential_id uuid REFERENCES credentials ON DELETE CASCADE,
  ssh_key       bigint NOT NULL DEFAULT 0, -- gitdb's id
  secret_hash   bytea NOT NULL,
  oid           text NOT NULL CHECK (oid ~ '^[0-9a-f]{64}$'),
  size          bigint NOT NULL CHECK (size > 0),
  blob_key      text NOT NULL UNIQUE,
  expires_at    timestamptz NOT NULL,
  result        text CHECK (result IN ('linked', 'had', 'quota')), -- once it's finished
  CHECK (principal_id IS NOT NULL OR ssh_key <> 0)
);
CREATE INDEX lfs_uploads_repo ON lfs_uploads (repo_id, oid);
CREATE INDEX lfs_uploads_expires ON lfs_uploads (expires_at);
CREATE INDEX lfs_uploads_principal ON lfs_uploads (principal_id);
CREATE INDEX lfs_uploads_credential ON lfs_uploads (credential_id);
ALTER TABLE lfs_uploads ENABLE ROW LEVEL SECURITY; -- no policies: only definers reach it

-- +goose StatementBegin
CREATE FUNCTION hagane_lfs_upload_gone() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM lfs_objects o WHERE o.blob_key = OLD.blob_key) THEN
    INSERT INTO blob_garbage (key) VALUES (OLD.blob_key) ON CONFLICT DO NOTHING;
  END IF;
  RETURN NULL;
END $$;

-- What a batch of uploads counts besides the repo's files: the bytes of
-- uploads under way of files not in oids, each file once, and which of oids
-- have many under way already. It has the repo's uploads to itself until
-- the transaction ends, so two batches can't both take the last of a quota.
CREATE FUNCTION hagane_lfs_pending(rid uuid, oids text[], many int, now_at timestamptz) RETURNS TABLE (bytes bigint, crowded text[])
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT coalesce('repo.branches.write' = ANY(hagane_lfs_perms(rid)), false) THEN
    RAISE EXCEPTION 'you may not push to the repo' USING ERRCODE = 'insufficient_privilege';
  END IF;
  PERFORM pg_advisory_xact_lock(hashtextextended('lfs:' || rid, 0)); -- hagane_lfs_link's
  RETURN QUERY SELECT
    (SELECT coalesce(sum(x.size), 0)::bigint FROM (SELECT u.oid, max(u.size) AS size FROM lfs_uploads u
       WHERE u.repo_id = rid AND u.result IS NULL AND u.expires_at > now_at AND u.oid <> ALL(oids) GROUP BY u.oid) x),
    ARRAY(SELECT u.oid FROM lfs_uploads u WHERE u.repo_id = rid AND u.oid = ANY(oids) AND u.expires_at > now_at
       GROUP BY u.oid HAVING count(*) >= many);
END $$;

-- Starts uploads, which share a secret.
CREATE FUNCTION hagane_lfs_start(rid uuid, cred uuid, key_id bigint, secret bytea, ids uuid[], oids text[], sizes bigint[], keys text[], expires timestamptz)
RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT coalesce('repo.branches.write' = ANY(hagane_lfs_perms(rid)), false)
     OR EXISTS (SELECT 1 FROM repos r WHERE r.id = rid AND r.archived) THEN
    RAISE EXCEPTION 'you may not push to the repo' USING ERRCODE = 'insufficient_privilege';
  END IF;
  INSERT INTO lfs_uploads (id, repo_id, principal_id, credential_id, ssh_key, secret_hash, oid, size, blob_key, expires_at)
  SELECT x.id, rid, hagane_current_principal(), cred, key_id, secret, x.oid, x.size, x.key, expires
  FROM unnest(ids, oids, sizes, keys) x(id, oid, size, key);
END $$;

-- The upload a secret is for, before anyone is known to ask.
CREATE FUNCTION hagane_lfs_upload(uid uuid, secret bytea, now_at timestamptz)
RETURNS TABLE (repo_id uuid, repo_gitdb bigint, principal_id uuid, credential_id uuid, ssh_key bigint, oid text, size bigint, blob_key text, result text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT u.repo_id, coalesce(r.gitdb_id, 0), u.principal_id, u.credential_id, u.ssh_key, u.oid, u.size, u.blob_key, coalesce(u.result, '')
  FROM lfs_uploads u JOIN repos r ON r.id = u.repo_id AND r.deleted_at IS NULL
  WHERE u.id = uid AND u.secret_hash = secret AND u.expires_at > now_at;
END $$;

-- Finishes an upload whose bytes are in the store: what hagane_lfs_add
-- says, and first is whether this call did it. Its blob is linked at most
-- once: afterwards it may have been collected.
CREATE FUNCTION hagane_lfs_finish(uid uuid, quota bigint, now_at timestamptz) RETURNS TABLE (result text, first boolean)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE u lfs_uploads; res text;
BEGIN
  SELECT * INTO u FROM lfs_uploads x WHERE x.id = uid AND x.expires_at > now_at FOR UPDATE;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  IF u.principal_id IS DISTINCT FROM hagane_current_principal() THEN
    RAISE EXCEPTION 'not your upload' USING ERRCODE = 'insufficient_privilege';
  END IF;
  IF u.result IS NOT NULL THEN
    RETURN QUERY SELECT u.result, false;
    RETURN;
  END IF;
  res := hagane_lfs_add(u.repo_id, u.oid, u.size, u.blob_key, quota, now_at);
  UPDATE lfs_uploads x SET result = res WHERE x.id = uid;
  RETURN QUERY SELECT res, true;
END $$;

-- Forgets uploads past their time.
CREATE FUNCTION hagane_lfs_forget_uploads(now_at timestamptz, lim int) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int;
BEGIN
  PERFORM hagane_worker_only();
  DELETE FROM lfs_uploads WHERE id IN (SELECT u.id FROM lfs_uploads u WHERE u.expires_at <= now_at ORDER BY u.expires_at LIMIT lim FOR UPDATE SKIP LOCKED);
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n;
END $$;
-- +goose StatementEnd
CREATE TRIGGER lfs_uploads_gone AFTER DELETE ON lfs_uploads FOR EACH ROW EXECUTE FUNCTION hagane_lfs_upload_gone();
REVOKE ALL ON FUNCTION hagane_lfs_upload_gone(), hagane_lfs_pending(uuid, text[], int, timestamptz),
  hagane_lfs_start(uuid, uuid, bigint, bytea, uuid[], text[], bigint[], text[], timestamptz), hagane_lfs_upload(uuid, bytea, timestamptz),
  hagane_lfs_finish(uuid, bigint, timestamptz), hagane_lfs_forget_uploads(timestamptz, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_lfs_pending(uuid, text[], int, timestamptz),
  hagane_lfs_start(uuid, uuid, bigint, bytea, uuid[], text[], bigint[], text[], timestamptz), hagane_lfs_upload(uuid, bytea, timestamptz),
  hagane_lfs_finish(uuid, bigint, timestamptz), hagane_lfs_forget_uploads(timestamptz, int) TO hagane_app;

-- +goose Down
DROP TABLE lfs_uploads;
DROP FUNCTION hagane_lfs_forget_uploads(timestamptz, int);
DROP FUNCTION hagane_lfs_finish(uuid, bigint, timestamptz);
DROP FUNCTION hagane_lfs_upload(uuid, bytea, timestamptz);
DROP FUNCTION hagane_lfs_start(uuid, uuid, bigint, bytea, uuid[], text[], bigint[], text[], timestamptz);
DROP FUNCTION hagane_lfs_pending(uuid, text[], int, timestamptz);
DROP FUNCTION hagane_lfs_upload_gone();
