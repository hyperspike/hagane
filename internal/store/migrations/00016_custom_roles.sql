-- +goose Up
-- Custom roles, and the enterprise as an API resource.
--
-- An enterprise's own roles (roles.enterprise_id) are any set of the
-- catalogue's permissions at their level, repo or org, and an org role may
-- carry a repo role on every repo of the org. They are given exactly as
-- built-in roles are: team repo roles, collaborators, org members. Their
-- names can't shadow a built-in role's (hagane_roles_name).
--
-- Enterprise roles are a level of their own: every principal of the
-- enterprise holds the built-in "member" role there, and enterprise_members
-- gives more (the built-in "owner", which manages the enterprise's roles).
-- Owners are made with `hagane enterprise-owner`, as the schema owner.
ALTER TABLE roles DROP CONSTRAINT roles_level_check;
ALTER TABLE roles ADD CONSTRAINT roles_level_check CHECK (level IN ('repo', 'org', 'team', 'enterprise'));
ALTER TABLE roles ADD COLUMN description text NOT NULL DEFAULT '';
ALTER TABLE roles ADD CONSTRAINT roles_custom_level CHECK (enterprise_id IS NULL OR level IN ('repo', 'org'));
ALTER TABLE roles ADD CONSTRAINT roles_custom_name CHECK (enterprise_id IS NULL OR name ~ '^[a-z0-9][a-z0-9_-]{0,62}$');

CREATE TABLE enterprise_members (
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  principal_id  uuid NOT NULL REFERENCES principals,
  role_id       uuid NOT NULL REFERENCES roles,
  PRIMARY KEY (enterprise_id, principal_id)
);

-- A custom role's name isn't a built-in one's at its level, so a name
-- always means one role. A carried repo role is one the enterprise may use.
-- +goose StatementBegin
CREATE FUNCTION hagane_roles_name() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.enterprise_id IS NOT NULL AND EXISTS (
       SELECT 1 FROM roles WHERE enterprise_id IS NULL AND level = NEW.level AND name = NEW.name) THEN
    RAISE EXCEPTION 'a built-in role has the name %', NEW.name USING ERRCODE = 'unique_violation', CONSTRAINT = 'roles_builtin_name';
  END IF;
  IF NEW.repo_role_id IS NOT NULL AND NOT EXISTS (
       SELECT 1 FROM roles WHERE id = NEW.repo_role_id AND level = 'repo'
         AND (enterprise_id IS NULL OR enterprise_id IS NOT DISTINCT FROM NEW.enterprise_id)) THEN
    RAISE EXCEPTION 'not a repo role of the enterprise' USING ERRCODE = 'check_violation', CONSTRAINT = 'roles_repo_role';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER roles_name BEFORE INSERT OR UPDATE OF name, level, repo_role_id ON roles
  FOR EACH ROW EXECUTE FUNCTION hagane_roles_name();

-- What p may do in enterprise eid: the built-in member role for every
-- principal of it, plus its enterprise_members role. An agent is its human.
CREATE FUNCTION hagane_principal_enterprise_perms(p uuid, eid uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH who AS (
    SELECT CASE WHEN a.kind = 'agent' THEN a.on_behalf_of ELSE a.id END AS id
    FROM principals a WHERE a.id = p AND a.deleted_at IS NULL AND a.enterprise_id = eid
  )
  SELECT hagane_role_perms(ARRAY(
    SELECT r.id FROM roles r WHERE r.enterprise_id IS NULL AND r.level = 'enterprise' AND r.name = 'member'
      AND EXISTS (SELECT 1 FROM who)
    UNION SELECT em.role_id FROM enterprise_members em JOIN who ON who.id = em.principal_id
      JOIN principals h ON h.id = who.id AND h.deleted_at IS NULL
    WHERE em.enterprise_id = eid))
$$;

-- The caller's enterprise by slug, and what the request may do in it
-- (effective: within the credential) and its principal may (held). Other
-- enterprises are invisible.
CREATE FUNCTION hagane_authorize_enterprise(slug_ text)
RETURNS TABLE (enterprise_id uuid, effective text[], held text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH e AS (SELECT id FROM enterprises WHERE lower(slug) = lower(slug_) AND id = hagane_current_enterprise()),
  held AS (SELECT e.id, hagane_principal_enterprise_perms(hagane_current_principal(), e.id) AS perms FROM e),
  cred AS (SELECT permissions FROM credentials WHERE id = hagane_current_credential())
  SELECT held.id,
         CASE WHEN (SELECT permissions FROM cred) IS NULL THEN held.perms
              ELSE hagane_intersect(held.perms, (SELECT permissions FROM cred)) END,
         held.perms
  FROM held
$$;

-- roles and role_permissions already tell gitdb of changes (00004).

-- ---- Policies ----

CREATE POLICY roles_write ON roles FOR ALL TO hagane_app
  USING (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.roles.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)))
  WITH CHECK (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.roles.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)));
CREATE POLICY role_permissions_write ON role_permissions FOR ALL TO hagane_app
  USING (EXISTS (SELECT 1 FROM roles r WHERE r.id = role_id AND r.enterprise_id = hagane_current_enterprise()
    AND 'enterprise.roles.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), r.enterprise_id))))
  WITH CHECK (EXISTS (SELECT 1 FROM roles r WHERE r.id = role_id AND r.enterprise_id = hagane_current_enterprise()
    AND 'enterprise.roles.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), r.enterprise_id))));

ALTER TABLE enterprise_members ENABLE ROW LEVEL SECURITY;
CREATE POLICY enterprise_members_tenant ON enterprise_members FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise());

GRANT INSERT, UPDATE, DELETE ON roles, role_permissions TO hagane_app;
GRANT SELECT ON enterprise_members TO hagane_app;
REVOKE ALL ON FUNCTION hagane_roles_name(), hagane_principal_enterprise_perms(uuid, uuid),
  hagane_authorize_enterprise(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_principal_enterprise_perms(uuid, uuid), hagane_authorize_enterprise(text) TO hagane_app;

-- +goose Down
REVOKE INSERT, UPDATE, DELETE ON roles, role_permissions FROM hagane_app;
DROP POLICY role_permissions_write ON role_permissions;
DROP POLICY roles_write ON roles;
DROP FUNCTION hagane_authorize_enterprise(text);
DROP FUNCTION hagane_principal_enterprise_perms(uuid, uuid);
DROP TRIGGER roles_name ON roles;
DROP FUNCTION hagane_roles_name();
DROP TABLE enterprise_members;
DELETE FROM roles WHERE enterprise_id IS NOT NULL;
DELETE FROM roles WHERE level = 'enterprise';
ALTER TABLE roles DROP CONSTRAINT roles_custom_name;
ALTER TABLE roles DROP CONSTRAINT roles_custom_level;
ALTER TABLE roles DROP COLUMN description;
ALTER TABLE roles DROP CONSTRAINT roles_level_check;
ALTER TABLE roles ADD CONSTRAINT roles_level_check CHECK (level IN ('repo', 'org', 'team'));
