-- A job's token reads other repos (#24, docs/design/s4-actions.md §5.1).
--
-- A job's token (credentials.task_id) holds its own repo, as before. It
-- reads another repo, and never writes one, when that repo is public, or
-- is in the job's org and has opted in (actions_access = 'organization'),
-- then within the job's own permissions. An untrusted fork pull request's
-- run reads public repos only; an agent's run reads another repo only
-- where actions_access_agents is on, and none that hides files from
-- agents. Until now a job's token read, through the API, whatever the
-- Actions bot saw by visibility (public, limited, and its enterprise's
-- internal repos) and, over git, nothing but its own repo: both now
-- follow these rules. Every read of another repo is audited
-- (actions.repo.read), by hagane_actions_cross_read.

-- +goose Up
-- +goose StatementBegin
ALTER TABLE repos
  ADD COLUMN actions_access text NOT NULL DEFAULT 'none' CONSTRAINT repos_actions_access_check CHECK (actions_access IN ('none', 'organization')),
  ADD COLUMN actions_access_agents boolean NOT NULL DEFAULT false;

-- What each job's token reads of repos other than its own: the repo
-- role read's permissions for a public repo, those within the job's own
-- (cperms) for an opted-in repo of its org, none otherwise. Only while
-- the task runs.
CREATE FUNCTION hagane_job_cross_repos_perms(task bigint, cperms text[], rids uuid[]) RETURNS TABLE(repo_id uuid, perms text[])
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
  WITH src AS (
    SELECT t.repo_id, s.org_id, w.trust
    FROM job_tasks t JOIN workflow_jobs j ON j.id = t.job_id JOIN workflow_runs w ON w.id = j.run_id JOIN repos s ON s.id = t.repo_id
    WHERE t.id = task AND t.status = 'running'
  ),
  readp AS (SELECT hagane_role_perms(array_agg(id)) AS perms FROM roles
            WHERE enterprise_id IS NULL AND level = 'repo' AND name = 'read')
  SELECT r.id,
    CASE WHEN src.repo_id IS NULL OR r.id = src.repo_id OR r.deleted_at IS NOT NULL OR r.importing THEN '{}'::text[]
         WHEN src.trust = 'agent' AND NOT r.actions_access_agents THEN '{}'::text[]
         WHEN src.trust = 'agent' AND EXISTS (SELECT 1 FROM hagane_agent_hidden_of(r.id) h
                                              WHERE cardinality(h.org_patterns) + cardinality(h.repo_patterns) > 0) THEN '{}'::text[]
         WHEN r.visibility = 'public' THEN (SELECT readp.perms FROM readp)
         WHEN src.trust <> 'untrusted' AND r.org_id = src.org_id AND r.actions_access = 'organization'
           THEN hagane_intersect((SELECT readp.perms FROM readp), coalesce(cperms, '{}'))
         ELSE '{}'::text[] END
  FROM repos r LEFT JOIN src ON true
  WHERE rids IS NULL OR r.id = ANY(rids)
$$;

CREATE FUNCTION hagane_job_cross_perms(task bigint, cperms text[], rid uuid) RETURNS text[]
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
  SELECT coalesce((SELECT x.perms FROM hagane_job_cross_repos_perms(task, cperms, ARRAY[rid]) x), '{}')
$$;

CREATE OR REPLACE FUNCTION hagane_effective_repo_perms(p uuid, c uuid, rid uuid) RETURNS text[]
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
DECLARE
  perms text[];
  cred credentials;
