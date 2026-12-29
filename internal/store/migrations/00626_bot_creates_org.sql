-- +goose Up
-- An enterprise's own bot holding enterprise.orgs.create (in practice
-- forge-operator's, an enterprise owner: hagane operator-token) may create
-- orgs, and becomes their owner, as a user does. An org's own bots still
-- may not: they belong to one org. A bot owning an org is no new state:
-- an owner may already make a bot one (setOrgMember).
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_create_org(eid uuid, login_ text, name_ text, now_at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); oid uuid := gen_random_uuid(); owner_role uuid;
BEGIN
  IF me IS NULL OR NOT 'enterprise.orgs.create' = ANY(hagane_principal_enterprise_perms(me, eid))
     OR NOT EXISTS (SELECT 1 FROM principals WHERE id = me AND enterprise_id = eid AND deleted_at IS NULL
       AND (kind = 'user' OR (kind = 'bot' AND org_id IS NULL))) THEN
    RAISE EXCEPTION 'only an enterprise''s users and own bots with enterprise.orgs.create create its orgs' USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT id INTO STRICT owner_role FROM roles WHERE enterprise_id IS NULL AND level = 'org' AND name = 'owner';
  INSERT INTO orgs (id, enterprise_id, login, name, gitdb_org, created_at) VALUES (oid, eid, login_, name_, lower(login_), now_at);
  INSERT INTO org_members (org_id, principal_id, role_id) VALUES (oid, me, owner_role);
  RETURN oid;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_create_org(eid uuid, login_ text, name_ text, now_at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); oid uuid := gen_random_uuid(); owner_role uuid;
BEGIN
  IF me IS NULL OR NOT 'enterprise.orgs.create' = ANY(hagane_principal_enterprise_perms(me, eid))
     OR NOT EXISTS (SELECT 1 FROM principals WHERE id = me AND enterprise_id = eid AND kind = 'user' AND deleted_at IS NULL) THEN
    RAISE EXCEPTION 'only an enterprise''s users with enterprise.orgs.create create its orgs' USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT id INTO STRICT owner_role FROM roles WHERE enterprise_id IS NULL AND level = 'org' AND name = 'owner';
  INSERT INTO orgs (id, enterprise_id, login, name, gitdb_org, created_at) VALUES (oid, eid, login_, name_, lower(login_), now_at);
  INSERT INTO org_members (org_id, principal_id, role_id) VALUES (oid, me, owner_role);
  RETURN oid;
END $$;
-- +goose StatementEnd
