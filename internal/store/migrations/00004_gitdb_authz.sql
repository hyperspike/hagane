-- +goose Up
-- gitdb asks Hagane's AuthzProvider who may do what, naming principals and
-- repos by gitdb's ids. Hagane records a principal's gitdb id when it syncs
-- the user into gitdb.
ALTER TABLE principals ADD COLUMN gitdb_id bigint;
CREATE UNIQUE INDEX principals_gitdb_id ON principals (gitdb_id);

-- hagane_gitdb_check is a decision's inputs, by gitdb's ids: whether the
-- principal is known (gp 0 is anonymous, always known), its kind, the repo's
-- default branch, and the principal's permissions on the live repo (NULL
-- when there is no such live repo). Credential narrowing is gitdb's: its
-- credentials and Hagane-issued tokens carry their own scope.
-- +goose StatementBegin
CREATE FUNCTION hagane_gitdb_check(gp bigint, grid bigint,
  OUT known boolean, OUT kind text, OUT default_branch text, OUT perms text[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  p uuid;
  rid uuid;
BEGIN
  known := gp = 0;
  IF gp <> 0 THEN
    SELECT pr.id, pr.kind INTO p, kind FROM principals pr WHERE pr.gitdb_id = gp AND pr.deleted_at IS NULL;
    known := FOUND;
  END IF;
  SELECT r.id, r.default_branch INTO rid, default_branch FROM repos r WHERE r.gitdb_id = grid AND r.deleted_at IS NULL;
  IF known AND rid IS NOT NULL THEN
    perms := coalesce(hagane_principal_repo_perms(p, rid), '{}');
  END IF;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_gitdb_check(bigint, bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_gitdb_check(bigint, bigint) TO hagane_app;

-- A change to who may do what tells gitdb at once (AuthzProvider Watch),
-- through NOTIFY hagane_authz: {"principals": [gitdb ids], "repos": [gitdb
-- ids]} or {"all": true}. Ids gitdb doesn't know (NULL) are left out.
-- +goose StatementBegin
CREATE FUNCTION hagane_authz_notify() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  rows record;
  ps bigint[];
  rs bigint[];
BEGIN
  CASE TG_TABLE_NAME
  WHEN 'org_members', 'repo_grants' THEN
    SELECT array_agg(DISTINCT pr.gitdb_id) INTO ps FROM principals pr
    WHERE pr.gitdb_id IS NOT NULL AND (pr.id IN (OLD.principal_id, NEW.principal_id)
      OR pr.on_behalf_of IN (OLD.principal_id, NEW.principal_id));
  WHEN 'principals' THEN
    SELECT array_agg(DISTINCT pr.gitdb_id) INTO ps FROM principals pr
    WHERE pr.gitdb_id IS NOT NULL AND (pr.id IN (OLD.id, NEW.id) OR pr.on_behalf_of IN (OLD.id, NEW.id));
    IF OLD.gitdb_id IS NOT NULL AND NOT OLD.gitdb_id = ANY(coalesce(ps, '{}')) THEN ps := array_append(ps, OLD.gitdb_id); END IF;
  WHEN 'repos' THEN
    rs := ARRAY(SELECT DISTINCT x FROM unnest(ARRAY[OLD.gitdb_id, NEW.gitdb_id]) AS x WHERE x IS NOT NULL);
  ELSE
    PERFORM pg_notify('hagane_authz', '{"all":true}');
    RETURN NULL;
  END CASE;
  IF cardinality(ps) > 0 OR cardinality(rs) > 0 THEN
    PERFORM pg_notify('hagane_authz', json_build_object('principals', coalesce(ps, '{}'), 'repos', coalesce(rs, '{}'))::text);
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd

CREATE TRIGGER org_members_authz AFTER INSERT OR UPDATE OR DELETE ON org_members
  FOR EACH ROW EXECUTE FUNCTION hagane_authz_notify();
CREATE TRIGGER repo_grants_authz AFTER INSERT OR UPDATE OR DELETE ON repo_grants
  FOR EACH ROW EXECUTE FUNCTION hagane_authz_notify();
CREATE TRIGGER principals_authz AFTER UPDATE OF deleted_at, enterprise_id, kind, on_behalf_of, gitdb_id ON principals
  FOR EACH ROW EXECUTE FUNCTION hagane_authz_notify();
CREATE TRIGGER repos_authz AFTER UPDATE OF visibility, deleted_at, org_id, enterprise_id, default_branch, gitdb_id ON repos
  FOR EACH ROW EXECUTE FUNCTION hagane_authz_notify();
CREATE TRIGGER roles_authz AFTER INSERT OR UPDATE OR DELETE ON roles
  FOR EACH STATEMENT EXECUTE FUNCTION hagane_authz_notify();
CREATE TRIGGER role_permissions_authz AFTER INSERT OR UPDATE OR DELETE ON role_permissions
  FOR EACH STATEMENT EXECUTE FUNCTION hagane_authz_notify();

-- +goose Down
DROP TRIGGER role_permissions_authz ON role_permissions;
DROP TRIGGER roles_authz ON roles;
DROP TRIGGER repos_authz ON repos;
DROP TRIGGER principals_authz ON principals;
DROP TRIGGER repo_grants_authz ON repo_grants;
DROP TRIGGER org_members_authz ON org_members;
DROP FUNCTION hagane_authz_notify();
DROP FUNCTION hagane_gitdb_check(bigint, bigint);
DROP INDEX principals_gitdb_id;
ALTER TABLE principals DROP COLUMN gitdb_id;
