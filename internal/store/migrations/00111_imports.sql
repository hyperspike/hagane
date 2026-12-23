-- +goose Up
-- Importing repos from other forges (docs/design/importers.md, M1).

-- A repo being imported is closed: only those who may run imports in its
-- org can see it, and nobody can write to it but Hagane itself. gitdb's ref
-- changes up to import_generation are the import's, and are no push.
ALTER TABLE repos ADD COLUMN importing boolean NOT NULL DEFAULT false;
ALTER TABLE repos ADD COLUMN import_generation bigint;

-- What p may do on repos is worked out in one place for one repo (00001,
-- 00078) and another for many (00079), and all else follows from them: the
-- API, row security, search and git. So this is where a repo is closed.
-- Visibility gives nothing on it...
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_visibility_repo_perms(p uuid, rid uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT hagane_role_perms(array_agg(rl.id))
  FROM repos r
  LEFT JOIN principals pr ON pr.id = p AND pr.deleted_at IS NULL
  JOIN roles rl ON rl.enterprise_id IS NULL AND rl.level = 'repo' AND rl.name = 'read'
  WHERE r.id = rid AND NOT r.importing
    AND (r.visibility = 'public'
      OR (r.visibility = 'limited' AND pr.id IS NOT NULL)
      OR (r.visibility = 'internal' AND pr.enterprise_id = r.enterprise_id))
$$;

CREATE OR REPLACE FUNCTION hagane_visibility_repos_perms(p uuid, rids uuid[]) RETURNS TABLE (repo_id uuid, perms text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH live AS (SELECT id, enterprise_id FROM principals WHERE id = p AND deleted_at IS NULL),
  readp AS (SELECT hagane_role_perms(array_agg(id)) AS perms FROM roles
            WHERE enterprise_id IS NULL AND level = 'repo' AND name = 'read')
  SELECT r.id,
         CASE WHEN NOT r.importing AND (r.visibility = 'public'
                OR (r.visibility = 'limited' AND live.id IS NOT NULL)
                OR (r.visibility = 'internal' AND live.enterprise_id = r.enterprise_id))
              THEN (SELECT readp.perms FROM readp) ELSE '{}'::text[] END
  FROM repos r LEFT JOIN live ON true
  WHERE rids IS NULL OR r.id = ANY(rids)
$$;
-- +goose StatementEnd

-- ...and what is granted gives, to those who may run the org's imports,
-- reading, and nothing to anyone else. An agent gets what it and its human
-- both may.
-- +goose StatementBegin
CREATE FUNCTION hagane_importing_perms(p uuid, rid uuid, perms text[]) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT CASE
      WHEN 'org.imports.write' = ANY(hagane_principal_org_perms(p, r.org_id))
      THEN hagane_intersect(perms, ARRAY['repo.metadata.read', 'repo.contents.read', 'repo.properties.read',
        'repo.issues.read', 'repo.issues.confidential.read', 'repo.pulls.read'])
      ELSE '{}'::text[] END
    FROM repos r WHERE r.id = rid AND r.importing), perms)
$$;

