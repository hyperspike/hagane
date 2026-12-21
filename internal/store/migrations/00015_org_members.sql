-- +goose Up
-- Org membership and repo collaborators through the API. Until now
-- org_members and repo_grants were written only by the migrator (the
-- fixture); the server may now write them, under RLS:
--
--   - org_members: with org.members.write in the org, for a user or bot of
--     the org's enterprise, and only a role the writer could hold
--     themselves (hagane_org_role_grantable). The org always keeps an owner
--     (hagane_org_members_owner). Removing a member goes through
--     hagane_remove_org_member, which also takes their teams and repo
--     grants in the org away.
--   - repo_grants: with repo.collaborators.write on the repo, for a
--     principal of the repo's enterprise, and only a role whose
--     permissions the writer holds on the repo. A grant still counts only
--     while its principal is a member of the repo's org.
--
-- org_members' and repo_grants' existing triggers (00004) tell gitdb.

-- Whether p may give role rl in org oid: an org role of the org's
-- enterprise or a built-in one other than viewer (which everyone holds),
-- whose permissions p holds there, and whose carried repo role (owner's
-- admin on every repo) p's own org role carries at least as much of.
CREATE FUNCTION hagane_org_role_grantable(p uuid, oid uuid, rl uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH o AS (SELECT id, enterprise_id FROM orgs WHERE id = oid),
  r AS (
    SELECT roles.* FROM roles, o WHERE roles.id = rl AND roles.level = 'org'
      AND (roles.enterprise_id IS NULL OR roles.enterprise_id = o.enterprise_id)
      AND NOT (roles.enterprise_id IS NULL AND roles.name = 'viewer')
  ),
  -- The repo permissions p's own org roles carry on every repo.
  carried AS (
    SELECT coalesce(array_agg(DISTINCT rp.permission), '{}') AS perms
    FROM org_members om JOIN roles x ON x.id = om.role_id
    JOIN role_permissions rp ON rp.role_id = x.repo_role_id
    WHERE om.org_id = oid AND om.principal_id = (
      SELECT CASE WHEN kind = 'agent' THEN on_behalf_of ELSE id END FROM principals WHERE id = p)
  )
  SELECT EXISTS (
    SELECT 1 FROM r
    WHERE hagane_role_perms(ARRAY[r.id]) <@ hagane_principal_org_perms(p, oid)
      AND (r.repo_role_id IS NULL OR hagane_role_perms(ARRAY[r.repo_role_id]) <@ (SELECT perms FROM carried)))
$$;

-- Whether the request may give role rl on repo rid: a repo role of the
-- repo's enterprise or a built-in one, whose permissions it holds there.
CREATE FUNCTION hagane_repo_role_grantable(rid uuid, rl uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (
    SELECT 1 FROM roles r JOIN repos rp ON rp.id = rid
    WHERE r.id = rl AND r.level = 'repo' AND (r.enterprise_id IS NULL OR r.enterprise_id = rp.enterprise_id)
      AND hagane_role_perms(ARRAY[r.id]) <@ hagane_request_repo_perms(rid))
$$;

-- Whether p is a member of org oid: its own, or through a live team.
CREATE FUNCTION hagane_is_org_member(p uuid, oid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM org_members WHERE org_id = oid AND principal_id = p)
      OR EXISTS (SELECT 1 FROM team_membership WHERE org_id = oid AND principal_id = p)
$$;

-- An org always keeps a live owner (the built-in role) when the app
-- changes its members. The migrator, SCIM and the fixture aren't checked.
-- +goose StatementBegin
CREATE FUNCTION hagane_org_members_owner() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  owner uuid := (SELECT id FROM roles WHERE enterprise_id IS NULL AND level = 'org' AND name = 'owner');
BEGIN
  IF hagane_current_principal() IS NULL OR OLD.role_id <> owner
     OR (TG_OP = 'UPDATE' AND NEW.role_id = owner) THEN
    RETURN CASE TG_OP WHEN 'DELETE' THEN OLD ELSE NEW END;
  END IF;
  -- One change to an org's owners at a time, so two demotions can't both
  -- see the other's owner.
  PERFORM pg_advisory_xact_lock(hashtextextended('hagane_org_owners:' || OLD.org_id::text, 0));
  IF NOT EXISTS (SELECT 1 FROM org_members om JOIN principals p ON p.id = om.principal_id AND p.deleted_at IS NULL
                 WHERE om.org_id = OLD.org_id AND om.role_id = owner AND om.principal_id <> OLD.principal_id) THEN
    RAISE EXCEPTION 'the org needs an owner' USING ERRCODE = 'check_violation', CONSTRAINT = 'org_last_owner';
  END IF;
  RETURN CASE TG_OP WHEN 'DELETE' THEN OLD ELSE NEW END;
END $$;
-- +goose StatementEnd
CREATE TRIGGER org_members_owner BEFORE UPDATE OF role_id OR DELETE ON org_members
  FOR EACH ROW EXECUTE FUNCTION hagane_org_members_owner();

-- Removes p from org oid for a request holding org.members.write there:
-- its membership, its place on the org's own-membered teams, and its repo
-- grants in the org. 'idp_managed' when an IdP-linked team of the org has
-- it (the IdP must drop it from the group), 'not_member' when it has
-- nothing to lose, 'forbidden' without the permission, else 'removed'.
-- +goose StatementBegin
CREATE FUNCTION hagane_remove_org_member(oid uuid, p uuid) RETURNS text
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  n int := 0;
  k int;
BEGIN
  IF NOT 'org.members.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), oid))
     OR NOT EXISTS (SELECT 1 FROM orgs WHERE id = oid AND enterprise_id = hagane_current_enterprise()) THEN
    RETURN 'forbidden';
  END IF;
  IF EXISTS (SELECT 1 FROM teams t JOIN idp_groups g ON g.id = t.idp_group_id AND g.deleted_at IS NULL
             JOIN idp_group_members gm ON gm.group_id = g.id
             WHERE t.org_id = oid AND t.deleted_at IS NULL AND gm.principal_id = p) THEN
    RETURN 'idp_managed';
  END IF;
  DELETE FROM org_members WHERE org_id = oid AND principal_id = p;
  GET DIAGNOSTICS k = ROW_COUNT; n := n + k;
  DELETE FROM team_members m USING teams t WHERE t.id = m.team_id AND t.org_id = oid AND m.principal_id = p;
  GET DIAGNOSTICS k = ROW_COUNT; n := n + k;
  DELETE FROM repo_grants g USING repos r WHERE r.id = g.repo_id AND r.org_id = oid AND g.principal_id = p;
  GET DIAGNOSTICS k = ROW_COUNT; n := n + k;
  RETURN CASE WHEN n = 0 THEN 'not_member' ELSE 'removed' END;
END $$;
-- +goose StatementEnd

-- ---- Policies ----

CREATE POLICY org_members_insert ON org_members FOR INSERT TO hagane_app
  WITH CHECK ('org.members.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), org_id))
    AND hagane_org_role_grantable(hagane_current_principal(), org_id, role_id)
    AND EXISTS (SELECT 1 FROM orgs o JOIN principals p ON p.id = principal_id AND p.enterprise_id = o.enterprise_id
      AND p.kind IN ('user', 'bot') AND p.deleted_at IS NULL
      WHERE o.id = org_id AND o.enterprise_id = hagane_current_enterprise()));
CREATE POLICY org_members_update ON org_members FOR UPDATE TO hagane_app
  USING ('org.members.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), org_id)))
  WITH CHECK ('org.members.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), org_id))
    AND hagane_org_role_grantable(hagane_current_principal(), org_id, role_id));

CREATE POLICY repo_grants_write ON repo_grants FOR ALL TO hagane_app
  USING ('repo.collaborators.write' = ANY(hagane_request_repo_perms(repo_id)))
  WITH CHECK ('repo.collaborators.write' = ANY(hagane_request_repo_perms(repo_id))
    AND hagane_repo_role_grantable(repo_id, role_id)
    AND EXISTS (SELECT 1 FROM repos r JOIN principals p ON p.id = principal_id AND p.enterprise_id = r.enterprise_id
      AND p.deleted_at IS NULL WHERE r.id = repo_id));

GRANT INSERT, UPDATE ON org_members TO hagane_app;
GRANT INSERT, UPDATE, DELETE ON repo_grants TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_role_grantable(uuid, uuid, uuid), hagane_repo_role_grantable(uuid, uuid),
  hagane_is_org_member(uuid, uuid), hagane_org_members_owner(), hagane_remove_org_member(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_role_grantable(uuid, uuid, uuid), hagane_repo_role_grantable(uuid, uuid),
  hagane_is_org_member(uuid, uuid), hagane_remove_org_member(uuid, uuid) TO hagane_app;

-- +goose Down
REVOKE INSERT, UPDATE, DELETE ON repo_grants FROM hagane_app;
REVOKE INSERT, UPDATE ON org_members FROM hagane_app;
DROP POLICY repo_grants_write ON repo_grants;
DROP POLICY org_members_update ON org_members;
DROP POLICY org_members_insert ON org_members;
DROP FUNCTION hagane_remove_org_member(uuid, uuid);
DROP TRIGGER org_members_owner ON org_members;
DROP FUNCTION hagane_org_members_owner();
DROP FUNCTION hagane_is_org_member(uuid, uuid);
DROP FUNCTION hagane_repo_role_grantable(uuid, uuid);
DROP FUNCTION hagane_org_role_grantable(uuid, uuid, uuid);
