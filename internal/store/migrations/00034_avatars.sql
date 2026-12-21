-- +goose Up
-- Avatars: a user's, bot's or agent's, or an org's picture, uploaded and
-- re-encoded by the server as a 256x256 PNG (internal/avatar). Served from
-- Hagane itself; a principal's only to its enterprise, as getUser is.
CREATE TABLE avatars (
  principal_id  uuid UNIQUE REFERENCES principals ON DELETE CASCADE,
  org_id        uuid UNIQUE REFERENCES orgs ON DELETE CASCADE,
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  hash          text NOT NULL CHECK (hash ~ '^[0-9a-f]{64}$'),
  image         bytea NOT NULL CHECK (octet_length(image) BETWEEN 1 AND 524288),
  updated_at    timestamptz NOT NULL DEFAULT now(),
  CHECK (num_nonnulls(principal_id, org_id) = 1)
);

ALTER TABLE avatars ENABLE ROW LEVEL SECURITY;
-- Seen with the principal or org: principals only in the caller's
-- enterprise (their RLS), orgs by anyone; neither once deleted.
CREATE POLICY avatars_visible ON avatars FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM principals p WHERE p.id = principal_id AND p.deleted_at IS NULL)
    OR EXISTS (SELECT 1 FROM orgs o WHERE o.id = org_id AND o.deleted_at IS NULL));
-- Set by the principal itself, or by those with org.profile.write on the
-- org (the server checks the credential too).
CREATE POLICY avatars_insert ON avatars FOR INSERT TO hagane_app
  WITH CHECK (enterprise_id = hagane_current_enterprise() AND (principal_id = hagane_current_principal()
    OR 'org.profile.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), org_id))));
CREATE POLICY avatars_update ON avatars FOR UPDATE TO hagane_app
  USING (enterprise_id = hagane_current_enterprise() AND (principal_id = hagane_current_principal()
    OR 'org.profile.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), org_id))))
  WITH CHECK (enterprise_id = hagane_current_enterprise() AND (principal_id = hagane_current_principal()
    OR 'org.profile.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), org_id))));
CREATE POLICY avatars_delete ON avatars FOR DELETE TO hagane_app
  USING (enterprise_id = hagane_current_enterprise() AND (principal_id = hagane_current_principal()
    OR 'org.profile.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), org_id))));
GRANT SELECT, INSERT, UPDATE, DELETE ON avatars TO hagane_app;

-- Purging a principal or org (00024) keeps a tombstone row, so the cascade
-- doesn't fire: erase the picture when it is purged.
-- +goose StatementBegin
CREATE FUNCTION hagane_avatar_purge() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM avatars WHERE principal_id = NEW.id OR org_id = NEW.id;
  RETURN NULL;
END;
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_avatar_purge() FROM PUBLIC;
CREATE TRIGGER principals_avatar_purge AFTER UPDATE OF purged_at ON principals
  FOR EACH ROW WHEN (NEW.purged_at IS NOT NULL AND OLD.purged_at IS NULL) EXECUTE FUNCTION hagane_avatar_purge();
CREATE TRIGGER orgs_avatar_purge AFTER UPDATE OF purged_at ON orgs
  FOR EACH ROW WHEN (NEW.purged_at IS NOT NULL AND OLD.purged_at IS NULL) EXECUTE FUNCTION hagane_avatar_purge();

-- +goose Down
DROP TRIGGER orgs_avatar_purge ON orgs;
DROP TRIGGER principals_avatar_purge ON principals;
DROP FUNCTION hagane_avatar_purge();
DROP TABLE avatars;
