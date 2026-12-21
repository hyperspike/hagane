-- +goose Up
-- Nested teams. A team may have a parent team in its org; a child team's
-- members hold the repo roles of every team above it (they aren't members
-- of those teams). Setting a parent changes access, so it takes
-- org.teams.write (hagane_teams_guard); hagane_teams_nest keeps the tree a
-- tree, in one org, at most 8 deep.
ALTER TABLE teams ADD COLUMN parent_id uuid REFERENCES teams;
CREATE INDEX teams_parent ON teams (parent_id) WHERE parent_id IS NOT NULL AND deleted_at IS NULL;

-- +goose StatementBegin
CREATE FUNCTION hagane_teams_nest() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  up   int;
  down int;
BEGIN
  IF NEW.deleted_at IS NOT NULL AND (TG_OP = 'INSERT' OR OLD.deleted_at IS NULL) THEN
    IF EXISTS (SELECT 1 FROM teams c WHERE c.parent_id = NEW.id AND c.deleted_at IS NULL) THEN
      RAISE EXCEPTION 'the team has child teams' USING ERRCODE = 'foreign_key_violation', CONSTRAINT = 'teams_children';
    END IF;
  END IF;
  IF NEW.parent_id IS NULL OR (TG_OP = 'UPDATE' AND NEW.parent_id IS NOT DISTINCT FROM OLD.parent_id) THEN
    RETURN NEW;
  END IF;
  -- One change to an org's tree at a time, so two can't make a cycle.
  PERFORM pg_advisory_xact_lock(hashtextextended('hagane_teams:' || NEW.org_id::text, 0));
  IF NOT EXISTS (SELECT 1 FROM teams p WHERE p.id = NEW.parent_id AND p.org_id = NEW.org_id AND p.deleted_at IS NULL) THEN
    RAISE EXCEPTION 'the parent is not a live team of the org' USING ERRCODE = 'check_violation', CONSTRAINT = 'teams_parent_org';
  END IF;
  -- The parent's depth (1 for a root), refusing a parent that is this team
  -- or below it.
  WITH RECURSIVE a(id, n) AS (
    SELECT NEW.parent_id, 1
    UNION ALL
    SELECT t.parent_id, a.n + 1 FROM a JOIN teams t ON t.id = a.id WHERE t.parent_id IS NOT NULL AND a.n < 64
  )
  SELECT max(n), bool_or(id = NEW.id)::int INTO up, down FROM a;
  IF down = 1 THEN
    RAISE EXCEPTION 'a team can''t be below itself' USING ERRCODE = 'check_violation', CONSTRAINT = 'teams_parent_cycle';
  END IF;
  -- How deep the team's own subtree goes (1 for no children).
  WITH RECURSIVE d(id, n) AS (
    SELECT NEW.id, 1
    UNION ALL
    SELECT c.id, d.n + 1 FROM d JOIN teams c ON c.parent_id = d.id AND c.deleted_at IS NULL WHERE d.n < 64
  )
  SELECT max(n) INTO down FROM d;
  IF up + down > 8 THEN
    RAISE EXCEPTION 'teams nest at most 8 deep' USING ERRCODE = 'check_violation', CONSTRAINT = 'teams_parent_depth';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER teams_nest BEFORE INSERT OR UPDATE OF parent_id, deleted_at ON teams
  FOR EACH ROW EXECUTE FUNCTION hagane_teams_nest();

-- The guard gains parent_id: a maintainer can't move the team in the tree.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_teams_guard() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF hagane_current_principal() IS NOT NULL
     AND (NEW.deleted_at IS DISTINCT FROM OLD.deleted_at OR NEW.idp_group_id IS DISTINCT FROM OLD.idp_group_id
          OR NEW.org_id IS DISTINCT FROM OLD.org_id OR NEW.enterprise_id IS DISTINCT FROM OLD.enterprise_id
          OR NEW.slug IS DISTINCT FROM OLD.slug OR NEW.parent_id IS DISTINCT FROM OLD.parent_id)
     AND NOT 'org.teams.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), OLD.org_id)) THEN
    RAISE EXCEPTION 'changing this takes org.teams.write' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd

-- gitdb forgets its answers when a team moves.
DROP TRIGGER teams_authz ON teams;
CREATE TRIGGER teams_authz AFTER UPDATE OF deleted_at, idp_group_id, org_id, parent_id ON teams
  FOR EACH ROW EXECUTE FUNCTION hagane_team_authz_notify();

-- As in 00011, with a team's roles reaching the members of the teams below.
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

-- +goose Down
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
DROP TRIGGER teams_authz ON teams;
CREATE TRIGGER teams_authz AFTER UPDATE OF deleted_at, idp_group_id, org_id ON teams
  FOR EACH ROW EXECUTE FUNCTION hagane_team_authz_notify();
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_teams_guard() RETURNS trigger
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
DROP TRIGGER teams_nest ON teams;
DROP FUNCTION hagane_teams_nest();
ALTER TABLE teams DROP COLUMN parent_id;