BEGIN
  IF c IS NULL THEN
    perms := hagane_principal_repo_perms(p, rid);
    IF 'repo.issues.confidential.read' = ANY(perms) AND EXISTS (SELECT 1 FROM principals x WHERE x.id = p AND x.kind = 'agent') THEN
      perms := array_remove(perms, 'repo.issues.confidential.read');
    END IF;
    RETURN perms;
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND AND NOT hagane_window_credential(c) THEN
    RETURN '{}';
  END IF;
  IF cred.task_id IS NOT NULL THEN
    -- Another repo: what hagane_job_cross_repos_perms lets the job read.
    IF NOT rid = ANY(cred.repo_ids) THEN
      RETURN hagane_job_cross_perms(cred.task_id, cred.permissions, rid);
    END IF;
    perms := coalesce(hagane_visibility_repo_perms(p, rid), '{}');
    IF EXISTS (SELECT 1 FROM job_tasks t WHERE t.id = cred.task_id AND t.status = 'running') THEN
      perms := ARRAY(SELECT DISTINCT unnest(perms || cred.permissions) ORDER BY 1);
    END IF;
    RETURN perms;
  END IF;
  perms := hagane_principal_repo_perms(p, rid);
  IF cred.repo_ids IS NOT NULL AND NOT rid = ANY(cred.repo_ids) THEN
    perms := hagane_visibility_repo_perms(p, rid);
  END IF;
  IF NOT hagane_sso_satisfied(p, c, (SELECT org_id FROM repos WHERE id = rid)) THEN
    perms := hagane_intersect(perms, coalesce(hagane_visibility_repo_perms(p, rid), '{}'));
  END IF;
  IF cred.permissions IS NOT NULL THEN
    perms := hagane_intersect(perms, cred.permissions);
  ELSIF 'repo.issues.confidential.read' = ANY(perms) AND EXISTS (SELECT 1 FROM principals x WHERE x.id = p AND x.kind = 'agent') THEN
    perms := array_remove(perms, 'repo.issues.confidential.read');
  END IF;
  RETURN perms;
END $$;

CREATE OR REPLACE FUNCTION hagane_effective_repos_perms(p uuid, c uuid, rids uuid[]) RETURNS TABLE(repo_id uuid, perms text[])
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
#variable_conflict use_column
DECLARE
  cred credentials;
  running boolean;
  agent boolean := EXISTS (SELECT 1 FROM principals x WHERE x.id = p AND x.kind = 'agent');
BEGIN
  IF c IS NULL THEN
    RETURN QUERY SELECT x.repo_id, CASE WHEN agent THEN array_remove(x.perms, 'repo.issues.confidential.read') ELSE x.perms END
      FROM hagane_principal_repos_perms(p, rids) x;
    RETURN;
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND THEN
    RETURN QUERY SELECT r.id, '{}'::text[] FROM repos r WHERE rids IS NULL OR r.id = ANY(rids);
    RETURN;
  END IF;
  IF cred.task_id IS NOT NULL THEN
    running := EXISTS (SELECT 1 FROM job_tasks t WHERE t.id = cred.task_id AND t.status = 'running');
    RETURN QUERY SELECT v.repo_id,
      CASE WHEN NOT v.repo_id = ANY(cred.repo_ids) THEN x.perms
           WHEN running THEN ARRAY(SELECT DISTINCT unnest(v.perms || cred.permissions) ORDER BY 1) ELSE v.perms END
      FROM hagane_visibility_repos_perms(p, rids) v
      JOIN hagane_job_cross_repos_perms(cred.task_id, cred.permissions, rids) x ON x.repo_id = v.repo_id;
    RETURN;
  END IF;
  RETURN QUERY
  WITH pp AS (SELECT * FROM hagane_principal_repos_perms(p, rids)),
  vis AS (SELECT * FROM hagane_visibility_repos_perms(p, rids)),
  rs AS (SELECT r.id, r.org_id FROM repos r WHERE rids IS NULL OR r.id = ANY(rids)),
  sso AS (SELECT o.org_id, hagane_sso_satisfied(p, c, o.org_id) AS ok FROM (SELECT DISTINCT org_id FROM rs) o),
  narrowed AS (
    SELECT pp.repo_id,
           CASE WHEN cred.repo_ids IS NOT NULL AND NOT pp.repo_id = ANY(cred.repo_ids) THEN vis.perms ELSE pp.perms END AS perms,
           vis.perms AS vperms, rs.org_id
    FROM pp JOIN vis ON vis.repo_id = pp.repo_id JOIN rs ON rs.id = pp.repo_id
  ),
  sso_capped AS (
    SELECT n.repo_id, CASE WHEN s.ok IS FALSE THEN hagane_intersect(n.perms, n.vperms) ELSE n.perms END AS perms
    FROM narrowed n LEFT JOIN sso s ON s.org_id = n.org_id
  )
  SELECT s.repo_id, CASE WHEN cred.permissions IS NOT NULL THEN hagane_intersect(s.perms, cred.permissions)
    WHEN agent THEN array_remove(s.perms, 'repo.issues.confidential.read') ELSE s.perms END
  FROM sso_capped s;
END $$;

CREATE OR REPLACE FUNCTION hagane_gitdb_check(gp bigint, grid bigint, OUT known boolean, OUT kind text, OUT default_branch text, OUT perms text[])
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
DECLARE
  p uuid;
  rid uuid;
  oid uuid;
