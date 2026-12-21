-- +goose Up
-- An org's display name (updateOrganization), by whoever holds
-- org.profile.write: hagane_app can't write orgs, so a function does it,
-- and checks the permission again. Also reserves the web app's
-- /organizations and the enterprise pages to come (/enterprises).
-- +goose StatementBegin
CREATE FUNCTION hagane_update_org_name(oid uuid, name_ text) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); was text;
BEGIN
  IF me IS NULL OR NOT 'org.profile.write' = ANY(hagane_principal_org_perms(me, oid)) THEN
    RAISE EXCEPTION 'only org.profile.write renames an org' USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT name INTO was FROM orgs WHERE id = oid AND deleted_at IS NULL FOR UPDATE;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such org' USING ERRCODE = 'no_data_found';
  END IF;
  UPDATE orgs SET name = name_ WHERE id = oid;
  RETURN was;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_update_org_name(uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_update_org_name(uuid, text) TO hagane_app;
INSERT INTO namespaces (name, kind, owner_id)
SELECT n, 'reserved', '00000000-0000-0000-0000-000000000000'
FROM unnest(ARRAY['organizations', 'enterprises']) AS n
ON CONFLICT (name) DO NOTHING;

-- +goose Down
DELETE FROM namespaces WHERE kind = 'reserved' AND name IN ('organizations', 'enterprises');
DROP FUNCTION hagane_update_org_name(uuid, text);
