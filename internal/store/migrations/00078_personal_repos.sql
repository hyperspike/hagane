-- +goose Up
-- Personal repositories (createUserRepository): a user's repositories live
-- in a personal org, a hidden org row named after them that they own, made
-- the first time they create one. Everything keyed on a repository's org
-- (permissions, rulesets, secrets, audit, gitdb's namespace) works as for
-- any org; the org itself is no org to the API: getOrganization and every
-- /orgs/{org} operation answer 404 for it, and it isn't listed among the
-- user's orgs. gitdb models users the same way: each has a personal org
-- named after their login (and the two share one namespace, 00003).
ALTER TABLE orgs ADD COLUMN personal_principal_id uuid UNIQUE REFERENCES principals;

-- A personal org shares its principal's name (00003): the principal holds
-- it in namespaces, and the org claims none of its own.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_claim_namespace() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  k text := CASE TG_TABLE_NAME WHEN 'orgs' THEN 'org' ELSE 'principal' END;
BEGIN
  IF TG_TABLE_NAME = 'orgs' THEN -- nested: principals has no such field
    IF NEW.personal_principal_id IS NOT NULL THEN
      RETURN NEW;
    END IF;
  END IF;
  IF TG_OP = 'UPDATE' THEN
    IF lower(NEW.login) = lower(OLD.login) THEN
      RETURN NEW;
    END IF;
    DELETE FROM namespaces WHERE name = lower(OLD.login) AND owner_id = OLD.id;
  END IF;
  INSERT INTO namespaces (name, kind, owner_id) VALUES (lower(NEW.login), k, NEW.id);
  RETURN NEW;
EXCEPTION WHEN unique_violation THEN
  RAISE unique_violation USING MESSAGE = format('the name %L is taken', NEW.login),
    CONSTRAINT = 'namespaces_pkey';
END $$;
-- +goose StatementEnd

-- A personal org follows its principal's login (a purge's tombstone too).
-- gitdb_org doesn't: gitdb keeps its own name for the namespace.
-- +goose StatementBegin
CREATE FUNCTION hagane_personal_org_rename() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  UPDATE orgs SET login = NEW.login WHERE personal_principal_id = NEW.id AND login <> NEW.login;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER principals_personal_org AFTER UPDATE OF login ON principals
  FOR EACH ROW WHEN (OLD.login IS DISTINCT FROM NEW.login) EXECUTE FUNCTION hagane_personal_org_rename();

