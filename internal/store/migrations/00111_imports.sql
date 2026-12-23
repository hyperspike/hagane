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

-- Connections: a source account Hagane may read, the enterprise's. The
-- secret, an App's private key or a token, is sealed (00031), and leaves
-- the table only by the two functions that need it.
CREATE TABLE import_connections (
  id            uuid PRIMARY KEY,
  enterprise_id uuid NOT NULL REFERENCES enterprises ON DELETE CASCADE,
  name          text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
  kind          text NOT NULL CHECK (kind IN ('github')),
  host          text NOT NULL CHECK (host ~ '^https?://[^/]+$' AND length(host) <= 300),
  auth          text NOT NULL CHECK (auth IN ('app', 'token')),
  account       text NOT NULL DEFAULT '', -- who it acts as, as the source says
  app_id        bigint,
  app_url       text NOT NULL DEFAULT '',
  secret        text NOT NULL CHECK (starts_with(secret, 'hgs1:')),
  created_by    uuid REFERENCES principals ON DELETE SET NULL,
  created_at    timestamptz NOT NULL,
  updated_at    timestamptz NOT NULL,
  expires_at    timestamptz,
  checked_at    timestamptz NOT NULL,
  check_error   text NOT NULL DEFAULT '',
  last_used_at  timestamptz,
  CHECK ((auth = 'app') = (app_id IS NOT NULL))
);
CREATE UNIQUE INDEX import_connections_name ON import_connections (enterprise_id, lower(name));

-- The orgs that may import through one.
CREATE TABLE import_connection_orgs (
  connection_id uuid NOT NULL REFERENCES import_connections ON DELETE CASCADE,
  org_id        uuid NOT NULL REFERENCES orgs ON DELETE CASCADE,
  PRIMARY KEY (connection_id, org_id)
);
CREATE INDEX import_connection_orgs_org ON import_connection_orgs (org_id);

-- Apps being registered on GitHub: who began it, in which session, and
-- the hash of the state GitHub sends their browser back with.
CREATE TABLE import_app_flows (
  state_hash    bytea PRIMARY KEY,
  enterprise_id uuid NOT NULL REFERENCES enterprises ON DELETE CASCADE,
  principal_id  uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  credential_id uuid NOT NULL REFERENCES credentials ON DELETE CASCADE,
  name          text NOT NULL,
  host          text NOT NULL,
  expires_at    timestamptz NOT NULL
);

CREATE TABLE imports (
  id            uuid PRIMARY KEY,
  enterprise_id uuid NOT NULL REFERENCES enterprises ON DELETE CASCADE,
  org_id        uuid NOT NULL REFERENCES orgs ON DELETE CASCADE,
  connection_id uuid REFERENCES import_connections ON DELETE SET NULL,
  kind          text NOT NULL,
  host          text NOT NULL,
  accept_missing_lfs boolean NOT NULL DEFAULT false,
  created_by    uuid REFERENCES principals ON DELETE SET NULL,
  created_at    timestamptz NOT NULL,
  started_at    timestamptz,
  finished_at   timestamptz,
  cancelled_at  timestamptz
);
CREATE INDEX imports_org ON imports (org_id, created_at DESC, id DESC);
CREATE INDEX imports_connection ON imports (connection_id) WHERE finished_at IS NULL AND cancelled_at IS NULL;

-- One repo of an import, and the work queue. A worker holds a row by its
-- lease, a new uuid with each claim: what a worker that lost its lease
-- writes changes nothing.
CREATE TABLE import_repos (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  import_id     uuid NOT NULL REFERENCES imports ON DELETE CASCADE,
  position      int NOT NULL,
  source        text NOT NULL, -- owner/name there
  name          text NOT NULL,
  visibility    text NOT NULL CHECK (visibility IN ('public', 'limited', 'internal', 'private')),
  state         text NOT NULL DEFAULT 'planning' CHECK (state IN ('planning', 'planned', 'importing', 'imported', 'failed', 'finished', 'cancelled')),
  phase         text NOT NULL DEFAULT 'repo' CHECK (phase IN ('repo', 'git', 'scan')),
  description   text NOT NULL DEFAULT '',
  default_branch text NOT NULL DEFAULT '',
  topics        text[] NOT NULL DEFAULT '{}',
  archived      boolean NOT NULL DEFAULT false,
  has_lfs       boolean NOT NULL DEFAULT false,
  plan          jsonb NOT NULL DEFAULT '[]',
  report        jsonb NOT NULL DEFAULT '{}',
  repo_id       uuid REFERENCES repos ON DELETE SET NULL,
  generation    bigint NOT NULL DEFAULT 0, -- gitdb's, after the last fetch
  attempts      int NOT NULL DEFAULT 0,
  last_error    text NOT NULL DEFAULT '',
  not_before    timestamptz NOT NULL,
  lease         uuid,
  leased_until  timestamptz,
  -- The name of a credential for gitdb that may be in the secret store: set
  -- before it is written, and cleared once it is gone. Each lease has its
  -- own, so no worker removes another's.
  credential    text NOT NULL DEFAULT '',
  updated_at    timestamptz NOT NULL
);
CREATE UNIQUE INDEX import_repos_position ON import_repos (import_id, position);
CREATE INDEX import_repos_repo ON import_repos (repo_id) WHERE repo_id IS NOT NULL;
CREATE INDEX import_repos_due ON import_repos (not_before) WHERE state IN ('planning', 'importing') OR credential <> '';

