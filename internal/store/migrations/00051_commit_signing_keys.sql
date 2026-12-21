-- +goose Up
-- Users' commit signing keys (S3, signed commits): SSH keys (git's
-- gpg.format=ssh) and OpenPGP keys. A commit verifies when its signature
-- checks out with a key of the repo's enterprise whose owner has the
-- committer's email (from SCIM). Removing a key leaves a tombstone and
-- stops it verifying anything. A fingerprint is one user's in an
-- enterprise, so nobody claims another's key.
CREATE TABLE commit_signing_keys (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  principal_id  uuid NOT NULL REFERENCES principals,
  kind          text NOT NULL CHECK (kind IN ('ssh', 'gpg')),
  title         text NOT NULL DEFAULT '' CHECK (length(title) <= 255),
  public_key    text NOT NULL CHECK (length(public_key) <= 65536),
  fingerprint   text NOT NULL,
  key_ids       text[] NOT NULL,
  emails        text[] NOT NULL DEFAULT '{}',
  created_at    timestamptz NOT NULL,
  deleted_at    timestamptz
);
CREATE UNIQUE INDEX commit_signing_keys_fingerprint ON commit_signing_keys (enterprise_id, fingerprint) WHERE deleted_at IS NULL;
CREATE INDEX commit_signing_keys_principal ON commit_signing_keys (principal_id) WHERE deleted_at IS NULL;
CREATE INDEX commit_signing_keys_key_ids ON commit_signing_keys USING gin (key_ids) WHERE deleted_at IS NULL;

-- Each user sees and manages their own; verification looks keys up
-- through hagane_commit_keys_for, which sees every user's.
ALTER TABLE commit_signing_keys ENABLE ROW LEVEL SECURITY;
CREATE POLICY commit_signing_keys_own ON commit_signing_keys FOR SELECT TO hagane_app
  USING (principal_id = hagane_current_principal());
CREATE POLICY commit_signing_keys_add ON commit_signing_keys FOR INSERT TO hagane_app
  WITH CHECK (principal_id = hagane_current_principal() AND enterprise_id = hagane_current_enterprise()
    AND EXISTS (SELECT 1 FROM principals WHERE id = principal_id AND kind = 'user' AND deleted_at IS NULL));
CREATE POLICY commit_signing_keys_remove ON commit_signing_keys FOR UPDATE TO hagane_app
  USING (principal_id = hagane_current_principal() AND deleted_at IS NULL)
  WITH CHECK (principal_id = hagane_current_principal());
GRANT SELECT, INSERT ON commit_signing_keys TO hagane_app;
GRANT UPDATE (deleted_at) ON commit_signing_keys TO hagane_app;

-- The live keys of a repo's enterprise that a signature may name (a key
-- id or SSH fingerprint), each with its owner's login and SCIM emails, for
-- verifying a commit in that repo. Anyone who can read the commit may
-- learn who signed it, not the emails: the caller compares them.
-- +goose StatementBegin
CREATE FUNCTION hagane_commit_keys_for(repo uuid, ids text[])
RETURNS TABLE (key_id uuid, kind text, public_key text, fingerprint text, login text, emails text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT k.id, k.kind, k.public_key, k.fingerprint, p.login,
    coalesce((SELECT array_agg(lower(e->>'value')) FROM scim_users s, jsonb_array_elements(s.emails) e
              WHERE s.principal_id = p.id AND e->>'value' IS NOT NULL), '{}')
  FROM repos r
  JOIN commit_signing_keys k ON k.enterprise_id = r.enterprise_id AND k.deleted_at IS NULL AND k.key_ids && ids
  JOIN principals p ON p.id = k.principal_id AND p.deleted_at IS NULL
  WHERE r.id = repo
$$;

-- The same by gitdb's repo id, for the policy hook.
CREATE FUNCTION hagane_gitdb_commit_keys_for(gitdb_repo bigint, ids text[])
RETURNS TABLE (key_id uuid, kind text, public_key text, fingerprint text, login text, emails text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT f.* FROM repos r, hagane_commit_keys_for(r.id, ids) f WHERE r.gitdb_id = gitdb_repo
$$;

-- A version of the repo's enterprise's keys, which changes whenever one
-- is added or removed (rows only grow: a removal leaves a tombstone): commit reads put it in their ETags, since a
-- commit's verification changes with it.
CREATE FUNCTION hagane_commit_keys_version(repo uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT count(*)::text || '.' || count(k.deleted_at)::text || '.' ||
    coalesce(extract(epoch FROM max(greatest(k.created_at, coalesce(k.deleted_at, k.created_at))))::text, '0')
  FROM repos r JOIN commit_signing_keys k ON k.enterprise_id = r.enterprise_id
  WHERE r.id = repo
$$;

-- A purged principal's keys go with it (its row stays as a tombstone, so
-- no cascade fires).
CREATE FUNCTION hagane_commit_keys_purge() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM commit_signing_keys WHERE principal_id = NEW.id;
  RETURN NULL;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_commit_keys_version(uuid), hagane_commit_keys_for(uuid, text[]), hagane_gitdb_commit_keys_for(bigint, text[]),
  hagane_commit_keys_purge() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_commit_keys_version(uuid), hagane_commit_keys_for(uuid, text[]), hagane_gitdb_commit_keys_for(bigint, text[]) TO hagane_app;
CREATE TRIGGER principals_commit_signing_keys_purge AFTER UPDATE OF purged_at ON principals
  FOR EACH ROW WHEN (NEW.purged_at IS NOT NULL AND OLD.purged_at IS NULL) EXECUTE FUNCTION hagane_commit_keys_purge();

-- +goose Down
DROP TRIGGER principals_commit_signing_keys_purge ON principals;
DROP FUNCTION hagane_commit_keys_purge();
DROP FUNCTION hagane_gitdb_commit_keys_for(bigint, text[]);
DROP FUNCTION hagane_commit_keys_version(uuid);
DROP FUNCTION hagane_commit_keys_for(uuid, text[]);
DROP TABLE commit_signing_keys;