BEGIN
  known := gp = 0;
  IF gp <> 0 THEN
    SELECT pr.id, pr.kind INTO p, kind FROM principals pr WHERE pr.gitdb_id = gp AND pr.deleted_at IS NULL;
    known := FOUND;
  END IF;
  SELECT r.id, r.default_branch, r.org_id INTO rid, default_branch, oid FROM repos r WHERE r.gitdb_id = grid AND r.deleted_at IS NULL;
  IF known AND rid IS NOT NULL AND EXISTS (SELECT 1 FROM enterprises e WHERE e.actions_bot = p) THEN
    -- Its running tasks' repos, and what they may read of others
    -- (hagane_job_cross_repos_perms): each git token Hagane signs for it
    -- holds one repo, and another's only to read.
    perms := ARRAY(SELECT DISTINCT x FROM credentials c JOIN job_tasks t ON t.id = c.task_id AND t.status = 'running',
                     unnest(CASE WHEN rid = ANY(c.repo_ids) THEN c.permissions
                                 ELSE hagane_job_cross_perms(c.task_id, c.permissions, rid) END) x
                   WHERE c.principal_id = p AND c.revoked_at IS NULL ORDER BY 1);
    RETURN;
  END IF;
  IF known AND rid IS NOT NULL THEN
    perms := coalesce(hagane_principal_repo_perms(p, rid), '{}');
    IF NOT hagane_sso_satisfied(p, NULL, oid) THEN
      perms := hagane_intersect(perms, coalesce(hagane_visibility_repo_perms(p, rid), '{}'));
    END IF;
  END IF;
END $$;

-- gitdb asks again when the setting changes.
CREATE TRIGGER repos_actions_access_authz AFTER UPDATE OF actions_access, actions_access_agents ON repos
  FOR EACH ROW EXECUTE FUNCTION hagane_authz_notify();

-- A job's token on another repo's git URL: the repo, when the token may
-- read it, and what it may do there. hagane_actions_git is the token's
-- own repo.
CREATE FUNCTION hagane_actions_git_cross(secret bytea, owner text, repo_name text, now_at timestamptz)
    RETURNS TABLE(credential_id uuid, repo_id uuid, repo_gitdb bigint, perms text[])
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
  SELECT c.id, r.id, coalesce(r.gitdb_id, 0), hagane_job_cross_perms(c.task_id, c.permissions, r.id)
  FROM credentials c
  JOIN job_tasks t ON t.id = c.task_id AND t.status = 'running'
  JOIN orgs o ON lower(o.login) = lower(owner) AND o.deleted_at IS NULL
  JOIN repos r ON r.org_id = o.id AND lower(r.name) = lower(repo_name) AND r.deleted_at IS NULL
  WHERE c.secret_hash = secret AND c.revoked_at IS NULL AND c.expires_at > now_at AND NOT r.id = ANY(c.repo_ids)
$$;

-- Records a job token's read of another repo in that repo's enterprise's
-- audit log, for its org's owners: false, recording nothing, when the
-- token may not read it. via is git or api; operation the git service or
-- the API operation.
CREATE FUNCTION hagane_actions_cross_read(cred uuid, rid uuid, via text, operation_ text, source_ip_ text, user_agent_ text, at timestamptz)
    RETURNS boolean
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
DECLARE c credentials; t job_tasks; j workflow_jobs; w workflow_runs; r repos; s repos; so orgs; b principals;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO c FROM credentials x WHERE x.id = cred AND x.task_id IS NOT NULL;
  IF NOT FOUND OR rid = ANY(c.repo_ids) OR cardinality(hagane_job_cross_perms(c.task_id, c.permissions, rid)) = 0 THEN
    RETURN false;
  END IF;
  SELECT * INTO t FROM job_tasks x WHERE x.id = c.task_id;
  SELECT * INTO j FROM workflow_jobs x WHERE x.id = t.job_id;
  SELECT * INTO w FROM workflow_runs x WHERE x.id = j.run_id;
  SELECT * INTO r FROM repos x WHERE x.id = rid;
  SELECT * INTO s FROM repos x WHERE x.id = t.repo_id;
  SELECT * INTO so FROM orgs x WHERE x.id = s.org_id;
  SELECT * INTO b FROM principals x WHERE x.id = c.principal_id;
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, credential_id, resource,
    source_ip, user_agent, detail)
  VALUES (r.enterprise_id, r.org_id, at, 'actions.repo.read', operation_, b.id, b.login, b.kind, c.id, 'repo:' || rid,
    coalesce(source_ip_, ''), coalesce(user_agent_, ''),
    jsonb_build_object('via', via, 'source', so.login || '/' || s.name, 'source_repo_id', s.id, 'run_id', w.id, 'job', j.job_key,
      'job_id', j.id, 'attempt', t.attempt, 'task_id', t.id, 'trust', w.trust,
      'access', CASE WHEN r.visibility = 'public' THEN 'public' ELSE r.actions_access END));
  RETURN true;