-- No policies: only the functions below read or write these.
ALTER TABLE import_connections ENABLE ROW LEVEL SECURITY;
ALTER TABLE import_connection_orgs ENABLE ROW LEVEL SECURITY;
ALTER TABLE import_app_flows ENABLE ROW LEVEL SECURITY;
ALTER TABLE imports ENABLE ROW LEVEL SECURITY;
ALTER TABLE import_repos ENABLE ROW LEVEL SECURITY;

-- +goose StatementBegin
-- Whether the caller holds perm in org oid of their own enterprise.
CREATE FUNCTION hagane_import_org(oid uuid, perm text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM orgs WHERE id = oid AND enterprise_id = hagane_current_enterprise() AND deleted_at IS NULL)
    AND coalesce(perm = ANY(hagane_principal_org_perms(hagane_current_principal(), oid)), false)
$$;

-- Connections, for the enterprise's owners. Never the secret.
CREATE FUNCTION hagane_import_connections(eid uuid, cid uuid)
RETURNS TABLE (id uuid, name text, kind text, host text, auth text, account text, app_id bigint, app_url text, orgs text[],
  created_at timestamptz, expires_at timestamptz, checked_at timestamptz, check_error text, last_used_at timestamptz, in_use boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.id, c.name, c.kind, c.host, c.auth, c.account, c.app_id, c.app_url,
    ARRAY(SELECT o.login FROM import_connection_orgs x JOIN orgs o ON o.id = x.org_id AND o.deleted_at IS NULL
          WHERE x.connection_id = c.id ORDER BY o.login),
    c.created_at, c.expires_at, c.checked_at, c.check_error, c.last_used_at,
    EXISTS (SELECT 1 FROM imports i WHERE i.connection_id = c.id AND i.finished_at IS NULL AND i.cancelled_at IS NULL)
  FROM import_connections c
  WHERE c.enterprise_id = eid AND (cid IS NULL OR c.id = cid) AND hagane_idp_admin(eid, 'enterprise.imports.read')
  ORDER BY lower(c.name)
$$;

-- Gives a connection to exactly these orgs; the login of one that isn't
-- the enterprise's, or ''.
CREATE FUNCTION hagane_import_connection_grant(eid uuid, cid uuid, logins text[]) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE bad text;
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.imports.write')
     OR NOT EXISTS (SELECT 1 FROM import_connections WHERE id = cid AND enterprise_id = eid) THEN
    RAISE EXCEPTION 'not the caller''s connection' USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT l INTO bad FROM unnest(logins) l WHERE NOT EXISTS (SELECT 1 FROM orgs o
    WHERE lower(o.login) = lower(l) AND o.enterprise_id = eid AND o.deleted_at IS NULL AND o.personal_principal_id IS NULL) LIMIT 1;
  IF bad IS NOT NULL THEN RETURN bad; END IF;
  DELETE FROM import_connection_orgs WHERE connection_id = cid;
  INSERT INTO import_connection_orgs (connection_id, org_id)
  SELECT cid, o.id FROM orgs o WHERE o.enterprise_id = eid AND o.deleted_at IS NULL
    AND lower(o.login) = ANY(SELECT lower(l) FROM unnest(logins) l);
  RETURN '';
END $$;

CREATE FUNCTION hagane_create_import_connection(eid uuid, cid uuid, name_ text, kind_ text, host_ text, auth_ text,
  account_ text, app bigint, app_url_ text, sealed text, expires timestamptz, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.imports.write') THEN
    RAISE EXCEPTION 'not an owner' USING ERRCODE = 'insufficient_privilege';
  END IF;
  INSERT INTO import_connections (id, enterprise_id, name, kind, host, auth, account, app_id, app_url, secret,
    created_by, created_at, updated_at, expires_at, checked_at)
  VALUES (cid, eid, name_, kind_, host_, auth_, account_, app, app_url_, sealed, hagane_current_principal(), now_at, now_at, expires, now_at);
END $$;

-- NULL leaves a value as it is; a new secret comes with what it was found
-- to be.
CREATE FUNCTION hagane_update_import_connection(eid uuid, cid uuid, name_ text, sealed text, account_ text,
  expires timestamptz, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.imports.write') THEN
    RAISE EXCEPTION 'not an owner' USING ERRCODE = 'insufficient_privilege';
  END IF;
  UPDATE import_connections SET name = coalesce(name_, name), secret = coalesce(sealed, secret), updated_at = now_at,
    account = CASE WHEN sealed IS NULL THEN account ELSE account_ END,
    expires_at = CASE WHEN sealed IS NULL THEN expires_at ELSE expires END,
    checked_at = CASE WHEN sealed IS NULL THEN checked_at ELSE now_at END,
    check_error = CASE WHEN sealed IS NULL THEN check_error ELSE '' END
  WHERE id = cid AND enterprise_id = eid;
END $$;

-- Deletes one no import is using; whether it did.
CREATE FUNCTION hagane_delete_import_connection(eid uuid, cid uuid) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.imports.write') THEN
    RAISE EXCEPTION 'not an owner' USING ERRCODE = 'insufficient_privilege';
  END IF;
  -- Before looking, so that an import can't begin meanwhile (createImport
  -- locks it too).
  PERFORM 1 FROM import_connections WHERE id = cid AND enterprise_id = eid FOR UPDATE;
  DELETE FROM import_connections c WHERE c.id = cid AND c.enterprise_id = eid
    AND NOT EXISTS (SELECT 1 FROM imports i WHERE i.connection_id = c.id AND i.finished_at IS NULL AND i.cancelled_at IS NULL)
    AND NOT EXISTS (SELECT 1 FROM import_repos r JOIN imports i ON i.id = r.import_id WHERE i.connection_id = c.id AND r.credential <> '');
  RETURN FOUND;
END $$;

-- What a connection signs in with, still sealed: for its enterprise's
-- owners, or for who may import into an org (oid) it was given to.
CREATE FUNCTION hagane_import_connection_use(cid uuid, oid uuid)
RETURNS TABLE (kind text, host text, auth text, app_id bigint, secret text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.kind, c.host, c.auth, coalesce(c.app_id, 0), c.secret FROM import_connections c
  WHERE c.id = cid AND c.enterprise_id = hagane_current_enterprise()
    AND CASE WHEN oid IS NULL THEN hagane_idp_admin(c.enterprise_id, 'enterprise.imports.write')
      ELSE hagane_import_org(oid, 'org.imports.write')
        AND EXISTS (SELECT 1 FROM import_connection_orgs x WHERE x.connection_id = c.id AND x.org_id = oid) END
$$;

CREATE FUNCTION hagane_import_connection_checked(cid uuid, account_ text, expires timestamptz, err text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  -- An owner's test, or the worker's daily one.
  UPDATE import_connections SET checked_at = now_at, check_error = left(err, 1000),
    account = CASE WHEN err = '' THEN account_ ELSE account END, expires_at = CASE WHEN err = '' THEN expires ELSE expires_at END
  WHERE id = cid AND (hagane_current_principal() IS NULL OR hagane_idp_admin(enterprise_id, 'enterprise.imports.write'));
END $$;

CREATE FUNCTION hagane_import_app_begin(eid uuid, hash bytea, name_ text, host_ text, expires timestamptz, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.imports.write') THEN
    RAISE EXCEPTION 'not an owner' USING ERRCODE = 'insufficient_privilege';
  END IF;
  DELETE FROM import_app_flows WHERE expires_at < now_at;
  INSERT INTO import_app_flows (state_hash, enterprise_id, principal_id, credential_id, name, host, expires_at)
  VALUES (hash, eid, hagane_current_principal(), hagane_current_credential(), name_, host_, expires);
END $$;

-- Takes a flow, once, for the session that began it.
CREATE FUNCTION hagane_import_app_take(eid uuid, hash bytea, now_at timestamptz) RETURNS TABLE (name text, host text)
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  DELETE FROM import_app_flows f WHERE f.state_hash = hash AND f.enterprise_id = eid AND f.expires_at >= now_at
    AND f.principal_id = hagane_current_principal() AND f.credential_id = hagane_current_credential()
    AND hagane_idp_admin(eid, 'enterprise.imports.write')
  RETURNING f.name, f.host
$$;

CREATE FUNCTION hagane_org_import_connections(oid uuid)
RETURNS TABLE (id uuid, name text, kind text, host text, account text, problem text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.id, c.name, c.kind, c.host, c.account, c.check_error FROM import_connections c
  JOIN import_connection_orgs x ON x.connection_id = c.id AND x.org_id = oid
  WHERE hagane_import_org(oid, 'org.imports.read') ORDER BY lower(c.name)
$$;

-- An import's state follows from its repos'.
CREATE FUNCTION hagane_import_state(i imports) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN i.cancelled_at IS NOT NULL THEN 'cancelled' WHEN i.finished_at IS NOT NULL THEN 'finished'
    WHEN bool_or(r.state = 'planning') THEN 'planning' WHEN i.started_at IS NULL THEN 'planned'
    WHEN bool_or(r.state = 'importing') THEN 'importing' ELSE 'imported' END
  FROM import_repos r WHERE r.import_id = i.id
$$;

-- repos: [{source, name, visibility}]. NULL when the org may not use the
-- connection.
CREATE FUNCTION hagane_create_import(iid uuid, oid uuid, cid uuid, repos_ jsonb, now_at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_import_org(oid, 'org.imports.write') THEN
    RAISE EXCEPTION 'may not import into the org' USING ERRCODE = 'insufficient_privilege';
  END IF;
  PERFORM 1 FROM import_connections c JOIN import_connection_orgs x ON x.connection_id = c.id AND x.org_id = oid
    WHERE c.id = cid AND c.enterprise_id = hagane_current_enterprise() FOR SHARE OF c;
  IF NOT FOUND THEN RETURN NULL; END IF;
  INSERT INTO imports (id, enterprise_id, org_id, connection_id, kind, host, created_by, created_at)
  SELECT iid, c.enterprise_id, oid, c.id, c.kind, c.host, hagane_current_principal(), now_at FROM import_connections c WHERE c.id = cid;
  INSERT INTO import_repos (import_id, position, source, name, visibility, not_before, updated_at)
  SELECT iid, r.n, r.v->>'source', r.v->>'name', r.v->>'visibility', now_at, now_at
  FROM jsonb_array_elements(repos_) WITH ORDINALITY AS r(v, n);
  RETURN iid;
END $$;

CREATE FUNCTION hagane_imports(oid uuid, iid uuid, before_at timestamptz, before_id uuid, lim int)
RETURNS TABLE (id uuid, connection_id uuid, connection text, kind text, host text, state text, accept_missing_lfs boolean,
  created_by uuid, created_at timestamptz, started_at timestamptz, finished_at timestamptz, cancelled_at timestamptz,
  repos int, done int, failed int)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT i.id, i.connection_id, coalesce(c.name, ''), i.kind, i.host, hagane_import_state(i), i.accept_missing_lfs, i.created_by, i.created_at,
    i.started_at, i.finished_at, i.cancelled_at, n.repos, n.done, n.failed
  FROM imports i LEFT JOIN import_connections c ON c.id = i.connection_id
  CROSS JOIN LATERAL (SELECT count(*)::int AS repos, (count(*) FILTER (WHERE r.state IN ('imported', 'finished')))::int AS done,
    (count(*) FILTER (WHERE r.state = 'failed'))::int AS failed FROM import_repos r WHERE r.import_id = i.id) n
  WHERE i.org_id = oid AND (iid IS NULL OR i.id = iid) AND hagane_import_org(oid, 'org.imports.read')
    AND (before_at IS NULL OR (i.created_at, i.id) < (before_at, before_id))
  ORDER BY i.created_at DESC, i.id DESC LIMIT lim
$$;

CREATE FUNCTION hagane_import_repos(oid uuid, iid uuid)
RETURNS TABLE (id uuid, source text, name text, visibility text, state text, phase text, description text, default_branch text,
  has_lfs boolean, plan jsonb, report jsonb, repo_id uuid, gitdb_id bigint, generation bigint, last_error text, not_before timestamptz, updated_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT r.id, r.source, r.name, r.visibility, r.state, r.phase, r.description, r.default_branch, r.has_lfs, r.plan, r.report,
    r.repo_id, coalesce(p.gitdb_id, 0), r.generation, r.last_error, r.not_before, r.updated_at
  FROM import_repos r JOIN imports i ON i.id = r.import_id LEFT JOIN repos p ON p.id = r.repo_id
  WHERE i.org_id = oid AND i.id = iid AND hagane_import_org(oid, 'org.imports.read') ORDER BY r.position
$$;

-- Locks an import the caller may change, and is its state; NULL if there
-- is none.
CREATE FUNCTION hagane_import_lock(oid uuid, iid uuid) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i imports;
BEGIN
  IF NOT hagane_import_org(oid, 'org.imports.write') THEN
    RAISE EXCEPTION 'may not import into the org' USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT * INTO i FROM imports x WHERE x.id = iid AND x.org_id = oid FOR UPDATE;
  IF NOT FOUND THEN RETURN NULL; END IF;
  PERFORM 1 FROM import_repos r WHERE r.import_id = iid ORDER BY r.position FOR UPDATE;
  RETURN hagane_import_state(i);
END $$;

-- Changes an import that hasn't started. A repo renamed or shown to others
-- is planned again.
CREATE FUNCTION hagane_update_import(oid uuid, iid uuid, lfs boolean, repos_ jsonb, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF coalesce(hagane_import_lock(oid, iid), '') NOT IN ('planning', 'planned') THEN
    RAISE EXCEPTION 'the import has started' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  UPDATE imports SET accept_missing_lfs = coalesce(lfs, accept_missing_lfs) WHERE id = iid;
  UPDATE import_repos r SET name = coalesce(v->>'name', r.name), visibility = coalesce(v->>'visibility', r.visibility),
    state = 'planning', not_before = now_at, attempts = 0, last_error = '', lease = NULL, leased_until = NULL, updated_at = now_at
  FROM jsonb_array_elements(repos_) v
  WHERE r.import_id = iid AND r.id = (v->>'id')::uuid
    AND (coalesce(v->>'name', r.name), coalesce(v->>'visibility', r.visibility)) <> (r.name, r.visibility);
END $$;

-- Queues work: what is planned or failed, or with again (a sync) what has
-- arrived. How many.
CREATE FUNCTION hagane_import_go(oid uuid, iid uuid, again boolean, now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int;
BEGIN
  IF coalesce(hagane_import_lock(oid, iid), 'cancelled') IN ('planning', 'finished', 'cancelled') THEN
    RAISE EXCEPTION 'the import can''t run now' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  UPDATE imports SET started_at = coalesce(started_at, now_at) WHERE id = iid;
  UPDATE import_repos SET phase = CASE WHEN state = 'imported' THEN 'git' ELSE phase END, state = 'importing',
    attempts = 0, last_error = '', not_before = now_at, lease = NULL, leased_until = NULL, updated_at = now_at
  WHERE import_id = iid AND (state IN ('planned', 'failed') OR (again AND state = 'imported'));
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n;
END $$;

-- Opens a repo that has arrived: gitdb's changes up to now were the
-- import's, and the default branch's graph is built, as no push will say to.
CREATE FUNCTION hagane_import_open(oid uuid, iid uuid, irid uuid, tip text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos;
BEGIN
  IF hagane_import_lock(oid, iid) IS DISTINCT FROM 'imported' THEN
    RAISE EXCEPTION 'the import isn''t ready' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  SELECT * INTO r FROM import_repos x WHERE x.id = irid AND x.import_id = iid AND x.state = 'imported';
  IF NOT FOUND THEN
    RAISE EXCEPTION 'the repo hasn''t arrived' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  UPDATE repos SET importing = false, import_generation = r.generation, archived = r.archived, updated_at = now_at, version = version + 1
  WHERE id = r.repo_id AND importing AND deleted_at IS NULL;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'the repo isn''t being imported' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  UPDATE import_repos SET state = 'finished', updated_at = now_at WHERE id = irid;
  UPDATE imports i SET finished_at = now_at
  WHERE i.id = iid AND NOT EXISTS (SELECT 1 FROM import_repos x WHERE x.import_id = iid AND x.state <> 'finished');
  IF tip <> '' THEN
    INSERT INTO graph_builds (repo_id, branch, commit_id, queued_at, not_before)
    SELECT p.id, p.default_branch, tip, now_at, now_at FROM repos p WHERE p.id = r.repo_id
    ON CONFLICT (repo_id, branch) DO UPDATE SET commit_id = excluded.commit_id, not_before = excluded.not_before;
  END IF;
END $$;

-- Cancels what hasn't finished, and soft-deletes the repos it made, which
-- are returned for gitdb to rename. A credential left in the secret store
-- is the worker's to remove.
CREATE FUNCTION hagane_import_cancel(oid uuid, iid uuid, now_at timestamptz) RETURNS TABLE (repo_id uuid, gitdb_id bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF coalesce(hagane_import_lock(oid, iid), 'cancelled') IN ('finished', 'cancelled') THEN
    RAISE EXCEPTION 'the import is over' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  UPDATE imports SET cancelled_at = now_at WHERE id = iid;
  RETURN QUERY UPDATE repos p SET deleted_at = now_at, version = p.version + 1
    FROM import_repos r WHERE r.import_id = iid AND r.state <> 'finished' AND p.id = r.repo_id AND p.importing AND p.deleted_at IS NULL
    RETURNING p.id, coalesce(p.gitdb_id, 0);
  UPDATE import_repos r SET state = 'cancelled', lease = NULL, leased_until = NULL, not_before = now_at, updated_at = now_at
  WHERE r.import_id = iid AND r.state <> 'finished';
END $$;

-- The worker's. Takes the work due first, with what it needs to do it.
CREATE FUNCTION hagane_import_claim(now_at timestamptz, lasts interval)
RETURNS TABLE (id uuid, lease uuid, import_id uuid, org_id uuid, org text, gitdb_org text, connection_id uuid, host text, auth text,
  app_id bigint, secret text, granted boolean, source text, name text, visibility text, state text, phase text, description text,
  default_branch text, topics text[], accept_missing_lfs boolean, repo_id uuid, gitdb_id bigint, generation bigint,
  attempts int, credential text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY WITH due AS (
    SELECT r.id FROM import_repos r JOIN imports i ON i.id = r.import_id JOIN orgs o ON o.id = i.org_id
    WHERE (r.credential <> '' OR (r.state IN ('planning', 'importing') AND o.deleted_at IS NULL))
      AND r.not_before <= now_at AND (r.leased_until IS NULL OR r.leased_until < now_at)
    ORDER BY r.not_before LIMIT 1 FOR UPDATE OF r SKIP LOCKED
  ), mine AS (
    UPDATE import_repos r SET lease = gen_random_uuid(), leased_until = now_at + lasts, attempts = r.attempts + 1, updated_at = now_at
    FROM due WHERE r.id = due.id RETURNING r.*
  ), used AS (
    UPDATE import_connections c SET last_used_at = now_at FROM mine JOIN imports i ON i.id = mine.import_id WHERE c.id = i.connection_id
  )
  SELECT m.id, m.lease, i.id, o.id, o.login, o.gitdb_org, i.connection_id, i.host, coalesce(c.auth, ''), coalesce(c.app_id, 0),
    coalesce(c.secret, ''), EXISTS (SELECT 1 FROM import_connection_orgs x WHERE x.connection_id = c.id AND x.org_id = o.id),
    m.source, m.name, m.visibility, m.state, m.phase, m.description, m.default_branch, m.topics, i.accept_missing_lfs,
    m.repo_id, coalesce(p.gitdb_id, 0), m.generation, m.attempts, m.credential
  FROM mine m JOIN imports i ON i.id = m.import_id JOIN orgs o ON o.id = i.org_id
  LEFT JOIN import_connections c ON c.id = i.connection_id LEFT JOIN repos p ON p.id = m.repo_id;
END $$;

-- Whether the worker still holds the row, and holds it for longer.
CREATE FUNCTION hagane_import_renew(irid uuid, held uuid, until_ timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE import_repos SET leased_until = until_ WHERE id = irid AND lease = held;
  RETURN FOUND;
END $$;

CREATE FUNCTION hagane_import_planned(irid uuid, held uuid, description_ text, default_branch_ text, topics_ text[],
  archived_ boolean, lfs boolean, plan_ jsonb, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE import_repos SET state = 'planned', description = description_, default_branch = default_branch_, topics = topics_,
    archived = archived_, has_lfs = lfs, plan = plan_, attempts = 0, last_error = '', lease = NULL, leased_until = NULL, updated_at = now_at
  WHERE id = irid AND lease = held AND state = 'planning';
  RETURN FOUND;
END $$;

-- Whether a live repo of the org has the name.
CREATE FUNCTION hagane_import_name_taken(oid uuid, name_ text) RETURNS boolean
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN EXISTS (SELECT 1 FROM repos WHERE org_id = oid AND lower(name) = lower(name_) AND deleted_at IS NULL);
END $$;

-- Makes the repo, closed, and the row gitdb's id once it has one.
CREATE FUNCTION hagane_import_make_repo(irid uuid, held uuid, now_at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos; rid uuid := gen_random_uuid();
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO r FROM import_repos WHERE id = irid AND lease = held AND state = 'importing' FOR UPDATE;
  IF NOT FOUND THEN RETURN NULL; END IF;
  IF r.repo_id IS NOT NULL THEN RETURN r.repo_id; END IF;
  INSERT INTO repos (id, enterprise_id, org_id, name, description, visibility, default_branch, object_format, topics, created_at, updated_at, importing)
  SELECT rid, i.enterprise_id, i.org_id, r.name, r.description, r.visibility, r.default_branch, 'sha1', r.topics, now_at, now_at, true
  FROM imports i WHERE i.id = r.import_id;
  UPDATE import_repos SET repo_id = rid, updated_at = now_at WHERE id = irid;
  RETURN rid;
END $$;

CREATE FUNCTION hagane_import_made(irid uuid, held uuid, gid bigint) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE repos p SET gitdb_id = gid FROM import_repos r
  WHERE r.id = irid AND r.lease = held AND p.id = r.repo_id AND p.importing AND (p.gitdb_id IS NULL OR p.gitdb_id = gid);
  RETURN FOUND;
END $$;

CREATE FUNCTION hagane_import_credential(irid uuid, held uuid, was text, name_ text) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  -- One is named only under the lease. That one is gone, anyone may say.
  UPDATE import_repos SET credential = name_ WHERE id = irid AND credential = was AND (lease = held OR name_ = '');
  RETURN FOUND;
END $$;

-- Moves to a phase, still holding the row. branch is the source's default
-- now, or '' for no change: it may be renamed while an import is open.
CREATE FUNCTION hagane_import_phase(irid uuid, held uuid, phase_ text, gen bigint, branch text, report_ jsonb, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE repos p SET default_branch = branch FROM import_repos r
  WHERE r.id = irid AND r.lease = held AND r.state = 'importing' AND p.id = r.repo_id AND p.importing AND branch <> '';
  UPDATE import_repos SET default_branch = coalesce(nullif(branch, ''), default_branch), phase = phase_, generation = greatest(generation, gen), report = report || report_, attempts = 1,
    last_error = '', updated_at = now_at
  WHERE id = irid AND lease = held AND state = 'importing';
  RETURN FOUND;
END $$;

CREATE FUNCTION hagane_import_arrived(irid uuid, held uuid, report_ jsonb, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE import_repos SET state = 'imported', report = report || report_, attempts = 0, last_error = '', lease = NULL,
    leased_until = NULL, updated_at = now_at
  WHERE id = irid AND lease = held AND state = 'importing';
  RETURN FOUND;
END $$;

-- Lets the row go: to be tried again at again_at, and counted as an attempt
-- or not, or failed for good (NULL).
CREATE FUNCTION hagane_import_release(irid uuid, held uuid, err text, again_at timestamptz, counts boolean, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  -- One that is over keeps why: only removing its credential went on.
  UPDATE import_repos SET last_error = CASE WHEN state IN ('planning', 'importing') THEN left(err, 1000) ELSE last_error END, lease = NULL, leased_until = NULL, updated_at = now_at,
    not_before = coalesce(again_at, now_at), attempts = CASE WHEN counts THEN attempts ELSE attempts - 1 END,
    state = CASE WHEN again_at IS NOT NULL OR state NOT IN ('planning', 'importing') THEN state
                 WHEN state = 'planning' THEN 'planned' ELSE 'failed' END,
    -- A plan that couldn't be made is a plan that can't start.
    plan = CASE WHEN again_at IS NULL AND state = 'planning'
                THEN jsonb_build_array(jsonb_build_object('level', 'error', 'code', 'unreadable', 'message', left(err, 1000))) ELSE plan END
  WHERE id = irid AND lease = held;
END $$;

-- A connection not checked for a day, marked so that others pass it over.
CREATE FUNCTION hagane_import_connection_due(now_at timestamptz)
RETURNS TABLE (id uuid, kind text, host text, auth text, app_id bigint, secret text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY UPDATE import_connections c SET checked_at = now_at
  FROM (SELECT x.id FROM import_connections x WHERE x.checked_at < now_at - interval '1 day' ORDER BY x.checked_at LIMIT 1 FOR UPDATE SKIP LOCKED) d
  WHERE c.id = d.id RETURNING c.id, c.kind, c.host, c.auth, coalesce(c.app_id, 0), c.secret;
END $$;
-- +goose StatementEnd

-- An import that is finished is activity (00082). No such event exists yet,
-- so the indexes that use this still hold every row they should.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_activity_type(t text) RETURNS boolean
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
  SELECT t IN ('issue.opened', 'issue.closed', 'issue.reopened', 'issue_comment.created',
    'pull.opened', 'pull.closed', 'pull.reopened', 'pull.merged', 'pull.ready_for_review', 'pull_review.submitted',
    'push.created', 'push.updated', 'push.deleted',
    'repo.created', 'repo.forked', 'repo.imported', 'repo.renamed', 'repo.transferred', 'repo.visibility_changed', 'repo.archived', 'repo.unarchived',
    'member.added', 'member.removed', 'member.role_changed', 'team_member.added', 'team_member.removed',
    'release.published')
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_import_org(uuid, text) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_import_connections(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_connections(uuid, uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_connection_grant(uuid, uuid, text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_connection_grant(uuid, uuid, text[]) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_create_import_connection(uuid, uuid, text, text, text, text, text, bigint, text, text, timestamptz, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_create_import_connection(uuid, uuid, text, text, text, text, text, bigint, text, text, timestamptz, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_update_import_connection(uuid, uuid, text, text, text, timestamptz, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_update_import_connection(uuid, uuid, text, text, text, timestamptz, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_delete_import_connection(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_delete_import_connection(uuid, uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_connection_use(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_connection_use(uuid, uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_connection_checked(uuid, text, timestamptz, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_connection_checked(uuid, text, timestamptz, text, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_app_begin(uuid, bytea, text, text, timestamptz, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_app_begin(uuid, bytea, text, text, timestamptz, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_app_take(uuid, bytea, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_app_take(uuid, bytea, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_connections(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_connections(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_state(imports) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_create_import(uuid, uuid, uuid, jsonb, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_create_import(uuid, uuid, uuid, jsonb, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_imports(uuid, uuid, timestamptz, uuid, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_imports(uuid, uuid, timestamptz, uuid, int) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_repos(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_repos(uuid, uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_lock(uuid, uuid) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_update_import(uuid, uuid, boolean, jsonb, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_update_import(uuid, uuid, boolean, jsonb, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_go(uuid, uuid, boolean, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_go(uuid, uuid, boolean, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_open(uuid, uuid, uuid, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_open(uuid, uuid, uuid, text, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_cancel(uuid, uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_cancel(uuid, uuid, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_claim(timestamptz, interval) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_claim(timestamptz, interval) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_renew(uuid, uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_renew(uuid, uuid, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_planned(uuid, uuid, text, text, text[], boolean, boolean, jsonb, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_planned(uuid, uuid, text, text, text[], boolean, boolean, jsonb, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_name_taken(uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_name_taken(uuid, text) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_make_repo(uuid, uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_make_repo(uuid, uuid, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_made(uuid, uuid, bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_made(uuid, uuid, bigint) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_credential(uuid, uuid, text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_credential(uuid, uuid, text, text) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_phase(uuid, uuid, text, bigint, text, jsonb, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_phase(uuid, uuid, text, bigint, text, jsonb, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_arrived(uuid, uuid, jsonb, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_arrived(uuid, uuid, jsonb, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_release(uuid, uuid, text, timestamptz, boolean, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_release(uuid, uuid, text, timestamptz, boolean, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_connection_due(timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_connection_due(timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_import_connection_due(timestamptz);
DROP FUNCTION hagane_import_release(uuid, uuid, text, timestamptz, boolean, timestamptz);
DROP FUNCTION hagane_import_arrived(uuid, uuid, jsonb, timestamptz);
DROP FUNCTION hagane_import_phase(uuid, uuid, text, bigint, text, jsonb, timestamptz);
DROP FUNCTION hagane_import_credential(uuid, uuid, text, text);
DROP FUNCTION hagane_import_made(uuid, uuid, bigint);
DROP FUNCTION hagane_import_make_repo(uuid, uuid, timestamptz);
DROP FUNCTION hagane_import_name_taken(uuid, text);
DROP FUNCTION hagane_import_planned(uuid, uuid, text, text, text[], boolean, boolean, jsonb, timestamptz);
DROP FUNCTION hagane_import_renew(uuid, uuid, timestamptz);
DROP FUNCTION hagane_import_claim(timestamptz, interval);
DROP FUNCTION hagane_import_cancel(uuid, uuid, timestamptz);
DROP FUNCTION hagane_import_open(uuid, uuid, uuid, text, timestamptz);
DROP FUNCTION hagane_import_go(uuid, uuid, boolean, timestamptz);
DROP FUNCTION hagane_update_import(uuid, uuid, boolean, jsonb, timestamptz);
DROP FUNCTION hagane_import_lock(uuid, uuid);
DROP FUNCTION hagane_import_repos(uuid, uuid);
DROP FUNCTION hagane_imports(uuid, uuid, timestamptz, uuid, int);
DROP FUNCTION hagane_create_import(uuid, uuid, uuid, jsonb, timestamptz);
DROP FUNCTION hagane_import_state(imports);
DROP FUNCTION hagane_org_import_connections(uuid);
DROP FUNCTION hagane_import_app_take(uuid, bytea, timestamptz);
DROP FUNCTION hagane_import_app_begin(uuid, bytea, text, text, timestamptz, timestamptz);
DROP FUNCTION hagane_import_connection_checked(uuid, text, timestamptz, text, timestamptz);
DROP FUNCTION hagane_import_connection_use(uuid, uuid);
DROP FUNCTION hagane_delete_import_connection(uuid, uuid);
DROP FUNCTION hagane_update_import_connection(uuid, uuid, text, text, text, timestamptz, timestamptz);
DROP FUNCTION hagane_create_import_connection(uuid, uuid, text, text, text, text, text, bigint, text, text, timestamptz, timestamptz);
DROP FUNCTION hagane_import_connection_grant(uuid, uuid, text[]);
DROP FUNCTION hagane_import_connections(uuid, uuid);
DROP FUNCTION hagane_import_org(uuid, text);
DROP TABLE import_repos;
DROP TABLE imports;
DROP TABLE import_app_flows;
DROP TABLE import_connection_orgs;
DROP TABLE import_connections;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_activity_type(t text) RETURNS boolean
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
  SELECT t IN ('issue.opened', 'issue.closed', 'issue.reopened', 'issue_comment.created',
    'pull.opened', 'pull.closed', 'pull.reopened', 'pull.merged', 'pull.ready_for_review', 'pull_review.submitted',
    'push.created', 'push.updated', 'push.deleted',
    'repo.created', 'repo.forked', 'repo.renamed', 'repo.transferred', 'repo.visibility_changed', 'repo.archived', 'repo.unarchived',
    'member.added', 'member.removed', 'member.role_changed', 'team_member.added', 'team_member.removed',
    'release.published')
$$;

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
