-- +goose Up
-- Team maintainers. A team's own member may be its maintainer; the built-in
-- team role "maintainer" (SyncBuiltinRoles) holds what that allows, which
-- the org's owners (org.teams.write) hold on every team in the org.
-- Creating and deleting teams, their repo roles and their IdP group stay
-- the owners'.
ALTER TABLE roles DROP CONSTRAINT roles_level_check;
ALTER TABLE roles ADD CONSTRAINT roles_level_check CHECK (level IN ('repo', 'org', 'team'));

ALTER TABLE team_members ADD COLUMN role text NOT NULL DEFAULT 'member' CHECK (role IN ('member', 'maintainer'));

-- The membership view gains the role; an IdP group's members are members.
CREATE OR REPLACE VIEW team_membership WITH (security_invoker = true) AS
  SELECT t.id AS team_id, t.org_id, m.principal_id, m.role
  FROM teams t JOIN team_members m ON m.team_id = t.id
  WHERE t.deleted_at IS NULL AND t.idp_group_id IS NULL
  UNION ALL
  SELECT t.id, t.org_id, gm.principal_id, 'member'
  FROM teams t JOIN idp_groups g ON g.id = t.idp_group_id AND g.deleted_at IS NULL
  JOIN idp_group_members gm ON gm.group_id = g.id
  WHERE t.deleted_at IS NULL;

-- What p may do on the team: the team role's permissions, as its
-- maintainer or as an org owner. An agent is its human.
CREATE FUNCTION hagane_principal_team_perms(p uuid, tid uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH t AS (SELECT id, org_id, idp_group_id FROM teams WHERE id = tid AND deleted_at IS NULL),
  who AS (
    SELECT CASE WHEN kind = 'agent' THEN on_behalf_of ELSE id END AS id
    FROM principals WHERE id = p AND deleted_at IS NULL
  )
  SELECT hagane_role_perms(ARRAY(
    SELECT r.id FROM roles r, t
    WHERE r.enterprise_id IS NULL AND r.level = 'team' AND r.name = 'maintainer'
      AND ('org.teams.write' = ANY(hagane_principal_org_perms(p, t.org_id))
        OR (t.idp_group_id IS NULL AND EXISTS (
          SELECT 1 FROM team_members m JOIN who ON who.id = m.principal_id JOIN principals pr ON pr.id = who.id AND pr.deleted_at IS NULL
          WHERE m.team_id = t.id AND m.role = 'maintainer')))))
$$;

-- The team by its org's login and its slug, and what the request may do on
-- it (effective: within the credential) and what its principal may (held).
CREATE FUNCTION hagane_authorize_team(org_login text, team_slug text)
RETURNS TABLE (team_id uuid, effective text[], held text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH t AS (
    SELECT t.id FROM teams t JOIN orgs o ON o.id = t.org_id
    WHERE lower(o.login) = lower(org_login) AND o.deleted_at IS NULL
      AND t.slug = team_slug AND t.deleted_at IS NULL AND t.enterprise_id = hagane_current_enterprise()
  ),
  held AS (SELECT t.id, hagane_principal_team_perms(hagane_current_principal(), t.id) AS perms FROM t),
  cred AS (SELECT permissions FROM credentials WHERE id = hagane_current_credential())
  SELECT held.id,
         CASE WHEN (SELECT permissions FROM cred) IS NULL THEN held.perms
              ELSE hagane_intersect(held.perms, (SELECT permissions FROM cred)) END,
         held.perms
  FROM held
$$;

-- A maintainer may rename and describe a team, not delete it, move it or
-- link it: those columns take org.teams.write. Only the app is checked (the
-- migrator and SCIM's functions don't act for a principal).
-- +goose StatementBegin
CREATE FUNCTION hagane_teams_guard() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF hagane_current_principal() IS NOT NULL
     AND (NEW.deleted_at IS DISTINCT FROM OLD.deleted_at OR NEW.idp_group_id IS DISTINCT FROM OLD.idp_group_id
          OR NEW.org_id IS DISTINCT FROM OLD.org_id OR NEW.enterprise_id IS DISTINCT FROM OLD.enterprise_id
          OR NEW.slug IS DISTINCT FROM OLD.slug)
     AND NOT 'org.teams.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), OLD.org_id)) THEN
    RAISE EXCEPTION 'changing this takes org.teams.write' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER teams_guard BEFORE UPDATE ON teams FOR EACH ROW EXECUTE FUNCTION hagane_teams_guard();

DROP POLICY teams_update ON teams;
CREATE POLICY teams_update ON teams FOR UPDATE TO hagane_app
  USING (enterprise_id = hagane_current_enterprise()
    AND 'team.settings.write' = ANY(hagane_principal_team_perms(hagane_current_principal(), id)))
  WITH CHECK (enterprise_id = hagane_current_enterprise());

DROP POLICY team_members_write ON team_members;
CREATE POLICY team_members_write ON team_members FOR ALL TO hagane_app
  USING ('team.members.write' = ANY(hagane_principal_team_perms(hagane_current_principal(), team_id)))
  WITH CHECK ('team.members.write' = ANY(hagane_principal_team_perms(hagane_current_principal(), team_id))
    AND EXISTS (SELECT 1 FROM teams t JOIN principals p ON p.id = principal_id AND p.enterprise_id = t.enterprise_id
      WHERE t.id = team_id));

REVOKE ALL ON FUNCTION hagane_principal_team_perms(uuid, uuid), hagane_authorize_team(text, text), hagane_teams_guard() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_principal_team_perms(uuid, uuid), hagane_authorize_team(text, text) TO hagane_app;

-- +goose Down
DROP POLICY team_members_write ON team_members;
CREATE POLICY team_members_write ON team_members FOR ALL TO hagane_app
  USING (EXISTS (SELECT 1 FROM teams t WHERE t.id = team_id
    AND 'org.teams.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), t.org_id))))
  WITH CHECK (EXISTS (SELECT 1 FROM teams t JOIN principals p ON p.id = principal_id AND p.enterprise_id = t.enterprise_id
    WHERE t.id = team_id AND 'org.teams.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), t.org_id))));
DROP POLICY teams_update ON teams;
CREATE POLICY teams_update ON teams FOR UPDATE TO hagane_app
  USING (enterprise_id = hagane_current_enterprise()
    AND 'org.teams.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), org_id)))
  WITH CHECK (enterprise_id = hagane_current_enterprise()
    AND 'org.teams.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), org_id)));
DROP TRIGGER teams_guard ON teams;
DROP FUNCTION hagane_teams_guard();
DROP FUNCTION hagane_authorize_team(text, text);
DROP FUNCTION hagane_principal_team_perms(uuid, uuid);
DROP VIEW team_membership;
CREATE VIEW team_membership WITH (security_invoker = true) AS
  SELECT t.id AS team_id, t.org_id, m.principal_id
  FROM teams t JOIN team_members m ON m.team_id = t.id
  WHERE t.deleted_at IS NULL AND t.idp_group_id IS NULL
  UNION ALL
  SELECT t.id, t.org_id, gm.principal_id
  FROM teams t JOIN idp_groups g ON g.id = t.idp_group_id AND g.deleted_at IS NULL
  JOIN idp_group_members gm ON gm.group_id = g.id
  WHERE t.deleted_at IS NULL;
GRANT SELECT ON team_membership TO hagane_app;
ALTER TABLE team_members DROP COLUMN role;
DELETE FROM roles WHERE level = 'team';
ALTER TABLE roles DROP CONSTRAINT roles_level_check;
ALTER TABLE roles ADD CONSTRAINT roles_level_check CHECK (level IN ('repo', 'org'));