END $$;

-- The setting, for one who may read the repo's Actions.
CREATE FUNCTION hagane_actions_access(repo uuid) RETURNS TABLE(access_level text, agents boolean)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
  SELECT r.actions_access, r.actions_access_agents FROM repos r
  WHERE r.id = repo AND r.deleted_at IS NULL AND 'repo.actions.read' = ANY(hagane_request_repo_perms(repo))
$$;

-- Sets it, for one with repo.settings.write; agents NULL keeps it.
-- Returns '' or the problem: forbidden, or level.
CREATE FUNCTION hagane_set_actions_access(repo uuid, level text, agents boolean) RETURNS text
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM repos r WHERE r.id = repo AND r.deleted_at IS NULL)
     OR NOT 'repo.settings.write' = ANY(hagane_request_repo_perms(repo)) THEN
    RETURN 'forbidden';
  END IF;
  IF level IS NULL OR level NOT IN ('none', 'organization') THEN
    RETURN 'level';
  END IF;
  UPDATE repos SET actions_access = level, actions_access_agents = coalesce(agents, actions_access_agents) WHERE id = repo;
  RETURN '';
END $$;

CREATE OR REPLACE FUNCTION hagane_export_repo(rid uuid) RETURNS jsonb
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN (SELECT jsonb_build_object('name', r.name, 'description', r.description, 'visibility', r.visibility,
    'default_branch', r.default_branch, 'object_format', r.object_format, 'archived', r.archived, 'template', r.is_template,
    'topics', to_jsonb(r.topics), 'properties', r.properties, 'created_at', r.created_at,
    'fork_of', (SELECT o.login || '/' || f.name FROM repos f JOIN orgs o ON o.id = f.org_id WHERE f.id = r.fork_of),
    'wiki_enabled', r.wiki_enabled, 'actions_access', r.actions_access, 'actions_access_agents', r.actions_access_agents,
    'last_number', coalesce((SELECT n.last FROM issue_numbers n WHERE n.repo_id = r.id), 0),
    'grants', coalesce((SELECT jsonb_agg(jsonb_build_object('login', p.login, 'role', rl.name) ORDER BY lower(p.login))
      FROM repo_grants g JOIN principals p ON p.id = g.principal_id JOIN roles rl ON rl.id = g.role_id
      WHERE g.repo_id = r.id AND p.purged_at IS NULL), '[]'))
  FROM repos r WHERE r.id = rid);
END $$;

CREATE OR REPLACE FUNCTION hagane_org_import_repo_settings(iid uuid, rid uuid, j jsonb) RETURNS void
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE repos r SET wiki_enabled = coalesce((j->>'wiki_enabled')::boolean, true),
    actions_access = coalesce(j->>'actions_access', 'none'),
    actions_access_agents = coalesce((j->>'actions_access_agents')::boolean, false)
  FROM org_import_repos x
  WHERE x.import_id = iid AND x.repo_id = r.id AND r.id = rid AND r.importing;
END $$;

