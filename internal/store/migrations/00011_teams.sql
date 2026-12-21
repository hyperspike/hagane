-- +goose Up
-- Teams. A team is in one org, with members and roles on the org's repos.
-- Its members are members of the org (the built-in member role), and its
-- repo roles are theirs, through the permission function, so RLS, the
-- API's checks and gitdb's AuthzProvider all see them.
--
-- A team linked to an IdP group (idp_group_id) takes its members from the
-- group, as SCIM keeps it, and its own team_members don't count: SCIM
-- adding someone to the group gives them the team's access at once, and
-- deprovisioning takes it away.
CREATE TABLE teams (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL,
  org_id        uuid NOT NULL,
  slug          text NOT NULL CHECK (slug ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
  name          text NOT NULL CHECK (name <> ''),
  description   text NOT NULL DEFAULT '',
  idp_group_id  uuid REFERENCES idp_groups,
  created_at    timestamptz NOT NULL,
  updated_at    timestamptz NOT NULL,
  deleted_at    timestamptz,
  FOREIGN KEY (org_id, enterprise_id) REFERENCES orgs (id, enterprise_id)
);
CREATE UNIQUE INDEX teams_live_slug ON teams (org_id, slug) WHERE deleted_at IS NULL;
CREATE INDEX teams_idp_group ON teams (idp_group_id) WHERE idp_group_id IS NOT NULL AND deleted_at IS NULL;

CREATE TABLE team_members (
  team_id      uuid NOT NULL REFERENCES teams,
  principal_id uuid NOT NULL REFERENCES principals,
  PRIMARY KEY (team_id, principal_id)
);
CREATE INDEX team_members_principal ON team_members (principal_id);

CREATE TABLE team_repo_grants (
  team_id uuid NOT NULL REFERENCES teams,
  repo_id uuid NOT NULL REFERENCES repos,
  role_id uuid NOT NULL REFERENCES roles,
  PRIMARY KEY (team_id, repo_id)
);
CREATE INDEX team_repo_grants_repo ON team_repo_grants (repo_id);

-- Who is in which live team: its own members, or its IdP group's. As the
-- invoker, so the server sees it through RLS.
CREATE VIEW team_membership WITH (security_invoker = true) AS
  SELECT t.id AS team_id, t.org_id, m.principal_id
  FROM teams t JOIN team_members m ON m.team_id = t.id
  WHERE t.deleted_at IS NULL AND t.idp_group_id IS NULL
  UNION ALL
  SELECT t.id, t.org_id, gm.principal_id
  FROM teams t JOIN idp_groups g ON g.id = t.idp_group_id AND g.deleted_at IS NULL
  JOIN idp_group_members gm ON gm.group_id = g.id
  WHERE t.deleted_at IS NULL;

-- ---- The permission function, with teams ----

-- As before, and: a live team of the repo's org makes its member an org
-- member (so repo grants count), and gives it the team's role on the repo.
CREATE OR REPLACE FUNCTION hagane_own_repo_perms(p uuid, rid uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH r AS (SELECT id, org_id FROM repos WHERE id = rid),
  live AS (SELECT id FROM principals WHERE id = p AND deleted_at IS NULL),
  m AS (
    SELECT om.role_id FROM org_members om JOIN r ON om.org_id = r.org_id JOIN live ON live.id = om.principal_id
  ),
  tm AS (
    SELECT DISTINCT x.team_id FROM team_membership x JOIN r ON x.org_id = r.org_id JOIN live ON live.id = x.principal_id
  ),
  granted AS (
    SELECT g.role_id FROM repo_grants g WHERE g.repo_id = rid AND g.principal_id = p
      AND (EXISTS (SELECT 1 FROM m) OR EXISTS (SELECT 1 FROM tm))
    UNION
    SELECT o.repo_role_id FROM m JOIN roles o ON o.id = m.role_id WHERE o.repo_role_id IS NOT NULL
    UNION
    SELECT g.role_id FROM team_repo_grants g JOIN tm ON tm.team_id = g.team_id WHERE g.repo_id = rid
  )
  SELECT ARRAY(
    SELECT unnest(hagane_visibility_repo_perms(p, rid))
    UNION SELECT unnest(hagane_role_perms(ARRAY(SELECT role_id FROM granted)))
    ORDER BY 1)
$$;

-- As before, and: a member of a live team of the org holds the built-in
-- member role there.
CREATE OR REPLACE FUNCTION hagane_principal_org_perms(p uuid, oid uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH who AS (
    SELECT CASE WHEN kind = 'agent' THEN on_behalf_of ELSE id END AS id
    FROM principals WHERE id = p AND deleted_at IS NULL
  )
  SELECT hagane_role_perms(ARRAY(
    SELECT id FROM roles WHERE enterprise_id IS NULL AND level = 'org' AND name = 'viewer'
    UNION SELECT om.role_id FROM org_members om JOIN who ON om.principal_id = who.id WHERE om.org_id = oid
    UNION SELECT rl.id FROM roles rl WHERE rl.enterprise_id IS NULL AND rl.level = 'org' AND rl.name = 'member'
      AND EXISTS (SELECT 1 FROM team_membership x JOIN who ON x.principal_id = who.id WHERE x.org_id = oid)))
$$;

-- An identity provider's slug, for the enterprise's own providers (the
-- server can't read identity_providers, which hold client secrets).
CREATE FUNCTION hagane_idp_slug(provider uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT slug FROM identity_providers WHERE id = provider AND enterprise_id = hagane_current_enterprise()
$$;

-- ---- gitdb hears about team changes (AuthzProvider Watch) ----

-- +goose StatementBegin
CREATE FUNCTION hagane_team_authz_notify() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ps bigint[];
  rs bigint[];
BEGIN
  CASE TG_TABLE_NAME
  WHEN 'team_members', 'idp_group_members' THEN
    SELECT array_agg(DISTINCT pr.gitdb_id) INTO ps FROM principals pr
    WHERE pr.gitdb_id IS NOT NULL AND (pr.id IN (OLD.principal_id, NEW.principal_id)
      OR pr.on_behalf_of IN (OLD.principal_id, NEW.principal_id));
  WHEN 'team_repo_grants' THEN
    rs := ARRAY(SELECT DISTINCT r.gitdb_id FROM repos r WHERE r.id IN (OLD.repo_id, NEW.repo_id) AND r.gitdb_id IS NOT NULL);
  ELSE
    -- A team deleted or linked, or a group deleted: rare; forget it all.
    PERFORM pg_notify('hagane_authz', '{"all":true}');
    RETURN NULL;
  END CASE;
  IF cardinality(ps) > 0 OR cardinality(rs) > 0 THEN
    PERFORM pg_notify('hagane_authz', json_build_object('principals', coalesce(ps, '{}'), 'repos', coalesce(rs, '{}'))::text);
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd

CREATE TRIGGER team_members_authz AFTER INSERT OR DELETE ON team_members
  FOR EACH ROW EXECUTE FUNCTION hagane_team_authz_notify();
CREATE TRIGGER idp_group_members_authz AFTER INSERT OR DELETE ON idp_group_members
  FOR EACH ROW EXECUTE FUNCTION hagane_team_authz_notify();
CREATE TRIGGER team_repo_grants_authz AFTER INSERT OR UPDATE OR DELETE ON team_repo_grants
  FOR EACH ROW EXECUTE FUNCTION hagane_team_authz_notify();
CREATE TRIGGER teams_authz AFTER UPDATE OF deleted_at, idp_group_id, org_id ON teams
  FOR EACH ROW EXECUTE FUNCTION hagane_team_authz_notify();
CREATE TRIGGER idp_groups_authz AFTER UPDATE OF deleted_at ON idp_groups
  FOR EACH ROW EXECUTE FUNCTION hagane_team_authz_notify();

-- ---- Policies ----

ALTER TABLE teams ENABLE ROW LEVEL SECURITY;
ALTER TABLE team_members ENABLE ROW LEVEL SECURITY;
ALTER TABLE team_repo_grants ENABLE ROW LEVEL SECURITY;

-- Teams are visible in the tenant; changing one takes org.teams.write in
-- its org (the server checks the credential too).
CREATE POLICY teams_tenant ON teams FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise());
CREATE POLICY teams_insert ON teams FOR INSERT TO hagane_app
  WITH CHECK (enterprise_id = hagane_current_enterprise()
    AND 'org.teams.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), org_id)));
CREATE POLICY teams_update ON teams FOR UPDATE TO hagane_app
  USING (enterprise_id = hagane_current_enterprise()
    AND 'org.teams.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), org_id)))
  WITH CHECK (enterprise_id = hagane_current_enterprise()
    AND 'org.teams.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), org_id)));

CREATE POLICY team_members_read ON team_members FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM teams t WHERE t.id = team_id));
CREATE POLICY team_members_write ON team_members FOR ALL TO hagane_app
  USING (EXISTS (SELECT 1 FROM teams t WHERE t.id = team_id
    AND 'org.teams.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), t.org_id))))
  WITH CHECK (EXISTS (SELECT 1 FROM teams t JOIN principals p ON p.id = principal_id AND p.enterprise_id = t.enterprise_id
    WHERE t.id = team_id AND 'org.teams.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), t.org_id))));

CREATE POLICY team_repo_grants_read ON team_repo_grants FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM teams t WHERE t.id = team_id));
CREATE POLICY team_repo_grants_write ON team_repo_grants FOR ALL TO hagane_app
  USING (EXISTS (SELECT 1 FROM teams t WHERE t.id = team_id
    AND 'org.teams.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), t.org_id))))
  WITH CHECK (EXISTS (SELECT 1 FROM teams t JOIN repos r ON r.id = repo_id AND r.org_id = t.org_id
    WHERE t.id = team_id AND 'org.teams.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), t.org_id))));

-- The enterprise's IdP groups are readable in the tenant, for linking.
CREATE POLICY idp_groups_tenant ON idp_groups FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise());
CREATE POLICY idp_group_members_tenant ON idp_group_members FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM idp_groups g WHERE g.id = group_id));

GRANT SELECT, INSERT, UPDATE ON teams TO hagane_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON team_members, team_repo_grants TO hagane_app;
GRANT SELECT ON idp_groups, idp_group_members, team_membership TO hagane_app;
REVOKE ALL ON FUNCTION hagane_idp_slug(uuid), hagane_team_authz_notify() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_idp_slug(uuid) TO hagane_app;

-- +goose Down
DROP TRIGGER idp_groups_authz ON idp_groups;
DROP TRIGGER teams_authz ON teams;
DROP TRIGGER team_repo_grants_authz ON team_repo_grants;
DROP TRIGGER idp_group_members_authz ON idp_group_members;
DROP TRIGGER team_members_authz ON team_members;
DROP FUNCTION hagane_team_authz_notify();
DROP FUNCTION hagane_idp_slug(uuid);
REVOKE SELECT ON idp_groups, idp_group_members FROM hagane_app;
DROP POLICY idp_group_members_tenant ON idp_group_members;
DROP POLICY idp_groups_tenant ON idp_groups;

CREATE OR REPLACE FUNCTION hagane_principal_org_perms(p uuid, oid uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH who AS (
    SELECT CASE WHEN kind = 'agent' THEN on_behalf_of ELSE id END AS id
    FROM principals WHERE id = p AND deleted_at IS NULL
  )
  SELECT hagane_role_perms(ARRAY(
    SELECT id FROM roles WHERE enterprise_id IS NULL AND level = 'org' AND name = 'viewer'
    UNION SELECT om.role_id FROM org_members om JOIN who ON om.principal_id = who.id WHERE om.org_id = oid))
$$;

CREATE OR REPLACE FUNCTION hagane_own_repo_perms(p uuid, rid uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH r AS (SELECT id, org_id FROM repos WHERE id = rid),
  m AS (
    SELECT om.role_id FROM org_members om JOIN r ON om.org_id = r.org_id
    JOIN principals pr ON pr.id = om.principal_id AND pr.deleted_at IS NULL
    WHERE om.principal_id = p
  ),
  granted AS (
    SELECT g.role_id FROM repo_grants g WHERE g.repo_id = rid AND g.principal_id = p AND EXISTS (SELECT 1 FROM m)
    UNION
    SELECT o.repo_role_id FROM m JOIN roles o ON o.id = m.role_id WHERE o.repo_role_id IS NOT NULL
  )
  SELECT ARRAY(
    SELECT unnest(hagane_visibility_repo_perms(p, rid))
    UNION SELECT unnest(hagane_role_perms(ARRAY(SELECT role_id FROM granted)))
    ORDER BY 1)
$$;

DROP VIEW team_membership;
DROP TABLE team_repo_grants;
DROP TABLE team_members;
DROP TABLE teams;