-- The caller's personal org, made if it isn't yet: only users have one.
-- +goose StatementBegin
CREATE FUNCTION hagane_personal_org(now_at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); p principals%ROWTYPE; oid uuid; owner_role uuid;
BEGIN
  SELECT * INTO p FROM principals WHERE id = me AND deleted_at IS NULL;
  IF NOT FOUND OR p.kind <> 'user' THEN
    RAISE EXCEPTION 'only users have personal repositories' USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT id INTO oid FROM orgs WHERE personal_principal_id = me;
  IF FOUND THEN
    RETURN oid;
  END IF;
  SELECT id INTO STRICT owner_role FROM roles WHERE enterprise_id IS NULL AND level = 'org' AND name = 'owner';
  oid := gen_random_uuid();
  INSERT INTO orgs (id, enterprise_id, login, name, gitdb_org, created_at, personal_principal_id)
  VALUES (oid, p.enterprise_id, p.login, p.display_name, lower(p.login), now_at, me);
  INSERT INTO org_members (org_id, principal_id, role_id) VALUES (oid, me, owner_role);
  RETURN oid;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_personal_org(timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_personal_org(timestamptz) TO hagane_app;

-- As in 00029, but a personal org is no org to the API.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_authorize_org(org_login text)
RETURNS TABLE (org_id uuid, effective text[], held text[], sso text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH o AS (SELECT id FROM orgs WHERE lower(login) = lower(org_login) AND deleted_at IS NULL
             AND personal_principal_id IS NULL),
  held AS (SELECT o.id, hagane_principal_org_perms(hagane_current_principal(), o.id) AS perms,
             hagane_sso_unmet(hagane_current_principal(), hagane_current_credential(), o.id) AS sso FROM o),
  cred AS (SELECT permissions FROM credentials WHERE id = hagane_current_credential()),
  anyone AS (SELECT hagane_role_perms(ARRAY(SELECT id FROM roles WHERE enterprise_id IS NULL AND level = 'org'
             AND name = 'viewer')) AS perms)
  SELECT held.id,
         hagane_intersect(
           CASE WHEN (SELECT permissions FROM cred) IS NULL THEN held.perms
                ELSE hagane_intersect(held.perms, (SELECT permissions FROM cred)) END,
           CASE WHEN held.sso = '' THEN held.perms ELSE (SELECT perms FROM anyone) END),
         held.perms, held.sso
  FROM held
$$;
-- +goose StatementEnd

-- As in 00014, but a personal repository's collaborators need no
-- membership: a personal org has none but its owner.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_own_repo_perms(p uuid, rid uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH RECURSIVE r AS (SELECT id, org_id FROM repos WHERE id = rid),
  live AS (SELECT id FROM principals WHERE id = p AND deleted_at IS NULL),
  personal AS (SELECT 1 FROM r JOIN orgs o ON o.id = r.org_id WHERE o.personal_principal_id IS NOT NULL),
  m AS (
    SELECT om.role_id FROM org_members om JOIN r ON om.org_id = r.org_id JOIN live ON live.id = om.principal_id
  ),
  tm AS (
    SELECT DISTINCT x.team_id FROM team_membership x JOIN r ON x.org_id = r.org_id JOIN live ON live.id = x.principal_id
  ),
  -- The member's teams and every team above them (the tree is at most 8
  -- deep; the bound only guards the recursion).
  above(team_id, n) AS (
    SELECT team_id, 1 FROM tm
    UNION
    SELECT t.parent_id, above.n + 1 FROM above JOIN teams t ON t.id = above.team_id
    JOIN teams pt ON pt.id = t.parent_id AND pt.deleted_at IS NULL
    WHERE above.n < 16
  ),
  granted AS (
    SELECT g.role_id FROM repo_grants g WHERE g.repo_id = rid AND g.principal_id = p
      AND (EXISTS (SELECT 1 FROM m) OR EXISTS (SELECT 1 FROM tm)
           OR (EXISTS (SELECT 1 FROM personal) AND EXISTS (SELECT 1 FROM live)))
    UNION
    SELECT o.repo_role_id FROM m JOIN roles o ON o.id = m.role_id WHERE o.repo_role_id IS NOT NULL
    UNION
    SELECT g.role_id FROM team_repo_grants g JOIN (SELECT DISTINCT team_id FROM above) a ON a.team_id = g.team_id
    WHERE g.repo_id = rid
  )
  SELECT ARRAY(
    SELECT unnest(hagane_visibility_repo_perms(p, rid))
    UNION SELECT unnest(hagane_role_perms(ARRAY(SELECT role_id FROM granted)))
    ORDER BY 1)
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_own_repo_perms(p uuid, rid uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH RECURSIVE r AS (SELECT id, org_id FROM repos WHERE id = rid),
  live AS (SELECT id FROM principals WHERE id = p AND deleted_at IS NULL),
  m AS (
    SELECT om.role_id FROM org_members om JOIN r ON om.org_id = r.org_id JOIN live ON live.id = om.principal_id
  ),
  tm AS (
    SELECT DISTINCT x.team_id FROM team_membership x JOIN r ON x.org_id = r.org_id JOIN live ON live.id = x.principal_id
  ),
  -- The member's teams and every team above them (the tree is at most 8
  -- deep; the bound only guards the recursion).
  above(team_id, n) AS (
    SELECT team_id, 1 FROM tm
    UNION
    SELECT t.parent_id, above.n + 1 FROM above JOIN teams t ON t.id = above.team_id
    JOIN teams pt ON pt.id = t.parent_id AND pt.deleted_at IS NULL
    WHERE above.n < 16
  ),
  granted AS (
    SELECT g.role_id FROM repo_grants g WHERE g.repo_id = rid AND g.principal_id = p
      AND (EXISTS (SELECT 1 FROM m) OR EXISTS (SELECT 1 FROM tm))
    UNION
    SELECT o.repo_role_id FROM m JOIN roles o ON o.id = m.role_id WHERE o.repo_role_id IS NOT NULL
    UNION
    SELECT g.role_id FROM team_repo_grants g JOIN (SELECT DISTINCT team_id FROM above) a ON a.team_id = g.team_id
    WHERE g.repo_id = rid
  )
  SELECT ARRAY(
    SELECT unnest(hagane_visibility_repo_perms(p, rid))
    UNION SELECT unnest(hagane_role_perms(ARRAY(SELECT role_id FROM granted)))
    ORDER BY 1)
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_authorize_org(org_login text)
RETURNS TABLE (org_id uuid, effective text[], held text[], sso text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH o AS (SELECT id FROM orgs WHERE lower(login) = lower(org_login) AND deleted_at IS NULL),
  held AS (SELECT o.id, hagane_principal_org_perms(hagane_current_principal(), o.id) AS perms,
             hagane_sso_unmet(hagane_current_principal(), hagane_current_credential(), o.id) AS sso FROM o),
  cred AS (SELECT permissions FROM credentials WHERE id = hagane_current_credential()),
  anyone AS (SELECT hagane_role_perms(ARRAY(SELECT id FROM roles WHERE enterprise_id IS NULL AND level = 'org'
             AND name = 'viewer')) AS perms)
  SELECT held.id,
         hagane_intersect(
           CASE WHEN (SELECT permissions FROM cred) IS NULL THEN held.perms
                ELSE hagane_intersect(held.perms, (SELECT permissions FROM cred)) END,
           CASE WHEN held.sso = '' THEN held.perms ELSE (SELECT perms FROM anyone) END),
         held.perms, held.sso
  FROM held
$$;
-- +goose StatementEnd
DROP FUNCTION hagane_personal_org(timestamptz);
DROP TRIGGER principals_personal_org ON principals;
DROP FUNCTION hagane_personal_org_rename();
DELETE FROM org_members WHERE org_id IN (SELECT id FROM orgs WHERE personal_principal_id IS NOT NULL);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_claim_namespace() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  k text := CASE TG_TABLE_NAME WHEN 'orgs' THEN 'org' ELSE 'principal' END;
BEGIN
  IF TG_OP = 'UPDATE' THEN
    IF lower(NEW.login) = lower(OLD.login) THEN
      RETURN NEW;
    END IF;
    DELETE FROM namespaces WHERE name = lower(OLD.login) AND owner_id = OLD.id;
  END IF;
  INSERT INTO namespaces (name, kind, owner_id) VALUES (lower(NEW.login), k, NEW.id);
  RETURN NEW;
EXCEPTION WHEN unique_violation THEN
  RAISE unique_violation USING MESSAGE = format('the name %L is taken', NEW.login),
    CONSTRAINT = 'namespaces_pkey';
END $$;
-- +goose StatementEnd
ALTER TABLE orgs DROP COLUMN personal_principal_id;