REVOKE ALL ON FUNCTION hagane_job_cross_repos_perms(bigint, text[], uuid[]) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_job_cross_perms(bigint, text[], uuid) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_actions_git_cross(bytea, text, text, timestamptz) FROM PUBLIC;
GRANT ALL ON FUNCTION hagane_actions_git_cross(bytea, text, text, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_actions_cross_read(uuid, uuid, text, text, text, text, timestamptz) FROM PUBLIC;
GRANT ALL ON FUNCTION hagane_actions_cross_read(uuid, uuid, text, text, text, text, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_actions_access(uuid) FROM PUBLIC;
GRANT ALL ON FUNCTION hagane_actions_access(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_set_actions_access(uuid, text, boolean) FROM PUBLIC;
GRANT ALL ON FUNCTION hagane_set_actions_access(uuid, text, boolean) TO hagane_app;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TRIGGER IF EXISTS repos_actions_access_authz ON repos;
CREATE OR REPLACE FUNCTION hagane_gitdb_check(gp bigint, grid bigint, OUT known boolean, OUT kind text, OUT default_branch text, OUT perms text[])
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
DECLARE
  p uuid;
  rid uuid;
  oid uuid;
BEGIN
  known := gp = 0;
  IF gp <> 0 THEN
    SELECT pr.id, pr.kind INTO p, kind FROM principals pr WHERE pr.gitdb_id = gp AND pr.deleted_at IS NULL;
    known := FOUND;
  END IF;
  SELECT r.id, r.default_branch, r.org_id INTO rid, default_branch, oid FROM repos r WHERE r.gitdb_id = grid AND r.deleted_at IS NULL;
  IF known AND rid IS NOT NULL AND EXISTS (SELECT 1 FROM enterprises e WHERE e.actions_bot = p) THEN
    perms := ARRAY(SELECT DISTINCT x FROM credentials c JOIN job_tasks t ON t.id = c.task_id AND t.status = 'running',
                     unnest(c.permissions) x
                   WHERE c.principal_id = p AND c.revoked_at IS NULL AND rid = ANY(c.repo_ids) ORDER BY 1);
    RETURN;
  END IF;
  IF known AND rid IS NOT NULL THEN
    perms := coalesce(hagane_principal_repo_perms(p, rid), '{}');
    IF NOT hagane_sso_satisfied(p, NULL, oid) THEN
      perms := hagane_intersect(perms, coalesce(hagane_visibility_repo_perms(p, rid), '{}'));
    END IF;
  END IF;
END $$;

CREATE OR REPLACE FUNCTION hagane_effective_repo_perms(p uuid, c uuid, rid uuid) RETURNS text[]
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
DECLARE
  perms text[];
  cred credentials;
BEGIN
  IF c IS NULL THEN
    perms := hagane_principal_repo_perms(p, rid);
    IF 'repo.issues.confidential.read' = ANY(perms) AND EXISTS (SELECT 1 FROM principals x WHERE x.id = p AND x.kind = 'agent') THEN
      perms := array_remove(perms, 'repo.issues.confidential.read');
    END IF;
    RETURN perms;
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND AND NOT hagane_window_credential(c) THEN
    RETURN '{}';
  END IF;
  IF cred.task_id IS NOT NULL THEN
    perms := coalesce(hagane_visibility_repo_perms(p, rid), '{}');
    IF rid = ANY(cred.repo_ids) AND EXISTS (SELECT 1 FROM job_tasks t WHERE t.id = cred.task_id AND t.status = 'running') THEN
      perms := ARRAY(SELECT DISTINCT unnest(perms || cred.permissions) ORDER BY 1);
    END IF;
    RETURN perms;
  END IF;
  perms := hagane_principal_repo_perms(p, rid);
  IF cred.repo_ids IS NOT NULL AND NOT rid = ANY(cred.repo_ids) THEN
    perms := hagane_visibility_repo_perms(p, rid);
  END IF;
  IF NOT hagane_sso_satisfied(p, c, (SELECT org_id FROM repos WHERE id = rid)) THEN
    perms := hagane_intersect(perms, coalesce(hagane_visibility_repo_perms(p, rid), '{}'));
  END IF;
  IF cred.permissions IS NOT NULL THEN
    perms := hagane_intersect(perms, cred.permissions);
  ELSIF 'repo.issues.confidential.read' = ANY(perms) AND EXISTS (SELECT 1 FROM principals x WHERE x.id = p AND x.kind = 'agent') THEN
    perms := array_remove(perms, 'repo.issues.confidential.read');
  END IF;
  RETURN perms;
END $$;

CREATE OR REPLACE FUNCTION hagane_effective_repos_perms(p uuid, c uuid, rids uuid[]) RETURNS TABLE(repo_id uuid, perms text[])
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
#variable_conflict use_column
DECLARE
  cred credentials;
  running boolean;
  agent boolean := EXISTS (SELECT 1 FROM principals x WHERE x.id = p AND x.kind = 'agent');
BEGIN
  IF c IS NULL THEN
    RETURN QUERY SELECT x.repo_id, CASE WHEN agent THEN array_remove(x.perms, 'repo.issues.confidential.read') ELSE x.perms END
      FROM hagane_principal_repos_perms(p, rids) x;
    RETURN;
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND THEN
    RETURN QUERY SELECT r.id, '{}'::text[] FROM repos r WHERE rids IS NULL OR r.id = ANY(rids);
    RETURN;
  END IF;
  IF cred.task_id IS NOT NULL THEN
    running := EXISTS (SELECT 1 FROM job_tasks t WHERE t.id = cred.task_id AND t.status = 'running');
    RETURN QUERY SELECT v.repo_id,
      CASE WHEN v.repo_id = ANY(cred.repo_ids) AND running
           THEN ARRAY(SELECT DISTINCT unnest(v.perms || cred.permissions) ORDER BY 1) ELSE v.perms END
      FROM hagane_visibility_repos_perms(p, rids) v;
    RETURN;
  END IF;
  RETURN QUERY
  WITH pp AS (SELECT * FROM hagane_principal_repos_perms(p, rids)),
  vis AS (SELECT * FROM hagane_visibility_repos_perms(p, rids)),
  rs AS (SELECT r.id, r.org_id FROM repos r WHERE rids IS NULL OR r.id = ANY(rids)),
  sso AS (SELECT o.org_id, hagane_sso_satisfied(p, c, o.org_id) AS ok FROM (SELECT DISTINCT org_id FROM rs) o),
  narrowed AS (
    SELECT pp.repo_id,
           CASE WHEN cred.repo_ids IS NOT NULL AND NOT pp.repo_id = ANY(cred.repo_ids) THEN vis.perms ELSE pp.perms END AS perms,
           vis.perms AS vperms, rs.org_id
    FROM pp JOIN vis ON vis.repo_id = pp.repo_id JOIN rs ON rs.id = pp.repo_id
  ),
  sso_capped AS (
    SELECT n.repo_id, CASE WHEN s.ok IS FALSE THEN hagane_intersect(n.perms, n.vperms) ELSE n.perms END AS perms
    FROM narrowed n LEFT JOIN sso s ON s.org_id = n.org_id
  )
  SELECT s.repo_id, CASE WHEN cred.permissions IS NOT NULL THEN hagane_intersect(s.perms, cred.permissions)
    WHEN agent THEN array_remove(s.perms, 'repo.issues.confidential.read') ELSE s.perms END
  FROM sso_capped s;
END $$;

CREATE OR REPLACE FUNCTION hagane_export_repo(rid uuid) RETURNS jsonb
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN (SELECT jsonb_build_object('name', r.name, 'description', r.description, 'visibility', r.visibility,
    'default_branch', r.default_branch, 'object_format', r.object_format, 'archived', r.archived, 'template', r.is_template,
    'topics', to_jsonb(r.topics), 'properties', r.properties, 'created_at', r.created_at,
    'fork_of', (SELECT o.login || '/' || f.name FROM repos f JOIN orgs o ON o.id = f.org_id WHERE f.id = r.fork_of),
    'wiki_enabled', r.wiki_enabled,
    'last_number', coalesce((SELECT n.last FROM issue_numbers n WHERE n.repo_id = r.id), 0),
    'grants', coalesce((SELECT jsonb_agg(jsonb_build_object('login', p.login, 'role', rl.name) ORDER BY lower(p.login))
      FROM repo_grants g JOIN principals p ON p.id = g.principal_id JOIN roles rl ON rl.id = g.role_id
      WHERE g.repo_id = r.id AND p.purged_at IS NULL), '[]'))
  FROM repos r WHERE r.id = rid);
END $$;

CREATE OR REPLACE FUNCTION hagane_org_import_repo_settings(iid uuid, rid uuid, j jsonb) RETURNS void
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE repos r SET wiki_enabled = coalesce((j->>'wiki_enabled')::boolean, true) FROM org_import_repos x
  WHERE x.import_id = iid AND x.repo_id = r.id AND r.id = rid AND r.importing;
END $$;

DROP FUNCTION IF EXISTS hagane_set_actions_access(uuid, text, boolean), hagane_actions_access(uuid),
  hagane_actions_cross_read(uuid, uuid, text, text, text, text, timestamptz), hagane_actions_git_cross(bytea, text, text, timestamptz),
  hagane_job_cross_perms(bigint, text[], uuid), hagane_job_cross_repos_perms(bigint, text[], uuid[]);
ALTER TABLE repos DROP COLUMN IF EXISTS actions_access, DROP COLUMN IF EXISTS actions_access_agents;
-- +goose StatementEnd
