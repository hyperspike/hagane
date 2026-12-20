-- +goose Up
-- Users, bots, agents and orgs share one namespace, as in Forgejo and in
-- gitdb, where every user also has a personal org: "acme" can't be both a
-- user and an org. Each claims its lowercase login here, through triggers,
-- so the primary key enforces it whichever table is written.
CREATE TABLE namespaces (
  name     text PRIMARY KEY,
  kind     text NOT NULL CHECK (kind IN ('principal', 'org')),
  owner_id uuid NOT NULL
);
INSERT INTO namespaces (name, kind, owner_id) SELECT lower(login), 'principal', id FROM principals;
INSERT INTO namespaces (name, kind, owner_id) SELECT lower(login), 'org', id FROM orgs;

-- +goose StatementBegin
CREATE FUNCTION hagane_claim_namespace() RETURNS trigger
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

CREATE TRIGGER principals_namespace BEFORE INSERT OR UPDATE OF login ON principals
  FOR EACH ROW EXECUTE FUNCTION hagane_claim_namespace();
CREATE TRIGGER orgs_namespace BEFORE INSERT OR UPDATE OF login ON orgs
  FOR EACH ROW EXECUTE FUNCTION hagane_claim_namespace();

ALTER TABLE namespaces ENABLE ROW LEVEL SECURITY;
CREATE POLICY namespaces_read ON namespaces FOR SELECT TO hagane_app USING (true);
GRANT SELECT ON namespaces TO hagane_app;

-- +goose Down
DROP TRIGGER orgs_namespace ON orgs;
DROP TRIGGER principals_namespace ON principals;
DROP FUNCTION hagane_claim_namespace();
DROP TABLE namespaces;
