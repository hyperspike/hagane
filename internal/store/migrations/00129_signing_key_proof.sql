-- +goose Up
-- Proof that a signing key is yours. Adding a key, or confirming one added
-- before this, takes a signature by it over a challenge Hagane issued you:
-- so nobody adds a colleague's public key as theirs, which would leave the
-- colleague unable to add it (a fingerprint is one user's per
-- enterprise). Keys added before this are unconfirmed: until their owner
-- signs a challenge, their commits show unconfirmed_key, and pushes that
-- must be signed are refused. A key proven by someone holding it replaces
-- whoever's unconfirmed key had its fingerprint.
CREATE TABLE signing_key_challenges (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  principal_id uuid NOT NULL REFERENCES principals,
  token        text NOT NULL UNIQUE,
  created_at   timestamptz NOT NULL,
  expires_at   timestamptz NOT NULL,
  used_at      timestamptz
);
CREATE INDEX signing_key_challenges_principal ON signing_key_challenges (principal_id, expires_at);

ALTER TABLE signing_key_challenges ENABLE ROW LEVEL SECURITY;
CREATE POLICY signing_key_challenges_own ON signing_key_challenges TO hagane_app
  USING (principal_id = hagane_current_principal())
  WITH CHECK (principal_id = hagane_current_principal()
    AND EXISTS (SELECT 1 FROM principals WHERE id = principal_id AND kind = 'user' AND deleted_at IS NULL));
GRANT SELECT, INSERT, DELETE ON signing_key_challenges TO hagane_app;
GRANT UPDATE (used_at) ON signing_key_challenges TO hagane_app;

-- NULL: added before proof was asked for, and not confirmed since.
ALTER TABLE commit_signing_keys ADD COLUMN confirmed_at timestamptz;
-- Every key added from now on comes with its proof.
DROP POLICY commit_signing_keys_add ON commit_signing_keys;
CREATE POLICY commit_signing_keys_add ON commit_signing_keys FOR INSERT TO hagane_app
  WITH CHECK (principal_id = hagane_current_principal() AND enterprise_id = hagane_current_enterprise()
    AND confirmed_at IS NOT NULL
    AND EXISTS (SELECT 1 FROM principals WHERE id = principal_id AND kind = 'user' AND deleted_at IS NULL));
GRANT UPDATE (confirmed_at) ON commit_signing_keys TO hagane_app;