CREATE OR REPLACE FUNCTION hagane_principal_repo_perms(p uuid, rid uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN pr.kind = 'agent'
    THEN hagane_importing_perms(p, rid, hagane_intersect(hagane_own_repo_perms(p, rid), hagane_own_repo_perms(pr.on_behalf_of, rid)))
    ELSE hagane_importing_perms(p, rid, hagane_own_repo_perms(p, rid)) END
  FROM (SELECT NULL) AS one LEFT JOIN principals pr ON pr.id = p
$$;

CREATE OR REPLACE FUNCTION hagane_principal_repos_perms(p uuid, rids uuid[]) RETURNS TABLE (repo_id uuid, perms text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH pr AS (SELECT kind, on_behalf_of FROM principals WHERE id = p),
  own AS (SELECT * FROM hagane_own_repos_perms(p, rids)),
  human AS (SELECT * FROM hagane_own_repos_perms((SELECT on_behalf_of FROM pr), rids)
            WHERE (SELECT kind FROM pr) = 'agent'),
  held AS (
    SELECT own.repo_id,
           CASE WHEN (SELECT kind FROM pr) = 'agent' THEN hagane_intersect(own.perms, coalesce(human.perms, '{}'))
                ELSE own.perms END AS perms
    FROM own LEFT JOIN human ON human.repo_id = own.repo_id
  )
  SELECT held.repo_id, CASE WHEN r.importing THEN hagane_importing_perms(p, r.id, held.perms) ELSE held.perms END
  FROM held JOIN repos r ON r.id = held.repo_id
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_importing_perms(uuid, uuid, text[]) FROM PUBLIC;

-- gitdb is told when a repo opens or closes.
CREATE TRIGGER repos_importing_authz AFTER UPDATE OF importing ON repos
  FOR EACH ROW EXECUTE FUNCTION hagane_authz_notify();

-- Whether gitdb's repo grid is being imported: what allows OP_IMPORT, and
-- excuses its history from required_signatures.
-- +goose StatementBegin
CREATE FUNCTION hagane_gitdb_importing(grid bigint) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM repos WHERE gitdb_id = grid AND importing AND deleted_at IS NULL)
$$;

-- 00044's, passing over what an import fetched. The consumer may be behind
-- when an import finishes, so the generation it ended at counts too.
CREATE OR REPLACE FUNCTION hagane_push_begin(rid uuid, gid bigint, gen bigint, now_at timestamptz)
RETURNS TABLE (id uuid, enterprise_id uuid, org_id uuid, gitdb_id bigint, full_name text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r repos;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO r FROM repos x WHERE x.deleted_at IS NULL AND (x.id = rid OR (rid IS NULL AND x.gitdb_id = gid));
  IF NOT FOUND THEN RETURN; END IF;
  INSERT INTO ref_events_seen (repo_id, generation, at) VALUES (r.id, gen, now_at) ON CONFLICT DO NOTHING;
  IF NOT FOUND THEN RETURN; END IF;
  IF r.importing OR gen <= r.import_generation THEN RETURN; END IF;
  RETURN QUERY SELECT r.id, r.enterprise_id, r.org_id, r.gitdb_id, o.login || '/' || r.name FROM orgs o WHERE o.id = r.org_id;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_gitdb_importing(bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_gitdb_importing(bigint) TO hagane_app;

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_push_begin(rid uuid, gid bigint, gen bigint, now_at timestamptz)
RETURNS TABLE (id uuid, enterprise_id uuid, org_id uuid, gitdb_id bigint, full_name text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r repos;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO r FROM repos x WHERE x.deleted_at IS NULL AND (x.id = rid OR (rid IS NULL AND x.gitdb_id = gid));
  IF NOT FOUND THEN RETURN; END IF;
  INSERT INTO ref_events_seen (repo_id, generation, at) VALUES (r.id, gen, now_at) ON CONFLICT DO NOTHING;
  IF NOT FOUND THEN RETURN; END IF;
  RETURN QUERY SELECT r.id, r.enterprise_id, r.org_id, r.gitdb_id, o.login || '/' || r.name FROM orgs o WHERE o.id = r.org_id;
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_gitdb_importing(bigint);
DROP TRIGGER repos_importing_authz ON repos;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_principal_repos_perms(p uuid, rids uuid[]) RETURNS TABLE (repo_id uuid, perms text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH pr AS (SELECT kind, on_behalf_of FROM principals WHERE id = p),
  own AS (SELECT * FROM hagane_own_repos_perms(p, rids)),
  human AS (SELECT * FROM hagane_own_repos_perms((SELECT on_behalf_of FROM pr), rids)
            WHERE (SELECT kind FROM pr) = 'agent')
  SELECT own.repo_id,
         CASE WHEN (SELECT kind FROM pr) = 'agent' THEN hagane_intersect(own.perms, coalesce(human.perms, '{}'))
              ELSE own.perms END
  FROM own LEFT JOIN human ON human.repo_id = own.repo_id
$$;

CREATE OR REPLACE FUNCTION hagane_principal_repo_perms(p uuid, rid uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN pr.kind = 'agent'
    THEN hagane_intersect(hagane_own_repo_perms(p, rid), hagane_own_repo_perms(pr.on_behalf_of, rid))
    ELSE hagane_own_repo_perms(p, rid) END
  FROM (SELECT NULL) AS one LEFT JOIN principals pr ON pr.id = p
$$;
-- +goose StatementEnd
DROP FUNCTION hagane_importing_perms(uuid, uuid, text[]);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_visibility_repos_perms(p uuid, rids uuid[]) RETURNS TABLE (repo_id uuid, perms text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH live AS (SELECT id, enterprise_id FROM principals WHERE id = p AND deleted_at IS NULL),
  readp AS (SELECT hagane_role_perms(array_agg(id)) AS perms FROM roles
            WHERE enterprise_id IS NULL AND level = 'repo' AND name = 'read')
  SELECT r.id,
         CASE WHEN r.visibility = 'public'
                OR (r.visibility = 'limited' AND live.id IS NOT NULL)
                OR (r.visibility = 'internal' AND live.enterprise_id = r.enterprise_id)
              THEN (SELECT readp.perms FROM readp) ELSE '{}'::text[] END
  FROM repos r LEFT JOIN live ON true
  WHERE rids IS NULL OR r.id = ANY(rids)
$$;

CREATE OR REPLACE FUNCTION hagane_visibility_repo_perms(p uuid, rid uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT hagane_role_perms(array_agg(rl.id))
  FROM repos r
  LEFT JOIN principals pr ON pr.id = p AND pr.deleted_at IS NULL
  JOIN roles rl ON rl.enterprise_id IS NULL AND rl.level = 'repo' AND rl.name = 'read'
  WHERE r.id = rid
    AND (r.visibility = 'public'
      OR (r.visibility = 'limited' AND pr.id IS NOT NULL)
      OR (r.visibility = 'internal' AND pr.enterprise_id = r.enterprise_id))
$$;
-- +goose StatementEnd
ALTER TABLE repos DROP COLUMN import_generation;
ALTER TABLE repos DROP COLUMN importing;