-- Verification now says whether each key is confirmed (the return type
-- changes, so both go and come back).
DROP FUNCTION hagane_gitdb_commit_keys_for(bigint, text[]);
DROP FUNCTION hagane_commit_keys_for(uuid, text[]);
-- +goose StatementBegin
CREATE FUNCTION hagane_commit_keys_for(repo uuid, ids text[])
RETURNS TABLE (key_id uuid, kind text, public_key text, fingerprint text, login text, emails text[], confirmed boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT k.id, k.kind, k.public_key, k.fingerprint, p.login, hagane_commit_emails(p.id), k.confirmed_at IS NOT NULL
  FROM repos r
  JOIN commit_signing_keys k ON k.enterprise_id = r.enterprise_id AND k.deleted_at IS NULL AND k.key_ids && ids
  JOIN principals p ON p.id = k.principal_id AND p.deleted_at IS NULL
  WHERE r.id = repo
$$;

CREATE FUNCTION hagane_gitdb_commit_keys_for(gitdb_repo bigint, ids text[])
RETURNS TABLE (key_id uuid, kind text, public_key text, fingerprint text, login text, emails text[], confirmed boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT f.* FROM repos r, hagane_commit_keys_for(r.id, ids) f WHERE r.gitdb_id = gitdb_repo
$$;

-- A confirmation changes commits' verification too, so it changes the
-- version their ETags carry.
CREATE OR REPLACE FUNCTION hagane_commit_keys_version(repo uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT count(*)::text || '.' || count(k.deleted_at)::text || '.' || count(k.confirmed_at)::text || '.' ||
    coalesce(extract(epoch FROM max(greatest(k.created_at, coalesce(k.deleted_at, k.created_at),
      coalesce(k.confirmed_at, k.created_at))))::text, '0')
  FROM repos r JOIN commit_signing_keys k ON k.enterprise_id = r.enterprise_id
  WHERE r.id = repo
$$;

-- Removes the unconfirmed key with this fingerprint in the caller's
-- enterprise, whoever's it is, so the caller can add the key they have
-- just proven they hold. Returns its id, or NULL when there was none.
CREATE FUNCTION hagane_release_unconfirmed_commit_key(fp text, at timestamptz) RETURNS uuid
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE commit_signing_keys SET deleted_at = at
  WHERE enterprise_id = hagane_current_enterprise() AND fingerprint = fp AND confirmed_at IS NULL AND deleted_at IS NULL
  RETURNING id
$$;

-- A purged principal's challenges go with it.
CREATE FUNCTION hagane_signing_key_challenges_purge() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM signing_key_challenges WHERE principal_id = NEW.id;
  RETURN NULL;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_commit_keys_for(uuid, text[]), hagane_gitdb_commit_keys_for(bigint, text[]),
  hagane_release_unconfirmed_commit_key(text, timestamptz), hagane_signing_key_challenges_purge() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_commit_keys_for(uuid, text[]), hagane_gitdb_commit_keys_for(bigint, text[]),
  hagane_release_unconfirmed_commit_key(text, timestamptz) TO hagane_app;
CREATE TRIGGER principals_signing_key_challenges_purge AFTER UPDATE OF purged_at ON principals
  FOR EACH ROW WHEN (NEW.purged_at IS NOT NULL AND OLD.purged_at IS NULL) EXECUTE FUNCTION hagane_signing_key_challenges_purge();

-- +goose Down
DROP TRIGGER principals_signing_key_challenges_purge ON principals;
DROP FUNCTION hagane_signing_key_challenges_purge();
DROP FUNCTION hagane_release_unconfirmed_commit_key(text, timestamptz);
DROP FUNCTION hagane_gitdb_commit_keys_for(bigint, text[]);
DROP FUNCTION hagane_commit_keys_for(uuid, text[]);
-- +goose StatementBegin
CREATE FUNCTION hagane_commit_keys_for(repo uuid, ids text[])
RETURNS TABLE (key_id uuid, kind text, public_key text, fingerprint text, login text, emails text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT k.id, k.kind, k.public_key, k.fingerprint, p.login, hagane_commit_emails(p.id)
  FROM repos r
  JOIN commit_signing_keys k ON k.enterprise_id = r.enterprise_id AND k.deleted_at IS NULL AND k.key_ids && ids
  JOIN principals p ON p.id = k.principal_id AND p.deleted_at IS NULL
  WHERE r.id = repo
$$;

CREATE FUNCTION hagane_gitdb_commit_keys_for(gitdb_repo bigint, ids text[])
RETURNS TABLE (key_id uuid, kind text, public_key text, fingerprint text, login text, emails text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT f.* FROM repos r, hagane_commit_keys_for(r.id, ids) f WHERE r.gitdb_id = gitdb_repo
$$;

CREATE OR REPLACE FUNCTION hagane_commit_keys_version(repo uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT count(*)::text || '.' || count(k.deleted_at)::text || '.' ||
    coalesce(extract(epoch FROM max(greatest(k.created_at, coalesce(k.deleted_at, k.created_at))))::text, '0')
  FROM repos r JOIN commit_signing_keys k ON k.enterprise_id = r.enterprise_id
  WHERE r.id = repo
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_commit_keys_for(uuid, text[]), hagane_gitdb_commit_keys_for(bigint, text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_commit_keys_for(uuid, text[]), hagane_gitdb_commit_keys_for(bigint, text[]) TO hagane_app;
REVOKE UPDATE (confirmed_at) ON commit_signing_keys FROM hagane_app;
DROP POLICY commit_signing_keys_add ON commit_signing_keys;
CREATE POLICY commit_signing_keys_add ON commit_signing_keys FOR INSERT TO hagane_app
  WITH CHECK (principal_id = hagane_current_principal() AND enterprise_id = hagane_current_enterprise()
    AND EXISTS (SELECT 1 FROM principals WHERE id = principal_id AND kind = 'user' AND deleted_at IS NULL));
ALTER TABLE commit_signing_keys DROP COLUMN confirmed_at;
DROP TABLE signing_key_challenges;
